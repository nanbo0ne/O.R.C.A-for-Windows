package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/fileutil"
)

// This is the publication lock, not the higher-level topicIndexMu transaction.
// Readers always see an old or a new complete index, never a partial copy.
var desktopIndexWriteMu sync.Mutex

func saveDesktopIndex(path string, value any) error {
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	desktopIndexWriteMu.Lock()
	defer desktopIndexWriteMu.Unlock()
	validate := func() error { return config.ValidateProfileDataPath(path) }
	if err := validate(); err != nil {
		return err
	}
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, body) {
		return nil
	}
	return writeDesktopStateFile(path, ".orca-index-*.tmp", body, validate)
}

func writeDesktopStateFile(path, pattern string, body []byte, validate func() error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return publishDesktopStateFile(path, pattern, body, validate)
}

// A session sidecar must not recreate a parent that has been removed.
func publishDesktopStateFile(path, pattern string, body []byte, validate func() error) error {
	f, err := os.CreateTemp(filepath.Dir(path), pattern)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(body); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	// A failed rename leaves the old file intact; never truncate it as fallback.
	return fileutil.RenameReplaceChecked(f.Name(), path, validate)
}
