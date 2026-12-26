package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

func TestDesktopUpdateRequiresPersistedOptInUnlessManual(t *testing.T) {
	isolateDesktopUserDirs(t)
	lifecycleProfile(t)
	channel = "stable"
	path := config.UserConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, contents string
		automatic      bool
	}{
		{"fresh", "", false},
		{"missing", "[desktop]\nlanguage = \"zh\"\n", false},
		{"off", "[desktop]\ncheck_updates = false\n", false},
		{"on", "[desktop]\ncheck_updates = true\n", true},
		{"invalid", "[desktop]\ncheck_updates = true\ninvalid =", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.contents != "" {
				if err := os.WriteFile(path, []byte(tc.contents), 0600); err != nil {
					t.Fatal(err)
				}
			}
			// Simulate the old enabled default and compare the entire payload
			// so that fields unrelated to updates cannot silently disappear.
			view := SettingsView{CheckUpdates: true, DesktopLanguage: "en", DefaultModel: "synthetic/model"}
			data, err := json.Marshal(view)
			if err != nil {
				t.Fatal(err)
			}
			type plain SettingsView
			expected := plain(view)
			expected.CheckUpdates = tc.automatic
			want, err := json.Marshal(expected)
			if err != nil || !bytes.Equal(data, want) || !view.CheckUpdates {
				t.Fatal("unexpected settings payload or in-place mutation")
			}
			var wire struct {
				CheckUpdates *bool `json:"checkUpdates"`
			}
			if json.Unmarshal(data, &wire) != nil || wire.CheckUpdates == nil || *wire.CheckUpdates != tc.automatic {
				t.Fatal("timer flag must be explicit, even when disabled")
			}
			stop := errors.New("synthetic transport reached")
			_, err = (&App{}).checkUpdateWithClient(func() (*http.Client, error) {
				return nil, stop
			})
			if !errors.Is(err, stop) {
				t.Fatal("manual check was blocked")
			}
			if desktopBackgroundChoices().CheckUpdates != tc.automatic {
				t.Fatal("manual check changed consent")
			}
		})
	}
}

func TestDesktopUpdateManualCannotBypassRestrictedChannel(t *testing.T) {
	old := channel
	t.Cleanup(func() { channel = old })
	for _, restricted := range []string{betaChannel, browserPreviewChannel, qaChannel} {
		channel = restricted
		info, err := (&App{}).checkUpdateWithClient(func() (*http.Client, error) {
			t.Fatal("network access admitted on restricted channel")
			return nil, nil
		})
		if err != nil || info == nil || info.Err == "" {
			t.Fatalf("channel=%s did not report restriction", channel)
		}
	}
}

func TestDesktopUpdateSettingsWireFollowsExplicitPreferences(t *testing.T) {
	isolateDesktopUserDirs(t)
	root := lifecycleProfile(t)
	t.Chdir(root)
	channel = "stable"
	app := &App{}
	for step, want := range []bool{false, true, false} {
		if step > 0 {
			if err := app.SetDesktopCheckUpdates(want); err != nil {
				t.Fatal(err)
			}
		}
		data, err := json.Marshal(app.Settings())
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			CheckUpdates *bool `json:"checkUpdates"`
		}
		if json.Unmarshal(data, &got) != nil || got.CheckUpdates == nil || *got.CheckUpdates != want {
			t.Fatalf("step %d: expected checkUpdates=%v", step, want)
		}
	}
}
