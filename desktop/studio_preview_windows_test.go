package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/gatewayconnect"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/modelmeta"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/netclient"
)

func TestStudioPreviewChannel(t *testing.T) {
	old := channel
	t.Cleanup(func() { channel = old })
	for _, ch := range []string{"stable", "canary", betaChannel, qaChannel, browserPreviewChannel, ""} {
		channel = ch
		if studioPreviewEnabled() {
			t.Fatalf("unexpected preview channel %q", ch)
		}
	}
	channel = studioPreviewChannel
	if !studioPreviewEnabled() || qaEnabled() || betaEnabled() || !browserControlEnabled() ||
		!productCapabilities().AutomationWorkspaceEnabled || studioPreviewInstanceID == singleInstanceID ||
		studioPreviewWindowClass == stableWindowClass {
		t.Fatal("preview inherited another identity or lost tools")
	}
	exe, err := os.Executable()
	if err != nil || studioPreviewWebviewDataPath() != filepath.Join(filepath.Dir(exe), studioPreviewData, "Local", "WebView2") {
		t.Fatal("read-only identity check cannot resolve the portable WebView")
	}
	t.Setenv("ORCA_DEV", "true")
	app := &App{}
	lock := singleInstanceLock(app)
	if lock == nil || lock.UniqueId != studioPreviewInstanceID || lock.OnSecondInstanceLaunch == nil ||
		browserWindowClass() != studioPreviewWindowClass || desktopTitle("windows") != studioPreviewTitle ||
		browserPreviewWebviewDataPath() != studioPreviewWebviewDataPath() {
		t.Fatal("incomplete preview window or lock wiring")
	}
	if disabledDesktopUpdateReason() == "" || app.SetDesktopCheckUpdates(true) == nil || app.SetDesktopCheckUpdates(false) != nil {
		t.Fatal("preview can re-enable desktop updates")
	}
	update, err := app.checkUpdateWithClient(func() (*http.Client, error) {
		t.Fatal("preview attempted to create an update client")
		return nil, nil
	})
	if err != nil || update == nil || update.Available || update.Err != disabledDesktopUpdateReason() {
		t.Fatal("manual update check did not report the preview policy")
	}
}

func studioPreviewFixture(t *testing.T) bool {
	t.Helper()
	// Keep os.Clearenv and chdir inside a disposable process with synthetic paths.
	if os.Getenv("ORCA_STUDIO_TEST_CHILD") == t.Name() {
		return true
	}
	tmp := t.TempDir()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Dir = tmp
	win := os.Getenv("SystemRoot")
	cmd.Env = []string{
		"SystemRoot=" + win, "WINDIR=" + win, "TMP=" + tmp, "TEMP=" + tmp,
		"PATH=" + filepath.Join(win, "System32", "WindowsPowerShell", "v1.0"),
		"LOCALAPPDATA=" + tmp, "USERPROFILE=" + tmp, "ORCA_STUDIO_TEST_CHILD=" + t.Name(),
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("isolated profile test: %v\n%s", err, out)
	}
	return false
}

