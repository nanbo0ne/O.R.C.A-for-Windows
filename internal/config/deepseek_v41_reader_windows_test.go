package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeepSeekV41MigrationWhileWorkspaceReadsConfig(t *testing.T) {
	const original = "config_version = 11\ncustom_setting = \"before\"\n"
	const edited = "config_version = 11\ncustom_setting = \"concurrent edit\"\n"
	for _, action := range []string{"release", "edit", "keep open"} {
		t.Run(action, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			// An ordinary Windows reader allows writes but blocks replacement.
			reader, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			done := make(chan error, 1)
			go func() { done <- migrateDeepSeekV41File(path, Default()) }()
			deadline := time.Now().Add(5 * time.Second)
			for {
				if _, err := os.Stat(path + ".pre-v41.bak"); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("migration did not reach the backup step")
				}
				time.Sleep(time.Millisecond)
			}
			time.Sleep(30 * time.Millisecond)
			if action == "edit" {
				if err := os.WriteFile(path, []byte(edited), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if action != "keep open" {
				if err := reader.Close(); err != nil {
					t.Fatal(err)
				}
			}
			err = <-done
			raw, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			switch action {
			case "release":
				if err != nil || !strings.Contains(string(raw), "config_version = 12") || !strings.Contains(string(raw), "before") {
					t.Fatalf("migration after reader closed: %s, %v", raw, err)
				}
			case "edit":
				if err == nil || string(raw) != edited {
					t.Fatalf("concurrent edit was not protected: %s, %v", raw, err)
				}
			default:
				if err == nil || string(raw) != original {
					t.Fatalf("persistent contention did not fail closed: %s, %v", raw, err)
				}
			}
			if backup, err := os.ReadFile(path + ".pre-v41.bak"); err != nil || string(backup) != original {
				t.Fatalf("original backup: %s, %v", backup, err)
			}
		})
	}
}
