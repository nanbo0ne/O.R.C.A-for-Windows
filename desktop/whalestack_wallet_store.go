package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

var whaleReceiptDiskMu sync.Mutex

type whaleStoredReceipt struct {
	ConversationID   string `json:"conversation_id"`
	TurnID           string `json:"turn_id"`
	ClientID         string `json:"client_id"`
	Idempotency      string `json:"idempotency"`
	ServerID         string `json:"server_id,omitempty"`
	Status           string `json:"status"`
	Settled          *int64 `json:"settled,omitempty"`
	Cash             *int64 `json:"cash,omitempty"`
	Gift             *int64 `json:"gift,omitempty"`
	Attempts         int    `json:"attempts,omitempty"`
	NextQuery        int64  `json:"next_query,omitempty"`
	IdentityConflict bool   `json:"identity_conflict,omitempty"`
	IdentityVersion  uint64 `json:"identity_version,omitempty"`
}

type whaleReceiptFile struct {
	Version  int                  `json:"version"`
	Owner    string               `json:"owner"`
	Records  []whaleStoredReceipt `json:"records"`
	Sessions map[string]string    `json:"sessions,omitempty"`
	Turns    map[string]string    `json:"turns,omitempty"`
}

// bind preserves root ownership when a background task loses context values,
// or a manual compaction provides only the session namespace via BeginTask.
// A self-bound namespace is provisional until an explicit host root is seen.
func (s whaleReceiptStore) bind(namespace, turn, parent string) (string, error) {
	whaleReceiptDiskMu.Lock()
	defer whaleReceiptDiskMu.Unlock()
	doc, err := s.load()
	if err != nil {
		return "", err
	}
	if doc.Sessions == nil {
		doc.Sessions = map[string]string{}
	}
	if doc.Turns == nil {
		doc.Turns = map[string]string{}
	}
	root := parent
	if root == "" {
		root = doc.Turns[turn]
	}
	if root == "" {
		root = doc.Sessions[namespace]
	}
	if root == "" && turn != "" {
		for _, r := range doc.Records {
			if r.TurnID != turn || r.ConversationID == "" {
				continue
			}
			if root != "" && root != r.ConversationID {
				return "", errors.New("whalestack_receipt_identity_conflict")
			}
			root = r.ConversationID
		}
	}
	if root == "" {
		root = namespace
	}
	if root == "" {
		return "", errors.New("whalestack_receipt_attribution_unknown")
	}
	changed := false
	if old := doc.Sessions[namespace]; namespace != "" && old != "" && old != root {
		if old != namespace {
			return "", errors.New("whalestack_receipt_identity_conflict")
		}
		for i := range doc.Records {
			if doc.Records[i].ConversationID == old {
				doc.Records[i].ConversationID = root
			}
		}
		for k, v := range doc.Sessions {
			if v == old {
				doc.Sessions[k] = root
			}
		}
		for k, v := range doc.Turns {
			if v == old {
				doc.Turns[k] = root
			}
		}
		changed = true
	}
	if old := doc.Turns[turn]; turn != "" && old != "" && old != root {
		return "", errors.New("whalestack_receipt_identity_conflict")
	}
	if namespace != "" && doc.Sessions[namespace] != root {
		doc.Sessions[namespace] = root
		changed = true
	}
	if turn != "" && doc.Turns[turn] != root {
		doc.Turns[turn] = root
		changed = true
	}
	if changed {
		if err := s.save(doc); err != nil {
			return "", err
		}
	}
	return root, nil
}

func (d whaleReceiptFile) attributionUnknown() bool {
	for _, r := range d.Records {
		if r.ConversationID == "" || d.Sessions[r.ConversationID] == r.ConversationID {
			return true
		}
	}
	return false
}

// Local recovery metadata, not a financial ledger. No transcript, key, email,
// raw headers or error bodies are representable in this disk schema.
type whaleReceiptStore struct{ path, owner string }

func whaleUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6], b[8] = b[6]&15|64, b[8]&63|128
	s := hex.EncodeToString(b[:])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:], nil
}

func (s whaleReceiptStore) load() (whaleReceiptFile, error) {
	doc := whaleReceiptFile{Version: 1, Owner: s.owner, Records: []whaleStoredReceipt{}}
	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return doc, nil
	}
	if err != nil {
		return doc, errors.New("whalestack_receipt_storage")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, (32<<20)+1))
	if err != nil || len(raw) > 32<<20 || json.Unmarshal(raw, &doc) != nil || doc.Version != 1 || doc.Owner != s.owner {
		return whaleReceiptFile{}, errors.New("whalestack_receipt_storage")
	}
	seen := map[string]bool{}
	for _, r := range doc.Records {
		if r.Idempotency == "" || len(r.Idempotency) > 180 || seen[r.Idempotency] || r.Attempts < 0 || r.Attempts > 30 || r.NextQuery < 0 || r.ServerID != "" && !whaleRelayID.MatchString(r.ServerID) || !validWhaleSettlement(whaleRelayReceipt{Status: r.Status, Settled: r.Settled, Cash: r.Cash, Gift: r.Gift}) {
			return whaleReceiptFile{}, errors.New("whalestack_receipt_storage")
		}
		seen[r.Idempotency] = true
	}
	return doc, nil
}

