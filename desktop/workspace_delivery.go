package main

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

type deliveryOwner struct {
	tab        *WorkspaceTab
	root       string
	topic      string
	generation uint64
}

// The UI may still be rendering the previous conversation during a switch.
func (a *App) deliveryForTab(id string) func() deliveryOwner {
	return func() deliveryOwner {
		owner := a.workspaceDeliveryOwner()
		if id == "" || owner.tab == nil || owner.tab.ID != id {
			return deliveryOwner{}
		}
		return owner
	}
}

func (a *App) workspaceDeliveryOwner() deliveryOwner {
	a.mu.RLock()
	defer a.mu.RUnlock()
	tab := a.activeTabLocked()
	if tab == nil || tab.closing || tab.runtimeReconfiguring || tab.ID != a.activeTabID {
		return deliveryOwner{}
	}
	if tab.Ctrl != nil {
		if root := tab.Ctrl.WorkspaceRoot(); root != "" {
			if rel, err := filepath.Rel(root, tab.WorkspaceRoot); err != nil || rel != "." {
				return deliveryOwner{}
			}
		}
	}
	return deliveryOwner{tab, tab.WorkspaceRoot, tab.TopicID, tab.runtimeGeneration}
}

// A Markdown fragment is not proof that present approved a file. The bridge
// receives an already decoded relative path. Never unescape it a second time,
// clean away traversal, or fall back to the process working directory.
func workspaceDeliveryPath(root, rel string) (string, error) {
	root = filepath.FromSlash(root)
	if !filepath.IsAbs(root) || strings.HasPrefix(filepath.ToSlash(root), "//") ||
		(root != filepath.Clean(root) && root != filepath.Clean(root)+string(filepath.Separator)) ||
		!filepath.IsLocal(rel) || !utf8.ValidString(rel) || utf8.RuneCountInString(rel) > 1024 {
		return "", os.ErrInvalid
	}
	if runtime.GOOS == "windows" {
		for _, part := range strings.Split(filepath.ToSlash(root[len(filepath.VolumeName(root)):]), "/") {
			if part != "" && (reservedDeliveryName(part) || strings.TrimRight(part, " .") != part) {
				return "", os.ErrInvalid
			}
		}
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.TrimRight(part, " .") != part ||
			strings.ContainsAny(part, "\\:\"<>|?*") || strings.Contains(part, ".{") ||
			(runtime.GOOS == "windows" && (strings.Contains(part, "~") || reservedDeliveryName(part))) ||
			strings.IndexFunc(part, func(r rune) bool {
				return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
			}) >= 0 {
			return "", os.ErrInvalid
		}
		// Even selecting a shortcut or shell namespace can resolve a network
		// target. Do not hand these entries to a file manager at all.
		switch strings.ToLower(filepath.Ext(part)) {
		case ".lnk", ".url", ".website", ".webloc", ".desktop", ".scf", ".pif",
			".library-ms", ".search-ms", ".searchconnector-ms", ".appref-ms", ".settingcontent-ms":
			return "", os.ErrPermission
		}
		if strings.EqualFold(part, "desktop.ini") || strings.EqualFold(part, "autorun.inf") {
			return "", os.ErrPermission
		}
	}
	return filepath.Join(root, rel), nil
}

// Windows versions disagree on whether a device name with an extension
// counts as local. Check the stem independently, including "NUL .txt".
func reservedDeliveryName(part string) bool {
	stem, _, _ := strings.Cut(part, ".")
	stem = strings.TrimRight(stem, " ")
	return stem != "" && (!filepath.IsLocal(stem) || strings.EqualFold(stem, "CLOCK$"))
}

func dispatchWorkspaceDelivery(rel string, current func() deliveryOwner, open, reveal func(string) error) error {
	owner := current()
	path, err := workspaceDeliveryPath(owner.root, rel)
	if err != nil {
		return err
	}
	f, release, err := pinWorkspaceDelivery(path)
	if err != nil {
		return err
	}
	defer release()
	info, err := f.Stat()
	if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) || !config.ProfileDiscoveryAllowed(path) {
		return os.ErrPermission
	}
	action := reveal
	if open != nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 == 0 {
		var head [512]byte
		n, err := f.ReadAt(head[:], 0)
		if err != nil && err != io.EOF {
			return err
		}
		if workspaceDocument(filepath.Ext(path), head[:n]) {
			action = open
		}
	}
	// Recheck after inspection, without holding the App mutex across the
	// native call. A tab may have been closed or replaced with the same ID.
	now, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, now) || now.Mode() != info.Mode() ||
		now.Size() != info.Size() || !now.ModTime().Equal(info.ModTime()) || current() != owner {
		return os.ErrPermission
	}
	return action(path)
}

// Restrict default-app dispatch to familiar document formats. The header
// check is a routing safeguard, not a claim that a document is harmless.
func workspaceDocument(ext string, head []byte) bool {
	switch strings.ToLower(ext) {
	case ".txt", ".md", ".markdown", ".log", ".csv", ".tsv", ".json", ".rst":
		text := bytes.TrimSpace(bytes.TrimPrefix(head, []byte("\xef\xbb\xbf")))
		if bytes.IndexByte(text, 0) >= 0 || bytes.HasPrefix(text, []byte("MZ")) || bytes.HasPrefix(text, []byte("\x7fELF")) {
			return false
		}
		lower := strings.ToLower(string(text))
		for _, prefix := range []string{"#!", "@echo", "[desktop entry]", "[internetshortcut]", "[shell]", "<html", "<script", "<!doctype html"} {
			if strings.HasPrefix(lower, prefix) {
				return false
			}
		}
		return true
	case ".pdf":
		return bytes.HasPrefix(head, []byte("%PDF-"))
	case ".docx", ".xlsx", ".pptx", ".odt", ".ods", ".odp":
		return bytes.HasPrefix(head, []byte("PK\x03\x04"))
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp":
		kind := strings.TrimPrefix(strings.ToLower(ext), ".")
		if kind == "jpg" {
			kind = "jpeg"
		}
		return http.DetectContentType(head) == "image/"+kind
	}
	return false
}
