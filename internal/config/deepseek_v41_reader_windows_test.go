package config

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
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

// Force a writer into the last validation-to-publication gap. The write must
// either be excluded or survive; a successful edit may never be overwritten.
func TestDeepSeekV41WriterAtPublication(t *testing.T) {
	const original = "config_version = 11\n"
	const edited = "config_version = 11\ncustom_setting = \"new\"\n"
	const migrated = "config_version = 12\n"
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	var writeErr error
	checked := false
	err := writeDeepSeekV41File(path, []byte(migrated), 0600, func(current io.Reader) error {
		got, err := io.ReadAll(current)
		if err != nil {
			return err
		}
		if string(got) != original {
			return os.ErrExist
		}
		checked = true
		writeErr = os.WriteFile(path, []byte(edited), 0600)
		return nil
	})
	got, readErr := os.ReadFile(path)
	if !checked || readErr != nil {
		t.Fatalf("validation=%v, publication=%v, read=%v", checked, err, readErr)
	}
	if writeErr == nil {
		if err == nil || string(got) != edited {
			t.Fatalf("successful user write overwritten: %q, %v", got, err)
		}
	} else if !errors.Is(writeErr, windows.ERROR_SHARING_VIOLATION) || err != nil || string(got) != migrated {
		t.Fatalf("protected publication failed: write=%v, publish=%v, content=%q", writeErr, err, got)
	}
}

func TestDeepSeekV41EditorRenameAtPublication(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	editor := filepath.Join(dir, "editor.tmp")
	for file, value := range map[string]string{path: "original", editor: "edited"} {
		if err := os.WriteFile(file, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var editorErr error
	err := writeDeepSeekV41File(path, []byte("migrated"), 0600, func(current io.Reader) error {
		got, err := io.ReadAll(current)
		if err != nil || string(got) != "original" {
			return os.ErrInvalid
		}
		editorErr = os.Rename(editor, path)
		return nil
	})
	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if editorErr == nil {
		if err == nil || string(got) != "edited" {
			t.Fatalf("successful editor rename overwritten: %q, %v", got, err)
		}
	} else if err != nil || string(got) != "migrated" {
		t.Fatalf("guarded publish: editor=%v publish=%v result=%q", editorErr, err, got)
	}
}

func TestDeepSeekV41EditorMovesOriginal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	var moveErr error
	err := writeDeepSeekV41File(path, []byte("migrated"), 0600, func(current io.Reader) error {
		got, err := io.ReadAll(current)
		if err != nil || string(got) != "original" {
			return os.ErrInvalid
		}
		moveErr = os.Rename(path, filepath.Join(dir, "editor-backup.toml"))
		if moveErr != nil {
			return nil
		}
		return os.WriteFile(path, []byte("edited"), 0600)
	})
	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if moveErr == nil {
		if err == nil || string(got) != "edited" {
			t.Fatalf("editor's new file overwritten: %q, %v", got, err)
		}
	} else if err != nil || string(got) != "migrated" {
		t.Fatalf("guarded publish: move=%v publish=%v result=%q", moveErr, err, got)
	}
}
