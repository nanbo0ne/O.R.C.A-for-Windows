package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDeepSeekV41BackupCreateOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml.pre-v41.bak")
	if err := writeDeepSeekV41File(path, []byte("first"), 0600, nil); err != nil {
		t.Fatal(err)
	}
	if err := writeDeepSeekV41File(path, []byte("second"), 0600, nil); err == nil {
		t.Fatal("overwrote an existing recovery backup")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "first" {
		t.Fatalf("backup: %q, %v", got, err)
	}
}
