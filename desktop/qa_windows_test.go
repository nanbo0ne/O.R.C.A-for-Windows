package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

func qaFixture(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	oldChannel, oldRoot, oldRestart := channel, qaProfileRoot, qaRestartEnv
	oldEnv := os.Environ()
	t.Chdir(base)
	t.Cleanup(func() {
		channel, qaProfileRoot, qaRestartEnv = oldChannel, oldRoot, oldRestart
		_ = config.SetIsolatedProfileHome("")
		os.Clearenv()
		for _, entry := range oldEnv {
			k, v, ok := strings.Cut(entry, "=")
			if ok && k != "" {
				if err := os.Setenv(k, v); err != nil {
					t.Errorf("restore environment: %v", err)
				}
			}
		}
	})
	channel, qaProfileRoot = qaChannel, ""
	for _, k := range []string{"APPDATA", "LOCALAPPDATA", "HOME", "USERPROFILE", "XDG_CONFIG_HOME"} {
		t.Setenv(k, filepath.Join(base, "synthetic", k))
	}
	return base
}

func TestQAPortableIdentity(t *testing.T) {
	qaFixture(t)
	t.Setenv("ORCA_DEV", "true")
	lock := singleInstanceLock(&App{})
	if lock == nil || lock.UniqueId != singleInstanceID+".qa" || lock.OnSecondInstanceLaunch == nil {
		t.Fatal("QA must keep a separate single-instance lock even in a dev shell")
	}
	if betaEnabled() || browserPreviewEnabled() || !strings.Contains(desktopTitle("windows"), "QA") ||
		browserWindowClass() != "OrcaPortableQAWindow" {
		t.Fatal("QA must not borrow a release, preview or beta identity")
	}
	if disabledDesktopUpdateReason() == "" || len(manifestEndpoints()) != 0 || canSelfUpdate() {
		t.Fatal("QA update path is live")
	}
	a := &App{}
	if info, err := a.CheckUpdate(); err != nil || info == nil || info.Available || info.Err == "" {
		t.Fatalf("QA CheckUpdate: %+v %v", info, err)
	}
	for name, call := range map[string]func() error{
		"source":   func() error { return a.SetUpdateSource(updateSourceGitHub) },
		"download": a.DownloadUpdate, "cancel": a.CancelUpdateDownload,
		"apply": a.ApplyUpdate, "open": a.OpenDownloadedUpdate,
	} {
		if call() == nil {
			t.Errorf("QA update %s accepted", name)
		}
	}
	if _, ok := selectedUpdateAsset(nil); ok {
		t.Fatal("selected an update asset in QA")
	}
}