func (s whaleReceiptStore) save(doc whaleReceiptFile) error {
	raw, err := json.Marshal(doc)
	if err != nil || len(raw) > 32<<20 {
		return errors.New("whalestack_receipt_storage")
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return errors.New("whalestack_receipt_storage")
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".whale-receipt-*")
	if err != nil {
		return errors.New("whalestack_receipt_storage")
	}
	defer os.Remove(f.Name())
	err = f.Chmod(0o600)
	if err == nil {
		_, err = f.Write(raw)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), s.path)
	}
	if err != nil {
		return errors.New("whalestack_receipt_storage")
	}
	return nil
}

func (s whaleReceiptStore) admit(conversation, turn, client string) (whaleStoredReceipt, error) {
	whaleReceiptDiskMu.Lock()
	defer whaleReceiptDiskMu.Unlock()
	doc, err := s.load()
	if err != nil {
		return whaleStoredReceipt{}, err
	}
	if client != "" {
		for _, r := range doc.Records {
			if r.ClientID == client {
				if r.ConversationID != conversation || r.TurnID != turn {
					return whaleStoredReceipt{}, errors.New("whalestack_receipt_identity_conflict")
				}
				return r, nil
			}
		}
	}
	id, err := whaleUUID()
	if err != nil {
		return whaleStoredReceipt{}, errors.New("whalestack_receipt_storage")
	}
	r := whaleStoredReceipt{ConversationID: conversation, TurnID: turn, ClientID: client, Idempotency: id, Status: "unknown"}
	doc.Records = append(doc.Records, r)
	return r, s.save(doc)
}

func (s whaleReceiptStore) capture(id, server string) error {
	if !whaleRelayID.MatchString(server) {
		return nil
	} // Recover through the durable idempotency key.
	return s.update(id, func(r *whaleStoredReceipt) error {
		if r.ServerID != "" && r.ServerID != server {
			// A conflicting observation is successfully persisted, not discarded
			// as a callback error. Only an idempotency query may resolve it.
			if r.IdentityVersion == ^uint64(0) {
				return errors.New("whalestack_receipt_storage")
			}
			r.IdentityVersion++
			r.IdentityConflict = true
			r.Status, r.Settled, r.Cash, r.Gift = "unknown", nil, nil, nil
			r.NextQuery = 0
			return nil
		}
		if r.ServerID != server {
			if r.IdentityVersion == ^uint64(0) {
				return errors.New("whalestack_receipt_storage")
			}
			r.IdentityVersion++
		}
		r.ServerID = server
		if r.Status == "unknown" {
			r.Status = "pending"
		}
		return nil
	})
}

func (s whaleReceiptStore) update(id string, apply func(*whaleStoredReceipt) error) error {
	whaleReceiptDiskMu.Lock()
	defer whaleReceiptDiskMu.Unlock()
	doc, err := s.load()
	if err != nil {
		return err
	}
	for i := range doc.Records {
		if doc.Records[i].Idempotency == id {
			if err := apply(&doc.Records[i]); err != nil {
				return err
			}
			return s.save(doc)
		}
	}
	return errors.New("whalestack_receipt_storage")
}

func (s whaleReceiptStore) settle(id string, receipt *whaleRelayReceipt) error {
	return s.settleQuery(id, receipt, nil, false)
}

// The snapshot version fences late direct-ID and idempotency query responses.
func (s whaleReceiptStore) settleQuery(id string, receipt *whaleRelayReceipt, version *uint64, authoritative bool) error {
	return s.update(id, func(r *whaleStoredReceipt) error {
		if version != nil && *version != r.IdentityVersion {
			return nil
		}
		if r.IdentityConflict && !authoritative {
			return nil
		}
		if r.Status == "settled" {
			return nil
		}
		r.Attempts = min(r.Attempts+1, 30)
		r.NextQuery = time.Now().Add(time.Second * time.Duration(1<<min(r.Attempts-1, 3))).UnixMilli()
		if receipt == nil {
			return nil
		}
		if !validWhaleSettlement(*receipt) || !whaleRelayID.MatchString(receipt.RequestID) || !authoritative && r.ServerID != "" && r.ServerID != receipt.RequestID {
			return errors.New("whalestack_wallet_protocol")
		}
		if r.IdentityConflict || r.ServerID != receipt.RequestID {
			if r.IdentityVersion == ^uint64(0) {
				return errors.New("whalestack_receipt_storage")
			}
			r.IdentityVersion++
		}
		r.IdentityConflict = false
		r.ServerID, r.Status, r.Settled, r.Cash, r.Gift = receipt.RequestID, receipt.Status, receipt.Settled, receipt.Cash, receipt.Gift
		return nil
	})
}

func (s whaleReceiptStore) missing(id string) error {
	return s.update(id, func(r *whaleStoredReceipt) error {
		if r.Status != "settled" {
			r.Status, r.Settled, r.Cash, r.Gift = "unknown", nil, nil, nil
		}
		return nil
	})
}

func newWhaleReceiptStore(root, base, key string) whaleReceiptStore {
	owner := fmt.Sprintf("%x", whaleOwner(base, key))
	return whaleReceiptStore{owner: owner, path: filepath.Join(root, "whalestack-receipts", owner+".json")}
}
