package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/desktop/browserhost"
)

type popupSource struct {
	tab, document string
	generation    uint64
}

func (p popupSource) current(source *browserTab, owner string) bool {
	return source != nil && source.owner == owner && source.document == p.document && source.generation == p.generation
}

type browserPopup struct {
	source   popupSource
	approval BrowserApproval
	url      string
	answer   chan bool
	resolved bool
}

func (s *browserService) handlePopup(t *browserTask) (retErr error) {
	s.mu.Lock()
	p := t.popup
	s.mu.Unlock()
	if p == nil {
		return nil
	}
	select {
	case <-t.ctx.Done():
		return t.ctx.Err()
	case allow := <-p.answer:
		if !allow {
			return errors.New("browser popup denied")
		}
	}
	s.ioMu.Lock()
	defer s.ioMu.Unlock()
	s.mu.Lock()
	if err := s.checkTaskLocked(t); err != nil {
		s.mu.Unlock()
		return err
	}
	o := s.owners[t.owner]
	if t.popup != p || t.tab != p.source.tab || !p.source.current(s.tabs[t.tab], t.owner) {
		s.mu.Unlock()
		return browserhost.ErrStaleObservation
	}
	if t.budget.actions >= browserMaxActions || len(o.tabs) >= 32 {
		s.mu.Unlock()
		return errBrowserStopped
	}
	id := browserID()
	t.budget.actions++
	t.popup = nil
	from := t.tab
	t.tab = id
	t.visited[id] = true
	receipt := s.startExecutionLocked(t, "", "", browserhost.Action{Kind: "popup", URL: p.url})
	_, origin, _ := browserURL(p.url)
	t.origins[origin] = true
	t.consents = append(t.consents, BrowserConsent{Origin: origin, Model: t.model, Reason: p.approval.Reason})
	s.tabs[id] = &browserTab{Tab: browserhost.Tab{ID: id, URL: p.url, Zoom: 1}, owner: t.owner}
	o.tabs = append(o.tabs, id)
	o.taskState = "running"
	s.mu.Unlock()
	defer func() { s.finishExecution(t, receipt, retErr) }()
	if err := s.host.Create(t.ctx, filepath.Join(s.root, t.profile), id, p.url); err != nil {
		s.removeTab(id)
		s.mu.Lock()
		t.tab = from
		s.mu.Unlock()
		return err
	}
	s.mu.Lock()
	if tab := s.tabs[id]; tab != nil {
		tab.created = true
	}
	s.mu.Unlock()
	s.movePointer(t, from)
	s.notify(t.owner)
	ctx, cancel := context.WithTimeout(t.ctx, 15*time.Second)
	defer cancel()
	return s.waitNavigationLocked(ctx, t, p.url)
}

func (s *browserService) waitNavigationLocked(ctx context.Context, t *browserTask, address string) error {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		s.mu.Lock()
		err := s.checkTaskLocked(t)
		s.mu.Unlock()
		if err != nil {
			return err
		}
		raw, err := s.host.Command(ctx, t.tab, "state", "")
		if err != nil {
			return err
		}
		var tab browserhost.Tab
		if err = json.Unmarshal([]byte(raw), &tab); err != nil {
			return err
		}
		if tab.Error != "" {
			return errors.New("browser navigation failed")
		}
		_, origin, urlErr := browserURL(tab.URL)
		s.mu.Lock()
		approved := t.origins[origin]
		s.mu.Unlock()
		if tab.ID == t.tab && urlErr == nil && approved && !tab.Loading && (tab.URL != "about:blank" || address == "about:blank") {
			return nil
		}
		// The caller owns ioMu. Release it between polls so the user can
		// still switch tabs, then re-check cancellation and ownership.
		s.ioMu.Unlock()
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
		s.ioMu.Lock()
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

// Wait only for downloads requested by this live task. The page's own success
// text is not evidence that a file was approved and atomically published.
func (s *browserService) awaitTaskDownloads(t *browserTask) (int, error) {
	for {
		s.mu.Lock()
		if err := s.checkTaskLocked(t); err != nil {
			s.mu.Unlock()
			return 0, err
		}
		done, pending := 0, false
		for id := range t.downloads {
			switch s.downloads[id].Status {
			case "completed":
				done++
			case "pending", "inProgress":
				pending = true
			default:
				s.mu.Unlock()
				return 0, errors.New("browser download not completed; do not repeat the download click")
			}
		}
		s.mu.Unlock()
		if !pending {
			return done, nil
		}
		select {
		case <-t.ctx.Done():
			return 0, t.ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (s *browserService) waitUploads(t *browserTask) error {
	for {
		s.mu.Lock()
		if err := s.checkTaskLocked(t); err != nil {
			s.mu.Unlock()
			return err
		}
		pending := false
		for _, u := range s.uploads {
			if t.id == "" || u.TaskID != t.id || (u.TabID != t.tab && !t.visited[u.TabID]) {
				continue
			}
			tab := s.tabs[u.TabID]
			if tab != nil && tab.owner == t.owner && (u.Status == "preparing" || u.Status == "pending" || u.Status == "validating") {
				pending = true
				break
			}
		}
		if pending {
			s.owners[t.owner].taskState = "awaiting_upload"
		} else if s.owners[t.owner].taskState == "awaiting_upload" {
			s.owners[t.owner].taskState = "running"
		}
		s.mu.Unlock()
		if !pending {
			return nil
		}
		select {
		case <-t.ctx.Done():
			return t.ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}