func TestQAPortableProfile(t *testing.T) {
	base := qaFixture(t)
	dir := filepath.Join(base, "portable folder")
	project := filepath.Join(base, "manual project")
	root := filepath.Join(dir, "QA-Data")
	official := filepath.Join(os.Getenv("APPDATA"), "orca")
	session := filepath.Join(official, "sessions", "foreign.jsonl")
	for _, p := range []string{dir, project, filepath.Dir(session)} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for path, contents := range map[string]string{
		filepath.Join(official, "config.toml"): "language = 'foreign'\n",
		filepath.Join(official, "credentials"): "QA_FIXTURE_KEY=foreign\n",
		session:                                "synthetic only",
		filepath.Join(project, ".env"):         "QA_FIXTURE_KEY=project\n",
		filepath.Join(project, "orca.toml"):    "language = 'project'\n",
		filepath.Join(project, ".mcp.json"):    "invalid external fixture",
	} {
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	blocked := []string{"QA_FIXTURE_KEY", "OPENAI_API_KEY", "HTTP_PROXY", "GIT_CONFIG_GLOBAL", "SSH_AUTH_SOCK",
		"WEBVIEW2_USER_DATA_FOLDER", "WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS", "WEBVIEW2_BROWSER_EXECUTABLE_FOLDER", "ORCA_DEV", browserPreviewHomeEnv}
	for _, key := range blocked {
		t.Setenv(key, "synthetic")
	}
	t.Setenv("PATH", official)
	if err := initializeQAAt(dir); err != nil {
		t.Fatal(err)
	}
	for _, key := range blocked {
		if _, ok := os.LookupEnv(key); ok {
			t.Errorf("inherited %s", key)
		}
	}
	if strings.Contains(os.Getenv("PATH"), official) || os.Getenv("HOMEDRIVE")+os.Getenv("HOMEPATH") != root {
		t.Fatal("QA tool environment not isolated")
	}
	for _, key := range []string{"APPDATA", "LOCALAPPDATA", "HOME", "USERPROFILE", "TEMP", "TMP", "TMPDIR", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_RUNTIME_DIR"} {
		if p := os.Getenv(key); !filepath.IsAbs(p) || config.ValidateProfileDataPath(p) != nil {
			t.Errorf("%s escaped portable data", key)
		}
	}
	if wd, err := os.Getwd(); err != nil || !strings.EqualFold(wd, filepath.Join(root, "workspace")) {
		t.Fatalf("unexpected working directory: %s %v", wd, err)
	}
	if !config.IsolatedProfileEnabled() || qaProfileRoot != root || config.LegacyUserConfigPath() != "" ||
		config.LegacyUserCredentialsPath() != "" || browserPreviewWebviewDataPath() != filepath.Join(root, "Local", "WebView2") {
		t.Fatal("wrong QA profile identity")
	}
	for _, path := range []string{config.UserConfigPath(), config.UserCredentialsPath(), config.SessionDir(),
		config.ProjectSessionDir(project), config.ProjectConfigPath(project), config.MemoryUserDir(), config.BotWorkspaceDir(),
		desktopConfigDir(), windowStatePath(), globalWorkspaceRoot(), independentWorkspaceRoot("test"), topicTitlesPath(project)} {
		if err := config.ValidateProfileDataPath(path); err != nil {
			t.Fatalf("path %s escaped: %v", path, err)
		}
	}
	if err := validateQAWorkspace(project); err != nil {
		t.Fatalf("manual project rejected: %v", err)
	}
	if validateQAWorkspace(official) == nil || validateQATabs(desktopTabsFile{Tabs: []desktopTabEntry{{SessionPath: session}}}) == nil {
		t.Fatal("accepted a production profile or external session pin")
	}
	cfg, err := config.LoadForRoot(project)
	if err != nil || cfg.Language == "project" || cfg.Language == "foreign" {
		t.Fatalf("QA project discovery: %v", err)
	}
	if _, ok := cfg.Env("QA_FIXTURE_KEY"); ok {
		t.Fatal("automatic credential import")
	}
	const endpoint = "http://127.0.0.1:12345/v1"
	if err := cfg.UpsertProvider(config.ProviderEntry{Name: "qa-local", Kind: "openai", BaseURL: endpoint,
		Model: "synthetic", APIKeyEnv: "QA_FIXTURE_KEY"}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SaveTo(config.UserConfigPath()); err != nil {
		t.Fatal(err)
	}
	if err := upsertDotEnv("QA_FIXTURE_KEY", "qa-only"); err != nil {
		t.Fatal(err)
	}
	// Simulate the inherited environment of RestartApp without executing it.
	os.Clearenv()
	for _, pair := range qaRestartEnv {
		key, val, _ := strings.Cut(pair, "=")
		if key == "QA_FIXTURE_KEY" || key == "OPENAI_API_KEY" {
			t.Fatal("QA restart inherited a credential")
		}
		if err := os.Setenv(key, val); err != nil {
			t.Fatal(err)
		}
	}
	qaProfileRoot = ""
	if err := config.SetIsolatedProfileHome(""); err != nil {
		t.Fatal(err)
	}
	if err := initializeQAAt(dir); err != nil {
		t.Fatal(err)
	}
	if validateQAWorkspace(official) == nil {
		t.Fatal("restart lost protected profile exclusions")
	}
	cfg, err = config.LoadForRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	provider, ok := cfg.Provider("qa-local")
	if !ok || provider.Kind != "openai" || provider.BaseURL != endpoint || provider.APIKey() != "qa-only" || qaProfileRoot != root {
		t.Fatal("QA restart lost the local provider or nested the profile")
	}
	if data, err := os.ReadFile(session); err != nil || string(data) != "synthetic only" {
		t.Fatal("synthetic external session changed")
	}
}

func TestQAPortableRejectsRedirects(t *testing.T) {
	for _, name := range []string{"ancestor", "profile", "nested", "hardlink", "unowned", "relative", "overlap"} {
		t.Run(name, func(t *testing.T) {
			base := qaFixture(t)
			dir := filepath.Join(base, "app")
			root := filepath.Join(dir, "QA-Data")
			outside := filepath.Join(base, "outside")
			for _, d := range []string{dir, outside} {
				if err := os.Mkdir(d, 0700); err != nil {
					t.Fatal(err)
				}
			}
			switch name {
			case "overlap":
				dir = filepath.Join(os.Getenv("APPDATA"), "orca", "candidate")
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			case "relative":
				dir = "app"
			case "ancestor":
				dir = filepath.Join(base, "linked")
				browserBetaJunction(t, dir, outside)
			case "profile":
				browserBetaJunction(t, root, outside)
			case "nested":
				if err := prepareQAData(root); err != nil {
					t.Fatal(err)
				}
				browserBetaJunction(t, filepath.Join(root, "orca", "projects", "linked"), outside)
			case "hardlink":
				if err := prepareQAData(root); err != nil {
					t.Fatal(err)
				}
				file := filepath.Join(base, "outside-file")
				if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Link(file, filepath.Join(root, "orca", "credentials")); err != nil {
					t.Fatal(err)
				}
			case "unowned":
				if err := os.MkdirAll(filepath.Join(root, "orca"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			before := os.Getenv("APPDATA")
			if err := initializeQAAt(dir); err == nil || config.IsolatedProfileEnabled() || qaProfileRoot != "" || os.Getenv("APPDATA") != before {
				t.Fatalf("unsafe initialization: %v", err)
			}
			if files, err := os.ReadDir(outside); err != nil || len(files) > 0 {
				t.Fatal("QA created data through a redirected path")
			}
		})
	}
}