func TestStudioPreviewProfile(t *testing.T) {
	if !studioPreviewFixture(t) {
		return
	}

	base := t.TempDir()
	t.Chdir(base)
	channel = studioPreviewChannel
	dir := filepath.Join(base, "Studio portable")
	official := filepath.Join(base, "Roaming", "orca")
	project := filepath.Join(base, "project")
	for _, path := range []string{dir, project, official} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range map[string]string{
		"APPDATA": filepath.Dir(official), "LOCALAPPDATA": filepath.Join(base, "Local"),
		"HOME": base, "USERPROFILE": base, "PATH": official + ";.;" + project,
		"ORCA_DEV": "true", "ORCA_BROWSER_PREVIEW_HOME": official,
		"WEBVIEW2_USER_DATA_FOLDER": official, "STUDIO_DUMMY_TOKEN": "ambient",
		"HTTP_PROXY": "http://not-a-proxy.invalid",
	} {
		t.Setenv(k, v)
	}
	sentinels := map[string]string{
		filepath.Join(official, "config.toml"): "this is not valid toml",
		filepath.Join(official, "credentials"): "STUDIO_DUMMY_TOKEN=official\n",
		filepath.Join(base, ".env"):            "STUDIO_DUMMY_TOKEN=home\n",
		filepath.Join(project, ".env"):         "STUDIO_DUMMY_TOKEN=project\n",
		filepath.Join(project, "orca.toml"):    "not valid toml",
		filepath.Join(project, ".mcp.json"):    "not valid json",
	}
	for path, data := range sentinels {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, blocked := range []string{official, filepath.Join(project, ".orca"), filepath.Join(base, "Local", "O.R.C.A Browser Preview")} {
		if err := os.MkdirAll(blocked, 0700); err != nil {
			t.Fatal(err)
		}
		if err := initializeStudioPreviewAt(blocked); err == nil {
			t.Fatal("accepted existing product directory")
		}
		if _, err := os.Lstat(filepath.Join(blocked, studioPreviewData)); !os.IsNotExist(err) {
			t.Fatal("modified original directory before rejecting it")
		}
	}
	if err := initializeStudioPreviewAt(dir); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, studioPreviewData)
	firstPath := os.Getenv("PATH")
	client := &http.Client{}
	if got, err := netclient.NewModelHTTPClient(netclient.ProxySpec{}, netclient.TransportOptions{}, client); err != nil || got != client {
		t.Fatal("QA mode replaced Studio's direct client")
	}
	if wd, _ := os.Getwd(); wd != filepath.Join(root, "workspace") || os.Getenv("USERPROFILE") != root {
		t.Fatal("working directory or home not isolated")
	}
	for _, path := range []string{
		config.UserConfigPath(), config.UserCredentialsPath(), config.SessionDir(), config.MemoryUserDir(),
		config.ProjectConfigPath(project), config.ProjectSessionDir(project), config.CacheDir(),
		desktopConfigDir(), studioPreviewWebviewDataPath(), os.TempDir(),
	} {
		if rel, err := filepath.Rel(root, path); err != nil || !filepath.IsLocal(rel) {
			t.Fatalf("profile escape: %s", path)
		}
	}
	for _, k := range []string{"ORCA_DEV", "ORCA_BROWSER_PREVIEW_HOME", "WEBVIEW2_USER_DATA_FOLDER", "STUDIO_DUMMY_TOKEN", "HTTP_PROXY"} {
		if _, found := os.LookupEnv(k); found {
			t.Fatalf("inherited %s", k)
		}
	}
	if config.LegacyUserConfigPath() != "" || config.LegacyUserCredentialsPath() != "" ||
		config.ProfileDiscoveryAllowed(official) || strings.Contains(os.Getenv("PATH"), official) ||
		!strings.Contains(os.Getenv("PATH"), project) {
		t.Fatal("inherited legacy paths or lost a developer tool path")
	}
	cfg, err := config.LoadForRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	if _, found := cfg.Env("STUDIO_DUMMY_TOKEN"); found {
		t.Fatal("imported an external credential")
	}
	models := []ProviderView{
		{Name: "local-test", Kind: "openai", BaseURL: "http://127.0.0.1:1234/v1", Models: []string{"fake-a"}, Keyless: true},
		{Name: "lan-test", Kind: "openai", BaseURL: "http://192.168.240.21:2345/v1", Models: []string{"fake-b"}, APIKeyEnv: "STUDIO_DUMMY_TOKEN"},
	}
	if err := (&App{}).applyConfigOnly(func(c *config.Config) error {
		for _, p := range models {
			if err := applyProviderView(c, p); err != nil {
				return err
			}
		}
		c.DefaultModel = "local-test/fake-a"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := upsertDotEnv("STUDIO_DUMMY_TOKEN", "fixture-only"); err != nil {
		t.Fatal(err)
	}
	app := &App{}
	lan := gatewayconnect.Check{BaseURL: "http://192.168.240.22:8100/v1", Model: "fixture-chat"}
	ref, err := app.saveStudioModel(lan, "fixture-lan-key", false)
	if err != nil {
		t.Fatal(err)
	}
	if modelmeta.DefaultPath() != filepath.Join(root, "orca", "model-metadata.json") {
		t.Fatal("model metadata escaped Studio-Data")
	}
	before, ok := config.LoadForEdit(config.UserConfigPath()).ResolveModel(ref)
	if !ok || !studioGatewayCredential(before.APIKeyEnv) || !before.NoProxy || before.APIKey() != "fixture-lan-key" {
		t.Fatal("Studio model did not use its own direct credential slot")
	}
	if _, exported := os.LookupEnv(before.APIKeyEnv); exported {
		t.Fatal("model secret leaked into the process environment")
	}

	// A missing RestartApp hook must not accept its own redirected APPDATA.
	studioPreviewRoot = ""
	if err := config.SetIsolatedProfileHome(""); err != nil {
		t.Fatal(err)
	}
	if err := initializeStudioPreviewAt(dir); err == nil {
		t.Fatal("accepted an already redirected launch environment")
	}
	// Replay only the env supplied to RestartApp. No executable or GUI launch.
	os.Clearenv()
	for _, pair := range studioPreviewRestartEnv {
		k, v, _ := strings.Cut(pair, "=")
		if err := os.Setenv(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if os.Getenv("STUDIO_DUMMY_TOKEN") != "" || os.Getenv("APPDATA") != filepath.Dir(official) {
		t.Fatal("restart lost the original exclusions or passed a credential")
	}
	if err := initializeStudioPreviewAt(dir); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("PATH") != firstPath {
		t.Fatal("restart changed the tool search path")
	}
	cfg, err = config.LoadForRoot(project)
	if err != nil || cfg.DefaultModel != "local-test/fake-a" || config.ProfileDiscoveryAllowed(official) {
		t.Fatalf("failed to recover isolated default or original exclusions: %v", err)
	}
	for _, p := range models {
		got, ok := cfg.ResolveModel(p.Name + "/" + p.Models[0])
		if !ok || !got.Configured() || got.BaseURL != p.BaseURL || got.Keyless != p.Keyless ||
			!p.Keyless && got.APIKey() != "fixture-only" {
			t.Errorf("model %s did not survive restart", p.Name)
		}
	}
	if p, ok := config.LoadForEdit(config.UserConfigPath()).Provider("lan-test"); !ok || p.APIKey() != "fixture-only" {
		t.Fatal("settings cannot resolve the isolated credential")
	}
	saved, ok := cfg.ResolveModel(ref)
	if !ok || saved.APIKey() != "fixture-lan-key" || saved.APIKeyEnv != before.APIKeyEnv {
		t.Fatal("Studio model did not recover its credential after restart")
	}
	if _, ok := cfg.Environment()[saved.APIKeyEnv]; ok {
		t.Fatal("tools inherited a scoped model key")
	}
	view := app.Settings()
	var selected ProviderView
	for _, entry := range view.Providers {
		if entry.Name == saved.Name {
			selected = entry
		}
	}
	if view.PortableQA || view.CheckUpdates || !selected.KeySet || studioProviderProbeKey(selected) != "fixture-lan-key" {
		t.Fatal("settings or model refresh lost the saved identity")
	}
	wire, err := json.Marshal(view)
	if err != nil || bytes.Contains(wire, []byte("fixture-lan-key")) {
		t.Fatal("unsafe settings wire response")
	}
	keyless := selected
	keyless.Keyless = true
	edit := config.LoadForEdit(config.UserConfigPath())
	if err := applyProviderView(edit, keyless); err != nil {
		t.Fatal(err)
	}
	if p, ok := edit.Provider(saved.Name); !ok || p.APIKeyEnv != "" || p.APIKey() != "" {
		t.Fatal("keyless view retained the generated local key")
	}
	selected.ModelsURL = "http://127.0.0.1:9100/other"
	if studioProviderProbeKey(selected) != "" || applyProviderView(cfg, selected) == nil {
		t.Fatal("a changed endpoint inherited the saved key")
	}
	lan.Model = "fixture-chat-2"
	extended, err := app.saveStudioModel(lan, "fixture-lan-key", false)
	if err != nil || extended != saved.Name+"/"+lan.Model {
		t.Fatal("same credential and endpoint did not reuse the provider")
	}
	alternate, err := app.saveStudioModel(lan, "different-fake-key", false)
	if err != nil || alternate == extended {
		t.Fatal("different credential overwrote a provider")
	}
	if err := removeDotEnv(strings.ToLower(saved.APIKeyEnv)); err != nil {
		t.Fatal(err)
	}
	reloaded := config.LoadForEdit(config.UserConfigPath())
	removed, ok := reloaded.ResolveModel(ref)
	other, found := reloaded.ResolveModel(alternate)
	if !ok || removed.APIKey() != "" || !found || other.APIKey() != "different-fake-key" {
		t.Fatal("clearing a slot changed another provider")
	}
	for path, data := range sentinels {
		if body, err := os.ReadFile(path); err != nil || string(body) != data {
			t.Errorf("modified synthetic external file %s", path)
		}
	}
}

func TestStudioPreviewCredentialRollback(t *testing.T) {
	if !studioPreviewFixture(t) {
		return
	}
	channel = studioPreviewChannel
	const slot = "ORCA_STUDIO_GATEWAY_FIXTURE"
	if credentialsPath() != "" || upsertDotEnv(slot, "uninitialized") == nil || removeDotEnv(slot) == nil {
		t.Fatal("credential access before profile initialization")
	}
	dir := t.TempDir()
	t.Chdir(dir)
	if err := initializeStudioPreviewAt(dir); err != nil {
		t.Fatal(err)
	}
	if credentialsPath() != filepath.Join(dir, studioPreviewData, "orca", "credentials") ||
		upsertEnvFile(filepath.Join(dir, "external"), slot, "fake") == nil ||
		upsertDotEnv("APPDATA", "redirect") == nil || upsertDotEnv(slot, "fake\nOTHER=value") == nil {
		t.Fatal("accepted an invalid Studio credential path, slot or value")
	}
	app := &App{}
	result := gatewayconnect.Check{BaseURL: "http://127.0.0.1:5800/v1", Model: "fixture-chat"}
	ref, err := app.saveStudioModel(result, "", true)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.LoadForEdit(config.UserConfigPath())
	if p, ok := cfg.ResolveModel(ref); !ok || !p.Keyless || !p.NoProxy || p.APIKeyEnv != "" || cfg.DefaultModel != ref {
		t.Fatal("keyless loopback model was not saved as a direct default")
	}
	if _, err := os.Stat(credentialsPath()); !os.IsNotExist(err) {
		t.Fatal("keyless save created a credentials file")
	}
	if err := upsertDotEnv(slot, "keep-fixture"); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(credentialsPath())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.UserConfigPath(), []byte("invalid = ["), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.saveStudioModel(result, "rejected-fixture", false); err == nil {
		t.Fatal("saved over unreadable settings")
	}
	if after, err := os.ReadFile(credentialsPath()); err != nil || !bytes.Equal(before, after) {
		t.Fatal("failed settings write left a staged credential")
	}
	if err := os.Link(credentialsPath(), filepath.Join(dir, "fixture-alias")); err != nil {
		t.Fatal(err)
	}
	if upsertDotEnv(slot, "replacement") == nil || removeDotEnv(slot) == nil {
		t.Fatal("edited a hard-linked credential file")
	}
}

func TestStudioPreviewRefusesUnownedOrLinkedData(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, studioPreviewData)
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := prepareStudioPreviewData(root); err == nil {
		t.Fatal("adopted a pre-existing empty folder")
	}
	marker := filepath.Join(root, studioPreviewMarker)
	if err := os.WriteFile(marker, []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := prepareStudioPreviewData(root); err == nil {
		t.Fatal("adopted another profile")
	}
	root = filepath.Join(t.TempDir(), studioPreviewData)
	if err := prepareStudioPreviewData(root); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "outside")
	if err := os.WriteFile(target, []byte("fake"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(target, filepath.Join(root, "orca", "config.toml")); err != nil {
		t.Fatal(err)
	}
	if err := prepareStudioPreviewData(root); err == nil {
		t.Fatal("accepted hard-linked settings")
	}
}

func TestStudioPreviewRefusesRedirectedProfile(t *testing.T) {
	if !studioPreviewFixture(t) {
		return
	}
	base := t.TempDir()
	outside := filepath.Join(base, "other-profile")
	if err := os.Mkdir(outside, 0700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, studioPreviewData)
	browserBetaJunction(t, root, outside)
	if err := prepareStudioPreviewData(root); err == nil {
		t.Fatal("accepted a redirected profile")
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatal("wrote through a redirected profile")
	}
}
