package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func holdStudioReadHandle(t *testing.T, path string) func() {
	t.Helper()
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	return func() { _ = windows.CloseHandle(h) }
}

func TestStudioTelemetryProfileBoundary(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	snap := tabTelemetrySnapshot{SessionID: "synthetic"}
	outside := filepath.Join(t.TempDir(), "outside.telemetry.json")
	if err := saveTelemetry(outside, snap); err == nil {
		t.Fatal("published a sidecar outside the preview profile")
	}
	if entries, err := os.ReadDir(filepath.Dir(outside)); err != nil || len(entries) != 0 {
		t.Fatal("left a file outside the preview profile")
	}
	missing := filepath.Join(desktopConfigDir(), "missing-session-directory")
	if err := saveTelemetry(filepath.Join(missing, "absent.telemetry.json"), snap); err == nil {
		t.Fatal("published a sidecar into an absent session directory")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("recreated an absent session directory")
	}
}

func TestStudioTelemetrySharing(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	path := filepath.Join(desktopConfigDir(), "synthetic.jsonl.telemetry.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	snap := tabTelemetrySnapshot{SessionID: "synthetic", Usage: sessionUsageStats{TotalTokens: 75}}
	if err := saveTelemetry(path, snap); err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func(unlock func()) {
		time.Sleep(65 * time.Millisecond)
		unlock()
		close(released)
	}(holdStudioReadHandle(t, path))
	snap.Usage.TotalTokens = 106
	err := saveTelemetry(path, snap)
	<-released
	if err != nil {
		t.Fatalf("transient reader lost telemetry: %v", err)
	}
	if got := loadTelemetry(path); got.SessionID != snap.SessionID || got.Usage.TotalTokens != 106 {
		t.Fatal("telemetry missing after reader was released")
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	release := holdStudioReadHandle(t, path)
	snap.Usage.TotalTokens = 200
	err = saveTelemetry(path, snap)
	release()
	if err == nil {
		t.Fatal("expected a sharing violation")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("failed telemetry save damaged the previous record")
	}
	if remains, err := filepath.Glob(filepath.Join(filepath.Dir(path), "*.tmp")); err != nil || len(remains) != 0 {
		t.Fatal("temporary telemetry file left behind")
	}
}

func TestStudioDesktopIndexSharing(t *testing.T) {
	if !studioLocalProfile(t) {
		return
	}
	path := filepath.Join(desktopConfigDir(), desktopProjectsFile)
	save := func(topic string) error {
		return saveDesktopIndex(path, map[string]string{"topic": topic})
	}
	if err := save("old"); err != nil {
		t.Fatal(err)
	}
	locked := func() func() { return holdStudioReadHandle(t, path) }
	// No-op writes must not require a rename, even with a persistent reader.
	closeReader := locked()
	err := save("old")
	closeReader()
	if err != nil {
		t.Fatalf("unchanged data rewritten: %v", err)
	}

	released := make(chan struct{})
	go func(unlock func()) {
		time.Sleep(65 * time.Millisecond)
		unlock()
		close(released)
	}(locked())
	err = save("latest")
	<-released
	if err != nil {
		t.Fatalf("transient reader prevented publication: %v", err)
	}
	body, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(body, []byte("latest")) {
		t.Fatal("updated index not visible")
	}

	closeReader = locked()
	err = save("blocked")
	closeReader()
	if err == nil {
		t.Fatal("destination in use should block publication")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(body, after) {
		t.Fatal("failed publication modified the previous complete index")
	}
	if remains, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".orca-index-*.tmp")); err != nil || len(remains) != 0 {
		t.Fatal("unpublished candidate leaked")
	}
}
