//go:build windows && production && browserui

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	stdruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/lxn/win"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/desktop/browserhost"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	winopt "github.com/wailsapp/wails/v2/pkg/options/windows"
	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"
	"golang.org/x/sys/windows"
)

const (
	browserWailsUIOptInEnv = "ORCA_BROWSER_WAILS_UI_TEST"
	browserWailsUIChildEnv = "ORCA_BROWSER_WAILS_UI_TEST_CHILD"
	browserWailsUIRootEnv  = "ORCA_BROWSER_WAILS_UI_TEST_ROOT"
	browserWailsCaptureEnv = "ORCA_BROWSER_WAILS_CAPTURE_HELPER"
)

var browserWailsUIRequests atomic.Int32

type browserWailsUIDOMReport struct {
	Stage               string  `json:"stage"`
	Phase               string  `json:"phase,omitempty"`
	Error               string  `json:"error,omitempty"`
	OnboardingVisible   bool    `json:"onboardingVisible"`
	OnboardingSkipLabel string  `json:"onboardingSkipLabel,omitempty"`
	TabCount            int     `json:"tabCount"`
	SelectedTabs        int     `json:"selectedTabs"`
	NativeVisible       string  `json:"nativeVisible,omitempty"`
	Owner               string  `json:"owner,omitempty"`
	HiddenReason        string  `json:"hiddenReason,omitempty"`
	Address             string  `json:"address,omitempty"`
	Title               string  `json:"title,omitempty"`
	PanelWidth          float64 `json:"panelWidth,omitempty"`
	PanelHeight         float64 `json:"panelHeight,omitempty"`
	ViewportX           float64 `json:"viewportX,omitempty"`
	ViewportY           float64 `json:"viewportY,omitempty"`
	ViewportWidth       float64 `json:"viewportWidth,omitempty"`
	ViewportH           float64 `json:"viewportHeight,omitempty"`
}

// BrowserWailsUIFixture is test-only Wails binding used to report geometry from
// the real embedded frontend without exposing a production API for test data.
type BrowserWailsUIFixture struct {
	mu               sync.Mutex
	reports          []browserWailsUIDOMReport
	wake             chan struct{}
	captureGate      chan struct{}
	captureOnce      sync.Once
	conversationGate chan struct{}
	done             <-chan struct{}
}

func (f *BrowserWailsUIFixture) ReportBrowserUI(payload string) error {
	var report browserWailsUIDOMReport
	if err := json.Unmarshal([]byte(payload), &report); err != nil {
		return fmt.Errorf("decode browser UI DOM report: %w", err)
	}
	f.mu.Lock()
	f.reports = append(f.reports, report)
	f.mu.Unlock()
	select {
	case f.wake <- struct{}{}:
	default:
	}
	return nil
}

func (f *BrowserWailsUIFixture) WaitForBrowserUICapture() {
	<-f.captureGate
}

func (f *BrowserWailsUIFixture) WaitForConversationCheck() {
	select {
	case <-f.conversationGate:
	case <-f.done:
	}
}

func (f *BrowserWailsUIFixture) allowOverlayCheck() {
	f.captureOnce.Do(func() { close(f.captureGate) })
}

func (f *BrowserWailsUIFixture) next(ctx context.Context) (browserWailsUIDOMReport, error) {
	for {
		f.mu.Lock()
		if len(f.reports) > 0 {
			report := f.reports[0]
			f.reports = f.reports[1:]
			f.mu.Unlock()
			return report, nil
		}
		f.mu.Unlock()
		select {
		case <-ctx.Done():
			return browserWailsUIDOMReport{}, ctx.Err()
		case <-f.wake:
		}
	}
}

func TestBrowserPreviewInProductionUI(t *testing.T) {
	if os.Getenv(browserWailsCaptureEnv) == "1" {
		captureBrowserWailsWindowHelper(t)
		return
	}
	if os.Getenv(browserWailsUIOptInEnv) != "1" {
		t.Skip("set ORCA_BROWSER_WAILS_UI_TEST=1 to run the production-assets Wails browser UI acceptance test")
	}
	if os.Getenv(browserWailsUIChildEnv) == "1" {
		runBrowserWailsUIChild(t)
		return
	}

	root := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestBrowserPreviewInProductionUI$", "-test.timeout=100s", "-test.v")
	cmd.Env = append(os.Environ(), browserWailsUIOptInEnv+"=1", browserWailsUIChildEnv+"=1", browserWailsUIRootEnv+"="+root)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start isolated production UI Wails process: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		cleanupErr := releaseBrowserWailsUIRoot(root)
		if err != nil {
			t.Fatalf("production UI Wails test failed: %v (isolated profile cleanup: %v)\nstdout:\n%s\nstderr:\n%s", err, cleanupErr, stdout.String(), stderr.String())
		}
		if cleanupErr != nil {
			t.Fatalf("production UI Wails test passed, but isolated profile was not released within bound: %v", cleanupErr)
		}
		t.Logf("isolated Wails UI child output:\n%s", stdout.String())
	case <-time.After(95 * time.Second):
		killErr := cmd.Process.Kill()
		select {
		case waitErr := <-done:
			cleanupErr := releaseBrowserWailsUIRoot(root)
			t.Fatalf("production UI Wails test exceeded 95 seconds; child was terminated (kill: %v, wait: %v, profile cleanup: %v)\nstdout:\n%s\nstderr:\n%s", killErr, waitErr, cleanupErr, stdout.String(), stderr.String())
		case <-time.After(8 * time.Second):
			t.Fatalf("production UI Wails test exceeded 95 seconds and child did not exit within cleanup bound (kill: %v); isolated profile was retained at %s\nstdout:\n%s\nstderr:\n%s", killErr, root, stdout.String(), stderr.String())
		}
	}
}

func releaseBrowserWailsUIRoot(root string) error {
	deadline := time.Now().Add(8 * time.Second)
	for {
		if err := os.RemoveAll(root); err == nil {
			return nil
		} else if time.Now().After(deadline) {
			return fmt.Errorf("remove isolated profile %s: %w", root, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func runBrowserWailsUIChild(t *testing.T) {
	t.Helper()
	root := strings.TrimSpace(os.Getenv(browserWailsUIRootEnv))
	if root == "" || !filepath.IsAbs(root) {
		t.Fatalf("isolated UI test root must be absolute, got %q", root)
	}
	channel = browserPreviewChannel
	if err := os.Setenv(browserPreviewHomeEnv, filepath.Join(root, "browser-preview-home")); err != nil {
		t.Fatal(err)
	}
	if err := isolateBrowserPreview(); err != nil {
		t.Fatalf("isolate browser preview before App construction: %v", err)
	}

	browserWailsUIRequests.Store(0)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		browserWailsUIRequests.Add(1)
		_, _ = fmt.Fprint(w, `<!doctype html><html><head><meta charset="utf-8"><title>ORCA Browser UI fixture</title></head><body style="background:#168276;color:white;font:18px system-ui;padding:24px"><main><h1>Local browser preview acceptance</h1><p>Only this httptest server is navigated.</p><button style="font:inherit;padding:10px" onclick="document.querySelector('output').textContent='Click count: '+(++window.count)">Test click</button> <output>Click count: 0</output><script>window.count=0</script></main></body></html>`)
	}))
	defer server.Close()

	app := NewApp()
	topicID := newTopicID()
	workspace, err := ensureIndependentWorkspaceRoot(topicID)
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureTopicIndexed("global", workspace, topicID, "Browser UI acceptance", topicTitleSourceManual); err != nil {
		t.Fatal(err)
	}
	app.mu.Lock()
	ownerID := "browser-ui-fixture-owner"
	app.tabs[ownerID] = &WorkspaceTab{ID: ownerID, Scope: "global", TopicID: topicID, WorkspaceRoot: workspace, TopicTitle: "Browser UI acceptance", Label: "fixture", Ready: true, promptMode: promptModeCoding}
	app.tabOrder = []string{ownerID}
	app.activeTabID = ownerID
	app.mu.Unlock()
	if app.browser == nil || !app.BrowserAvailable() {
		t.Fatal("browser preview service was not initialized for the isolated Windows fixture")
	}
	if err := app.SetDesktopCheckUpdates(false); err != nil {
		t.Fatalf("disable frontend update polling in isolated config: %v", err)
	}

	dom := &BrowserWailsUIFixture{wake: make(chan struct{}, 1), captureGate: make(chan struct{}), conversationGate: make(chan struct{}, 2)}
	evidenceDir := browserWailsUIEvidenceDir(t)
	budget := 45 * time.Second
	if os.Getenv("ORCA_QA_MODEL_URL") != "" {
		budget = 88 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	dom.done = ctx.Done()
	result := make(chan error, 1)
	quit := make(chan context.Context, 1)
	go func() {
		stdruntime.LockOSThread()
		defer stdruntime.UnlockOSThread()
		result <- wails.Run(&options.App{
			Title: browserPreviewTitle, Width: 1240, Height: 820, MinWidth: 900, MinHeight: 620,
			Frameless:   desktopFrameless(stdruntime.GOOS, "modern"),
			StartHidden: true,
			AssetServer: &assetserver.Options{Assets: assets, Middleware: app.workspaceMediaMiddleware()},
			Bind:        []any{app, dom},
			OnStartup:   func(wctx context.Context) { app.ctx = wctx },
			OnDomReady: func(wctx context.Context) {
				wruntime.WindowShow(wctx)
				quit <- wctx
				go func() {
					err := exerciseBrowserWailsProductionUI(t, ctx, wctx, app, dom, ownerID, server.URL+"/", evidenceDir)
					if err != nil {
						t.Errorf("production UI browser preview: %v", err)
					}
					wruntime.Quit(wctx)
				}()
			},
			OnShutdown: app.shutdown,
			Windows: &winopt.Options{
				WindowClassName:     browserPreviewWindowClass,
				WebviewUserDataPath: browserPreviewWebviewDataPath(),
			},
		})
	}()

	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("Wails production UI run: %v", err)
		}
	case <-ctx.Done():
		select {
		case wctx := <-quit:
			wruntime.Quit(wctx)
		default:
		}
		select {
		case err := <-result:
			if err != nil {
				t.Errorf("Wails returned during timeout cleanup: %v", err)
			}
		case <-time.After(8 * time.Second):
			t.Error("Wails did not finish shutdown after runtime.Quit within 8 seconds")
		}
		t.Fatalf("Wails production UI did not finish within bound: %v", ctx.Err())
	}
}

func browserWailsUIEvidenceDir(t *testing.T) string {
	t.Helper()
	_, sourceFile, _, ok := stdruntime.Caller(0)
	if !ok {
		t.Fatal("locate production UI test source for evidence root")
	}
	root, err := filepath.Abs(filepath.Join(filepath.Dir(sourceFile), "..", ".tmp"))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "browser-preview-evidence", "wails-ui")
	if nominated := strings.TrimSpace(os.Getenv("ORCA_BROWSER_UI_EVIDENCE_DIR")); nominated != "" {
		if !filepath.IsAbs(nominated) {
			t.Fatal("ORCA_BROWSER_UI_EVIDENCE_DIR must be absolute")
		}
		dir, err = filepath.Abs(nominated)
		if err != nil {
			t.Fatal(err)
		}
		rel, relErr := filepath.Rel(root, dir)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			t.Fatalf("ORCA_BROWSER_UI_EVIDENCE_DIR must remain inside repository .tmp: %s", dir)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create isolated UI evidence directory: %v", err)
	}
	return dir
}

func captureWailsParentWindow(ctx context.Context, evidenceDir string) (string, error) {
	return captureWailsParentWindowClass(ctx, evidenceDir, browserhost.WindowClass)
}

func captureWailsParentWindowClass(ctx context.Context, evidenceDir, windowClass string) (string, error) {
	if windowClass != browserhost.WindowClass && windowClass != betaWindowClass {
		return "", fmt.Errorf("unsupported test window class %q", windowClass)
	}
	hwnd := findWailsWindowClass(windowClass)
	if hwnd == 0 {
		return "", fmt.Errorf("test-owned Wails parent HWND with class %q was not found", windowClass)
	}
	path, err := os.CreateTemp(evidenceDir, "browser-preview-window-*.png")
	if err != nil {
		return "", fmt.Errorf("reserve parent-window evidence path: %w", err)
	}
	evidencePath := path.Name()
	if err := path.Close(); err != nil {
		_ = os.Remove(evidencePath)
		return "", err
	}
	if err := os.Remove(evidencePath); err != nil {
		return "", fmt.Errorf("prepare parent-window evidence path: %w", err)
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBrowserPreviewInProductionUI$", "-test.timeout=8s")
	cmd.Env = append(os.Environ(),
		browserWailsCaptureEnv+"=1",
		"ORCA_BROWSER_WAILS_CAPTURE_HWND="+strconv.FormatUint(uint64(hwnd), 10),
		"ORCA_BROWSER_WAILS_CAPTURE_PID="+strconv.Itoa(os.Getpid()),
		"ORCA_BROWSER_WAILS_CAPTURE_PATH="+evidencePath,
		"ORCA_BROWSER_WAILS_CAPTURE_CLASS="+windowClass,
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		_ = os.Remove(evidencePath)
		return "", fmt.Errorf("bounded PrintWindow helper failed: %v: %s", err, strings.TrimSpace(string(output)))
	}
	data, err := os.ReadFile(evidencePath)
	if err != nil {
		return "", fmt.Errorf("read PrintWindow helper evidence: %w", err)
	}
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width < 100 || config.Height < 100 {
		_ = os.Remove(evidencePath)
		return "", fmt.Errorf("PrintWindow helper did not produce a valid full-window PNG (%dx%d): %v", config.Width, config.Height, err)
	}
	return evidencePath, nil
}

func captureBrowserWailsWindowHelper(t *testing.T) {
	t.Helper()
	hwnd, err := strconv.ParseUint(os.Getenv("ORCA_BROWSER_WAILS_CAPTURE_HWND"), 10, 64)
	if err != nil || hwnd == 0 {
		t.Fatalf("invalid test-owned Wails HWND: %v", err)
	}
	expectedPID, err := strconv.ParseUint(os.Getenv("ORCA_BROWSER_WAILS_CAPTURE_PID"), 10, 32)
	if err != nil || expectedPID == 0 {
		t.Fatalf("invalid Wails fixture process id: %v", err)
	}
	path := os.Getenv("ORCA_BROWSER_WAILS_CAPTURE_PATH")
	if !filepath.IsAbs(path) || filepath.Ext(path) != ".png" {
		t.Fatalf("invalid parent-window PNG output path %q", path)
	}
	user32 := windows.NewLazySystemDLL("user32.dll")
	if err := user32.Load(); err != nil {
		t.Fatalf("load user32 for bounded PrintWindow helper: %v", err)
	}
	// Match PrintWindow's physical pixels instead of allocating a DPI-virtualized
	// bitmap, which silently crops the right/bottom edges at 125% or 150% scale.
	stdruntime.LockOSThread()
	defer stdruntime.UnlockOSThread()
	dpi := user32.NewProc("SetThreadDpiAwarenessContext")
	previousDPI, _, dpiErr := dpi.Call(^uintptr(3)) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2
	if previousDPI == 0 {
		t.Fatalf("set physical-pixel capture context: %v", dpiErr)
	}
	defer dpi.Call(previousDPI)
	procIsWindow := user32.NewProc("IsWindow")
	procGetWindowThreadProcessID := user32.NewProc("GetWindowThreadProcessId")
	procGetClassName := user32.NewProc("GetClassNameW")
	procPrintWindow := user32.NewProc("PrintWindow")
	if ok, _, _ := procIsWindow.Call(uintptr(hwnd)); ok == 0 {
		t.Fatal("requested Wails HWND is not a live window")
	}
	var actualPID uint32
	procGetWindowThreadProcessID.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&actualPID)))
	if actualPID != uint32(expectedPID) {
		t.Fatalf("refusing to capture HWND from pid %d; expected isolated Wails fixture pid %d", actualPID, expectedPID)
	}
	var class [128]uint16
	expectedClass := os.Getenv("ORCA_BROWSER_WAILS_CAPTURE_CLASS")
	if expectedClass == "" {
		expectedClass = browserhost.WindowClass
	}
	if expectedClass != browserhost.WindowClass && expectedClass != betaWindowClass {
		t.Fatalf("unsupported capture class %q", expectedClass)
	}
	length, _, _ := procGetClassName.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&class[0])), uintptr(len(class)))
	if length == 0 || windows.UTF16ToString(class[:length]) != expectedClass {
		t.Fatalf("refusing to capture unexpected HWND class %q; expected %q", windows.UTF16ToString(class[:]), expectedClass)
	}
	var rect win.RECT
	if !win.GetWindowRect(win.HWND(hwnd), &rect) {
		t.Fatal("GetWindowRect failed for the identified Wails fixture window")
	}
	width, height := int(rect.Right-rect.Left), int(rect.Bottom-rect.Top)
	if width < 100 || height < 100 || width > 8192 || height > 8192 || width*height > 32*1024*1024 {
		t.Fatalf("refusing implausible Wails fixture window dimensions %dx%d", width, height)
	}
	dc := win.CreateCompatibleDC(0)
	if dc == 0 {
		t.Fatal("CreateCompatibleDC failed")
	}
	defer win.DeleteDC(dc)
	header := win.BITMAPINFOHEADER{BiSize: uint32(unsafe.Sizeof(win.BITMAPINFOHEADER{})), BiWidth: int32(width), BiHeight: -int32(height), BiPlanes: 1, BiBitCount: 32}
	var bits unsafe.Pointer
	bitmap := win.CreateDIBSection(dc, &header, 0, &bits, 0, 0)
	if bitmap == 0 || bits == nil {
		t.Fatal("CreateDIBSection failed for PrintWindow target")
	}
	defer win.DeleteObject(win.HGDIOBJ(bitmap))
	previous := win.SelectObject(dc, win.HGDIOBJ(bitmap))
	if previous == 0 {
		t.Fatal("SelectObject failed for PrintWindow target")
	}
	defer win.SelectObject(dc, previous)
	if ok, _, callErr := procPrintWindow.Call(uintptr(hwnd), uintptr(dc), 2); ok == 0 {
		t.Fatalf("PrintWindow(PW_RENDERFULLCONTENT=2) returned false: %v", callErr)
	}
	pixels := unsafe.Slice((*byte)(bits), width*height*4)
	colors := make(map[uint32]struct{}, 8)
	rgba := image.NewRGBA(image.Rect(0, 0, width, height))
	for i := 0; i < len(pixels); i += 4 {
		b, g, r := pixels[i], pixels[i+1], pixels[i+2]
		if len(colors) < 8 {
			colors[uint32(r)<<16|uint32(g)<<8|uint32(b)] = struct{}{}
		}
		rgba.Pix[i], rgba.Pix[i+1], rgba.Pix[i+2], rgba.Pix[i+3] = r, g, b, 255
	}
	if len(colors) < 2 {
		t.Fatalf("PrintWindow returned a uniform/blank image (%d distinct sampled colors); no evidence saved", len(colors))
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("create parent-window PNG: %v", err)
	}
	if err := png.Encode(file, rgba); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		t.Fatalf("encode parent-window PNG: %v", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		t.Fatalf("close parent-window PNG: %v", err)
	}
}

func exerciseBrowserWailsProductionUI(t *testing.T, ctx, wctx context.Context, app *App, fixture *BrowserWailsUIFixture, ownerID, address, evidenceDir string) error {
	defer fixture.allowOverlayCheck()
	search := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, `<!doctype html><html><head><title>Local search</title></head><body style="background:#168276;color:white;font:18px system-ui;padding:24px"><h1>Local search</h1><form onsubmit="event.preventDefault();document.querySelector('output').textContent='Result '+(++window.count)+': '+document.querySelector('input').value"><label>关键词<input style="font:inherit;width:60%"></label><button style="font:inherit">提交</button></form><output></output><script>window.count=0</script></body></html>`)
	}))
	defer search.Close()
	destination := search.URL + "/"
	wruntime.WindowExecJS(wctx, browserWailsUIFlow(address, destination))
	onboardingVisible, err := fixture.next(ctx)
	if err != nil {
		return fmt.Errorf("wait for visible first-run onboarding evidence: %w", err)
	}
	if onboardingVisible.Stage != "onboarding-visible" || onboardingVisible.Error != "" || !onboardingVisible.OnboardingVisible || !isOnboardingSkipLabel(onboardingVisible.OnboardingSkipLabel) {
		return fmt.Errorf("first-run onboarding/Skip control was not visibly available: %+v", onboardingVisible)
	}
	t.Logf("first-run onboarding was visible; the real Skip control passed viewport/hit-test checks (label=%q)", onboardingVisible.OnboardingSkipLabel)
	onboardingDismissed, err := fixture.next(ctx)
	if err != nil {
		return fmt.Errorf("wait for onboarding Skip completion: %w", err)
	}
	if onboardingDismissed.Stage != "onboarding-dismissed" || onboardingDismissed.Error != "" || onboardingDismissed.OnboardingVisible || !isOnboardingSkipLabel(onboardingDismissed.OnboardingSkipLabel) {
		return fmt.Errorf("real onboarding Skip did not dismiss the overlay: %+v", onboardingDismissed)
	}
	if app.NeedsOnboarding() {
		return fmt.Errorf("real onboarding Skip dismissed its UI but did not persist completion in the isolated test config")
	}
	t.Logf("real onboarding Skip completed and the modal is absent before Globe activation (label=%q)", onboardingDismissed.OnboardingSkipLabel)

	navigated, err := fixture.next(ctx)
	if err != nil {
		return fmt.Errorf("wait for actual embedded UI navigation report: %w", err)
	}
	if navigated.Stage != "navigated" {
		state := app.GetBrowserState(ownerID)
		app.browser.mu.Lock()
		owner := app.browser.owners[ownerID]
		active, viewportVisible := "", false
		if owner != nil {
			active, viewportVisible = owner.active, owner.viewport.Visible
		}
		createdTabs := 0
		createdURLs := make([]string, 0, len(app.browser.tabs))
		for _, tab := range app.browser.tabs {
			if tab.created {
				createdTabs++
				createdURLs = append(createdURLs, tab.URL)
			}
		}
		app.browser.mu.Unlock()
		return fmt.Errorf("UI phase=%s stage=%s error=%s; DOM tabs=%d selected=%d nativeVisible=%s owner=%s address=%s title=%q viewport=%.0fx%.0f; App supported=%v active=%s tabs=%d hostCreated=%d hostURLs=%v ownerActive=%s viewportVisible=%v error=%q",
			navigated.Phase, navigated.Stage, navigated.Error, navigated.TabCount, navigated.SelectedTabs, navigated.NativeVisible, navigated.Owner, navigated.Address, navigated.Title, navigated.ViewportWidth, navigated.ViewportH,
			state.Supported, state.ActiveTabID, len(state.Tabs), createdTabs, createdURLs, active, viewportVisible, state.Error)
	}
	if navigated.Error != "" || navigated.Address != address {
		return fmt.Errorf("local navigation DOM evidence mismatch: %+v", navigated)
	}
	if navigated.ViewportWidth < 200 || navigated.ViewportH < 100 {
		return fmt.Errorf("browser panel viewport has implausible DOM geometry: %+v", navigated)
	}

	state := app.GetBrowserState(ownerID)
	if !state.Supported || state.Error != "" || state.ActiveTabID == "" || len(state.Tabs) == 0 {
		return fmt.Errorf("App binding did not create browserhost tab: %+v", state)
	}
	activeURL := ""
	for _, browserTab := range state.Tabs {
		if browserTab.ID == state.ActiveTabID {
			activeURL = browserTab.URL
		}
	}
	if activeURL != address || browserWailsUIRequests.Load() == 0 {
		return fmt.Errorf("native browser did not complete local httptest navigation: activeURL=%q requests=%d", activeURL, browserWailsUIRequests.Load())
	}
	_, finish, err := app.browser.beginTask(computerParentTestContext(t), ownerID, "stale-fixture", state.ActiveTabID, "test/model")
	if err != nil {
		return err
	}
	finish(browserhost.ErrStaleObservation)
	expired, err := fixture.next(ctx)
	if err != nil || expired.Stage != "expired" || expired.NativeVisible != "true" || expired.Address != address {
		return fmt.Errorf("stale observation obscured the page: %+v, err=%v", expired, err)
	}
	app.browser.mu.Lock()
	owner := app.browser.owners[ownerID]
	if navigated.TabCount != 2 || navigated.SelectedTabs != 1 || navigated.NativeVisible != "true" || owner == nil || owner.active != state.ActiveTabID || !owner.viewport.Visible {
		app.browser.mu.Unlock()
		return fmt.Errorf("work monitor obscured browser: DOM visible=%s, selected=%d, address=%q, native viewport not established", navigated.NativeVisible, navigated.SelectedTabs, navigated.Address)
	}
	viewport := owner.viewport
	tab := app.browser.tabs[state.ActiveTabID]
	created := tab != nil && tab.created
	app.browser.mu.Unlock()
	if !created {
		return fmt.Errorf("browserService tab %q was not created by the real UI", state.ActiveTabID)
	}
	physicalViewport := physicalBrowserViewport(viewport)
	if err := verifyWailsChildBounds(ctx, physicalViewport); err != nil {
		return fmt.Errorf("native browserhost viewport does not match production DOM viewport: %w (DOM %+v)", err, navigated)
	}

	screenshotCtx, cancelScreenshot := context.WithTimeout(ctx, 6*time.Second)
	pngJSON, err := app.browser.host.Command(screenshotCtx, state.ActiveTabID, "screenshot", "")
	cancelScreenshot()
	var captureErr error
	var pagePNG []byte
	if err != nil {
		observeCtx, cancelObserve := context.WithTimeout(ctx, 4*time.Second)
		observation, observeErr := app.browser.host.Observe(observeCtx, state.ActiveTabID)
		cancelObserve()
		if observeErr == nil && len(observation.Screenshot) > 0 {
			if observation.MIME == "image/png" {
				pagePNG = observation.Screenshot
			} else if observation.MIME == "image/jpeg" {
				img, decodeErr := jpeg.Decode(bytes.NewReader(observation.Screenshot))
				if decodeErr == nil {
					var encoded bytes.Buffer
					if encodeErr := png.Encode(&encoded, img); encodeErr == nil {
						pagePNG = encoded.Bytes()
					}
				}
			}
		}
		if len(pagePNG) == 0 {
			diagnosticCtx, cancelDiagnostic := context.WithTimeout(ctx, 3*time.Second)
			stateJSON, stateErr := app.browser.host.Command(diagnosticCtx, state.ActiveTabID, "state", "")
			cancelDiagnostic()
			captureErr = fmt.Errorf("capture browserhost page PNG: %w; native Observe=%v mime=%q bytes=%d blocked=%q; immediate native state=%s (state command: %v)", err, observeErr, observation.MIME, len(observation.Screenshot), observation.ScreenshotBlocked, stateJSON, stateErr)
		}
	} else {
		var screenshot struct {
			Data string `json:"data"`
		}
		if err = json.Unmarshal([]byte(pngJSON), &screenshot); err != nil {
			captureErr = fmt.Errorf("decode browserhost PNG response: %w", err)
		} else {
			pagePNG, err = base64.StdEncoding.DecodeString(screenshot.Data)
			if err != nil || len(pagePNG) < 100 || string(pagePNG[:8]) != "\x89PNG\r\n\x1a\n" {
				captureErr = fmt.Errorf("browserhost returned invalid page PNG (%d bytes): %v", len(pagePNG), err)
			}
		}
	}
	if captureErr == nil {
		if len(pagePNG) < 100 || string(pagePNG[:8]) != "\x89PNG\r\n\x1a\n" {
			captureErr = fmt.Errorf("browserhost capture did not produce a valid PNG (%d bytes)", len(pagePNG))
		} else if evidence, createErr := os.CreateTemp(evidenceDir, "browser-preview-ui-*.png"); createErr != nil {
			captureErr = fmt.Errorf("create browser page evidence file: %w", createErr)
		} else {
			if _, writeErr := evidence.Write(pagePNG); writeErr != nil {
				captureErr = fmt.Errorf("write browser page evidence: %w", writeErr)
			}
			if closeErr := evidence.Close(); closeErr != nil && captureErr == nil {
				captureErr = closeErr
			}
		}
	}
	windowPNG, windowCaptureErr := captureWailsParentWindow(ctx, evidenceDir)
	if windowCaptureErr != nil {
		return fmt.Errorf("test window capture required to verify browser pixels: %w", windowCaptureErr)
	} else {
		t.Logf("PrintWindow(PW_RENDERFULLCONTENT=2) captured only test-owned Wails HWND class=%q pid=%d: %s", browserhost.WindowClass, os.Getpid(), windowPNG)
		if err := verifyBrowserPaint(windowPNG, physicalViewport); err != nil {
			return err
		}
	}
	if os.Getenv("ORCA_BROWSER_POINTER_TEST") == "1" {
		if err := exerciseBrowserAgentClick(t, ctx, app, ownerID, state.ActiveTabID, address, evidenceDir); err != nil {
			return err
		}
		if err := exerciseBrowserInterruptions(t, ctx, wctx, app, ownerID, state.ActiveTabID, evidenceDir); err != nil {
			return err
		}
		if err := exerciseBrowserCrossOrigin(t, ctx, app, ownerID, state.ActiveTabID, address, destination, evidenceDir); err != nil {
			return err
		}
		if err := prepareBrowserChat(t, ctx, address); err != nil {
			return fmt.Errorf("prepare isolated browser chat: %w", err)
		}
	}
	afterTask := app.GetBrowserState(ownerID)
	fixture.allowOverlayCheck()
	if err := checkConversationRoundTrip(t, ctx, app, fixture, ownerID, afterTask.ActiveTabID, evidenceDir); err != nil {
		return err
	}

	overlay, err := fixture.next(ctx)
	if err != nil {
		return fmt.Errorf("wait for Settings overlay UI report: %w", err)
	}
	if overlay.Stage != "overlay" || overlay.Error != "" {
		return fmt.Errorf("Settings overlay report failed: %+v", overlay)
	}
	hideDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(hideDeadline) {
		app.browser.mu.Lock()
		owner = app.browser.owners[ownerID]
		hidden := owner != nil && !owner.viewport.Visible && app.browser.shownOwner != ownerID
		app.browser.mu.Unlock()
		if hidden && verifyWailsChildHidden(ctx) == nil {
			if captureErr != nil {
				return fmt.Errorf("Settings overlay hid the native browser child, but page screenshot evidence is unavailable: %w", captureErr)
			}
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("browser child remained visible behind Settings overlay")
}

func checkConversationRoundTrip(t *testing.T, ctx context.Context, app *App, fixture *BrowserWailsUIFixture, ownerID, pageID, evidenceDir string) error {
	t.Helper()
	stages := []string{"fresh"}
	if os.Getenv("ORCA_BROWSER_POINTER_TEST") == "1" {
		stages = append(stages, "folded", "other-during-approval", "back-folded", "chat-click")
	}
	var pendingOwner, pendingTask, pendingAction string
	for _, stage := range append(stages, "restored", "manual", "returned") {
		report, err := fixture.next(ctx)
		if err != nil || report.Stage != stage || report.Error != "" {
			if path, captureErr := captureWailsParentWindow(ctx, evidenceDir); captureErr == nil {
				t.Logf("conversation failure evidence: %s", path)
			}
			return fmt.Errorf("conversation %s: %+v, err=%v", stage, report, err)
		}
		app.mu.Lock()
		current := app.activeTabID
		app.mu.Unlock()
		b := app.browser
		b.mu.Lock()
		owner := b.owners[ownerID]
		copying := stage == "manual"
		if owner == nil || b.tabs[pageID] == nil || (owner.active != pageID) != copying {
			b.mu.Unlock()
			return fmt.Errorf("%s lost original page", stage)
		}
		v, shown, other := owner.viewport, b.shownOwner, b.owners[current]
		activeID := owner.active
		tabCount := 2
		if copying {
			tabCount++
		}
		hasPage := other != nil && other.active != ""
		if stage == "chat-click" {
			if current == ownerID || shown != current || report.Owner != current || v.Visible || !hasPage ||
				other.taskState != "succeeded" || !other.viewport.Visible || other.viewport.TabID != other.active {
				b.mu.Unlock()
				return fmt.Errorf("composer click must belong to the new conversation: %+v", report)
			}
			v, activeID, tabCount = other.viewport, other.active, 1
		}
		b.mu.Unlock()
		folded := stage == "folded" || stage == "back-folded"
		if folded {
			s := app.GetBrowserState(current)
			if current == "" || current == ownerID || shown != "" || v.Visible || report.NativeVisible == "true" ||
				!s.Busy || s.TaskID == "" || s.ControlledTabID == "" || s.ActiveTabID != s.ControlledTabID ||
				s.Approval == nil || s.Approval.ID == "" || s.Approval.Kind != "action" {
				return fmt.Errorf("%s: hidden task must retain an actionable prompt, shown=%q state=%q report=%+v", stage, shown, s.TaskState, report)
			}
			if stage == "folded" {
				pendingOwner, pendingTask, pendingAction = current, s.TaskID, s.Approval.ID
			} else if current != pendingOwner || s.TaskID != pendingTask || s.Approval.ID != pendingAction {
				return errors.New("switching conversations replaced the pending action")
			}
			if err := verifyWailsChildHidden(ctx); err != nil {
				return fmt.Errorf("%s: %w", stage, err)
			}
		} else if stage == "fresh" {
			if current == "" || current == ownerID || report.TabCount != 0 || hasPage || shown != "" || v.Visible {
				return fmt.Errorf("new conversation inherited browser: current=%q shown=%q viewport=%+v report=%+v", current, shown, v, report)
			}
			if err := verifyWailsChildHidden(ctx); err != nil {
				return fmt.Errorf("fresh conversation: %w", err)
			}
		} else if (stage != "chat-click" && current != ownerID) || shown != current || report.Owner != current || report.NativeVisible != "true" || report.TabCount != tabCount || report.SelectedTabs != 1 || !v.Visible || v.TabID != activeID {
			return fmt.Errorf("original conversation failed to restore: current=%q shown=%q viewport=%+v report=%+v", current, shown, v, report)
		}
		path, err := captureWailsParentWindow(ctx, evidenceDir)
		if err != nil {
			return err
		}
		if stage != "fresh" && !folded {
			if err := verifyBrowserPaint(path, physicalBrowserViewport(v)); err != nil {
				return fmt.Errorf("restored page: %w", err)
			}
			if os.Getenv("ORCA_BROWSER_POINTER_TEST") == "1" {
				// A focus event after a switch can invalidate a read while it
				// is running. Re-observe only; a navigation would lose the form.
				verifyCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				for {
					obs, err := b.host.Observe(verifyCtx, activeID)
					if errors.Is(err, browserhost.ErrStaleObservation) && verifyCtx.Err() == nil {
						time.Sleep(50 * time.Millisecond)
						continue
					}
					if err != nil {
						return fmt.Errorf("read restored page: %w", err)
					}
					if copying && (strings.Contains(obs.Text, "Result 1:") || !strings.Contains(obs.Text, "Local search")) {
						return fmt.Errorf("manual tab not a fresh visit: %q", obs.Text)
					}
					if stage == "chat-click" {
						if !strings.Contains(obs.Text, "Click count: 1") {
							return fmt.Errorf("click in new conversation not verified: %q", obs.Text)
						}
						break
					}
					if !copying && !strings.Contains(obs.Text, "Result 1: 测试新闻") {
						return fmt.Errorf("restored page lost its in-memory result: %q", obs.Text)
					}
					break
				}
			}
		}
		if stage == "other-during-approval" || stage == "back-folded" || stage == "chat-click" {
			app.monitor.mu.Lock()
			live := app.monitor.tab == current && app.monitor.store.Active()
			app.monitor.mu.Unlock()
			if !live {
				return fmt.Errorf("%s: work monitor did not follow the active conversation", stage)
			}
		}
		t.Logf("conversation %s: %s", stage, path)
		fixture.conversationGate <- struct{}{}
	}
	return nil
}

// This provider proposes actions from the actual native DOM. The renderer,
// consent buttons, input dispatch and completion observation are all real.
func syntheticBrowserPage(request provider.Request) browserhost.Observation {
	var page browserhost.Observation
	for i := len(request.Messages) - 1; i >= 0; i-- {
		raw := request.Messages[i].Content
		start := strings.Index(raw, "{\"")
		if start >= 0 && json.Unmarshal([]byte(raw[start:]), &page) == nil && page.TabID != "" {
			return page
		}
	}
	return browserhost.Observation{}
}

func exerciseBrowserCrossOrigin(t *testing.T, ctx context.Context, app *App, ownerID, tabID, source, destination, evidenceDir string) error {
	const query = "测试新闻"
	const expected = "Result 1: " + query
	navigation, typing, submission, verified := 0, 0, 0, false
	prov := &controlTestProvider{stream: func(_ context.Context, r provider.Request) (<-chan provider.Chunk, error) {
		if ch, ok := browserProbeReply(r); ok {
			return ch, nil
		}
		page := syntheticBrowserPage(r)
		if page.TabID != tabID || (page.URL != source && page.URL != destination) {
			return nil, fmt.Errorf("unexpected tab or origin: %q %q", page.TabID, page.URL)
		}
		if len(r.Tools) == 0 {
			verified = page.URL == destination && strings.Contains(page.Text, expected)
			if !verified {
				return nil, fmt.Errorf("submitted query not observed: %s", page.Text)
			}
			return controlChunks(provider.Chunk{Type: provider.ChunkText, Text: `{"satisfied":true,"reason":"one result for expected query"}`}), nil
		}
		action := func(kind string, args map[string]string) (<-chan provider.Chunk, error) {
			args["kind"] = kind
			raw, _ := json.Marshal(args)
			return browserCall(fmt.Sprintf("local-%s-%d", kind, navigation+typing+submission), "browser_action", string(raw)), nil
		}
		if page.URL == source && navigation == 0 {
			navigation++
			return action("navigate", map[string]string{"url": destination})
		}
		if page.URL != destination {
			return nil, fmt.Errorf("stale source page after cross-origin navigation")
		}
		if strings.Contains(page.Text, expected) {
			return browserCall("finish-query", "browser_complete", `{"summary":"verified local query"}`), nil
		}
		for _, e := range page.Elements {
			if typing == 0 && (e.Role == "input" || e.Role == "textbox" || e.Role == "searchbox") {
				typing++
				return action("type", map[string]string{"elementId": e.ID, "text": query})
			}
			if typing == 1 && submission == 0 && e.Role == "button" && e.Name == "提交" {
				submission++
				return action("click", map[string]string{"elementId": e.ID})
			}
		}
		return nil, fmt.Errorf("no next target on local search page: %s, elements=%+v", page.Text, page.Elements)
	}}
	task := browserTaskInput{Goal: "从当前标签前往 " + destination + "，在关键词输入框输入 " + query + "，点击提交一次。", Criteria: expected, Restrictions: "Use navigate, type and a DOM click on the submit button. Never submit twice. Only use these two local pages.", TabID: tabID}
	var driver provider.Provider = prov
	modelName := "synthetic/script"
	budget := 22 * time.Second
	if os.Getenv("ORCA_QA_MODEL_URL") != "" && !liveComposerEnabled() {
		live, closeModel, err := testutil.LocalBrowserModel(ctx)
		if err != nil {
			return err
		}
		defer closeModel()
		driver = guardedLocalSearch(t, live, tabID, source, destination, query, &navigation, &typing, &submission, &verified)
		modelName = "isolated/local-model"
		budget = 65 * time.Second
	}
	runCtx, cancel := context.WithTimeout(computerParentTestContext(t), budget)
	defer cancel()
	if _, err := app.browser.run(runCtx, ownerID, "fixture-query", task, driver, modelName); err != nil {
		return fmt.Errorf("cross-site search navigation=%d type=%d submit=%d: %w", navigation, typing, submission, err)
	}
	state := app.GetBrowserState(ownerID)
	if !verified || state.ActiveTabID != tabID || state.Busy || navigation != 1 || typing != 1 || submission != 1 {
		return fmt.Errorf("search incomplete or moved to another tab")
	}
	time.Sleep(250 * time.Millisecond)
	path, err := captureWailsParentWindow(ctx, evidenceDir)
	if err != nil {
		return err
	}
	app.browser.mu.Lock()
	v := app.browser.owners[ownerID].viewport
	app.browser.mu.Unlock()
	if v.TabID != tabID || !v.Visible {
		return fmt.Errorf("search results hidden")
	}
	if err := verifyBrowserPaint(path, physicalBrowserViewport(v)); err != nil {
		return err
	}
	t.Logf("cross-origin navigated once, typed Chinese once, submitted once, verified new visible result: %s", path)
	return nil
}

func exerciseBrowserAgentClick(t *testing.T, ctx context.Context, app *App, ownerID, tabID, address, evidenceDir string) error {
	var captureErr error
	var clicked, verified bool
	var target browserhost.Element
	capture := func(active bool) error {
		app.browser.mu.Lock()
		v := app.browser.owners[ownerID].viewport
		app.browser.mu.Unlock()
		if !v.Visible || v.TabID != tabID {
			return fmt.Errorf("native pane is hidden or switched during click")
		}
		path, err := captureWailsParentWindow(ctx, evidenceDir)
		if err != nil {
			return err
		}
		t.Logf("controlled=%t window evidence: %s", active, path)
		return verifyClickPointer(path, v, target, active)
	}
	proposals := 0
	prov := &controlTestProvider{stream: func(_ context.Context, request provider.Request) (<-chan provider.Chunk, error) {
		if ch, ok := browserProbeReply(request); ok {
			return ch, nil
		}
		page := syntheticBrowserPage(request)
		if page.URL != address || page.TabID != tabID {
			return nil, fmt.Errorf("wrong page in synthetic decision: %q, %q", page.URL, page.TabID)
		}
		if len(request.Tools) == 0 {
			verified = clicked && strings.Contains(page.Text, "Click count: 1") && !strings.Contains(page.Text, "Click count: 2")
			if !verified {
				return nil, fmt.Errorf("fresh observation missing exact click count")
			}
			return controlChunks(provider.Chunk{Type: provider.ChunkText, Text: `{"satisfied":true,"reason":"one observed click"}`}), nil
		}
		if strings.Contains(page.Text, "Click count: 1") {
			clicked = true
			time.Sleep(320 * time.Millisecond)
			captureErr = capture(true)
			return browserCall("done", "browser_complete", `{"summary":"observed one click"}`), nil
		}
		for _, e := range page.Elements {
			if e.Role == "button" && e.Name == "Test click" && proposals < 3 {
				proposals++
				target = e
				body, _ := json.Marshal(map[string]string{"kind": "click", "elementId": e.ID})
				return browserCall(fmt.Sprintf("click-%d", proposals), "browser_action", string(body)), nil
			}
		}
		return nil, fmt.Errorf("no actionable button after %d proposals: %s", proposals, page.Text)
	}}
	task := browserTaskInput{Goal: "Click Test click once", Criteria: "Click count: 1", TabID: tabID}
	runCtx, cancel := context.WithTimeout(computerParentTestContext(t), 20*time.Second)
	defer cancel()
	summary, err := app.browser.run(runCtx, ownerID, "agent-click", task, prov, "synthetic/script")
	if err != nil {
		return fmt.Errorf("real browser click workflow: %w", err)
	}
	if !verified || summary != "observed one click" || app.GetBrowserState(ownerID).Busy {
		return fmt.Errorf("native click did not finish or release control")
	}
	if captureErr != nil {
		return captureErr
	}
	if proposals != 1 {
		return fmt.Errorf("expected one approved proposal without re-observation, got %d", proposals)
	}
	time.Sleep(200 * time.Millisecond)
	if err := capture(false); err != nil {
		return err
	}
	t.Log("confirmed one proposal, one visible click, and pointer removal")
	return nil
}

func exerciseBrowserInterruptions(t *testing.T, ctx, wctx context.Context, app *App, ownerID, tabID, evidenceDir string) error {
	for _, tc := range []struct{ icon, state string }{{"square-stop", "cancelled"}, {"hand", "taken_over"}} {
		prov := &controlTestProvider{stream: func(taskCtx context.Context, r provider.Request) (<-chan provider.Chunk, error) {
			if ch, ok := browserProbeReply(r); ok {
				return ch, nil
			}
			if page := syntheticBrowserPage(r); page.TabID != tabID || !strings.Contains(page.Text, "Click count: 1") {
				return nil, errors.New("expected original page with a single click")
			}
			// Use the real toolbar, from a deliberately stalled model turn. Check
			// the hit target so off-screen or occluded buttons cannot pass.
			wruntime.WindowExecJS(wctx, fmt.Sprintf(`(()=>{
 const deadline=Date.now()+4200;
 const click=()=>{
   const button=document.querySelector('.browser-panel__task button:has(svg.lucide-%s)');
   if(button && !button.disabled && document.querySelector('.browser-panel[data-native-visible=true]')) {
     const r=button.getBoundingClientRect();
     if(button.contains(document.elementFromPoint(r.left+r.width/2,r.top+r.height/2))) {
       button.click();return;
     }
   }
   if(Date.now()<deadline)setTimeout(click,60);
 };
 click();
})()`, tc.icon))
			select {
			case <-taskCtx.Done():
				return nil, taskCtx.Err()
			case <-time.After(6 * time.Second):
				return nil, errors.New("toolbar did not cancel the model")
			}
		}}
		task := browserTaskInput{Goal: "Wait on the test page", Criteria: "User interrupts", TabID: tabID}
		runCtx, cancel := context.WithTimeout(computerParentTestContext(t), 12*time.Second)
		_, err := app.browser.run(runCtx, ownerID, tc.icon, task, prov, "synthetic/script")
		cancel()
		state := app.GetBrowserState(ownerID)
		if !errors.Is(err, context.Canceled) || state.TaskState != tc.state || state.Busy || state.ControlledTabID != "" ||
			state.Error != "" || state.ActiveTabID != tabID || !state.PageReady {
			return fmt.Errorf("toolbar %s: result=%v state=%q busy=%t ready=%t alert=%q", tc.icon, err, state.TaskState, state.Busy, state.PageReady, state.Error)
		}
		time.Sleep(270 * time.Millisecond)
		app.browser.mu.Lock()
		v := app.browser.owners[ownerID].viewport
		app.browser.mu.Unlock()
		if !v.Visible || v.TabID != tabID {
			return fmt.Errorf("page hidden after %s", tc.state)
		}
		path, err := captureWailsParentWindow(ctx, evidenceDir)
		if err != nil {
			return err
		}
		if err := verifyBrowserPaint(path, physicalBrowserViewport(v)); err != nil {
			return err
		}
		t.Logf("toolbar %s retained native page without an error: %s", tc.state, path)
	}
	return nil
}

func verifyClickPointer(path string, v BrowserViewport, target browserhost.Element, active bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		return err
	}
	px := int((v.X + target.X + target.W/2) * v.Scale)
	py := int((v.Y + target.Y + target.H/2) * v.Scale)
	count := 0
	for x := px - 6; x < px+int(38*v.Scale); x++ {
		for y := py - 6; y < py+int(42*v.Scale); y++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if r>>8 < 45 && g>>8 >= 85 && g>>8 < 150 && b>>8 > 225 {
				count++
			}
		}
	}
	if active && count < 40 || !active && count != 0 {
		return fmt.Errorf("expected pointer active=%t at (%d,%d); found %d blue pixels in %s", active, px, py, count, path)
	}
	return verifyBrowserPaint(path, physicalBrowserViewport(v))
}

func physicalBrowserViewport(v BrowserViewport) BrowserViewport {
	v.X *= v.Scale
	v.Y *= v.Scale
	v.Width *= v.Scale
	v.Height *= v.Scale
	v.Scale = 1
	return v
}

// The renderer can have a valid title and screenshot behind a hidden HWND.
// Check the colored local page inside the actual parent window as well.
func verifyBrowserPaint(path string, viewport BrowserViewport) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	window, err := png.Decode(file)
	if err != nil {
		return err
	}
	left, top := int(viewport.X), int(viewport.Y)
	width, height := int(viewport.Width), int(viewport.Height)
	matches := 0
	for i := 1; i < 10; i++ {
		for j := 1; j < 10; j++ {
			r, g, b, _ := window.At(left+width*i/10, top+height*j/10).RGBA()
			if r>>8 < 40 && g>>8 >= 116 && g>>8 <= 143 && b>>8 >= 102 && b>>8 <= 132 {
				matches++
			}
		}
	}
	if matches < 50 {
		return fmt.Errorf("expected active page pixels in the dock, found %d of 81 samples in %s", matches, path)
	}
	return nil
}

func isOnboardingSkipLabel(label string) bool {
	label = strings.Join(strings.Fields(label), " ")
	return label == "暂不配置，进入应用" || label == "Skip setup and open the app"
}

func browserWailsUIFlow(address, destination string) string {
	encoded, _ := json.Marshal([]string{address, destination})
	script := `(async()=>{
const [target,destination]=__TARGET__,failures=[];let phase="locate-globe",onboardingSkipLabel="";
window.addEventListener("error",e=>failures.push("error:"+e.message));
window.addEventListener("unhandledrejection",e=>failures.push("promise:"+String(e.reason)));
const report=(stage,error="")=>{
 const panel=document.querySelector(".browser-panel"),view=document.querySelector(".browser-panel__viewport"),input=document.querySelector(".browser-panel__address input");
 const onboarding=document.querySelector(".onboarding [role=dialog][aria-modal=true]"),skip=onboarding?.querySelector("button.onboarding__skip");
 const tabs=[...document.querySelectorAll(".dock-tab [role=tab]")].filter(x=>x.querySelector("svg.lucide-globe")),tab=tabs.find(x=>x.getAttribute("aria-selected")==="true")||tabs[0],p=view?.getBoundingClientRect(),r=panel?.getBoundingClientRect();
 return window.go.main.BrowserWailsUIFixture.ReportBrowserUI(JSON.stringify({stage,phase,error,onboardingVisible:!!onboarding,onboardingSkipLabel:skip?.textContent?.trim()||onboardingSkipLabel,tabCount:tabs.length,selectedTabs:tabs.filter(x=>x.getAttribute("aria-selected")==="true").length,nativeVisible:panel?.dataset.nativeVisible||"",hiddenReason:panel?.dataset.hiddenReason||'',owner:panel?.dataset.ownerTabId||"",address:input?.value||"",title:tab?.textContent||"",panelWidth:r?.width||0,panelHeight:r?.height||0,viewportX:p?.x||0,viewportY:p?.y||0,viewportWidth:p?.width||0,viewportHeight:p?.height||0}));
};
const wait=async(fn,label)=>{const end=Date.now()+(phase==="chat-approval"||phase==="manual-reveal"?32000:12000);while(Date.now()<end){const value=fn();if(value)return value;await new Promise(r=>setTimeout(r,100));}const alerts=[...document.querySelectorAll("[role=alert],.composer__prompt,.banner--error")].map(e=>e.innerText).join(" | ");throw new Error("timeout: "+label+"; alerts="+alerts+"; failures="+failures.join(" | "));};
const visibleClick=async(btn)=>{
 if(!btn)throw new Error("missing button: "+phase);
 btn.scrollIntoView({block:"nearest",inline:"nearest",behavior:"instant"});
 await new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(r)));
 const r=btn.getBoundingClientRect();
 if(btn.disabled||!btn.contains(document.elementFromPoint(r.left+r.width/2,r.top+r.height/2)))throw new Error("inaccessible button: "+phase);
 btn.click();
};
try{
 phase="locate-onboarding-skip";const onboarding=await wait(()=>document.querySelector(".onboarding [role=dialog][aria-modal=true]"),"first-run onboarding dialog");const skip=onboarding.querySelector("button.onboarding__skip");if(!skip)throw new Error("onboarding Skip button not found");const skipLabel=skip.textContent.trim();if(!/^(暂不配置，进入应用|Skip setup and open the app)$/.test(skipLabel))throw new Error("unexpected onboarding Skip label: "+skipLabel);if(skip.disabled)throw new Error("onboarding Skip button is disabled");skip.scrollIntoView({block:"center"});await new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(r)));const sr=skip.getBoundingClientRect(),hit=document.elementFromPoint(sr.left+sr.width/2,sr.top+sr.height/2);if(sr.width<1||sr.height<1||sr.left<0||sr.top<0||sr.right>innerWidth||sr.bottom>innerHeight||!(hit===skip||skip.contains(hit)))throw new Error("onboarding Skip is not an unobstructed visible hit target");onboardingSkipLabel=skipLabel;phase="verify-onboarding-visible";await report("onboarding-visible");
 phase="click-real-onboarding-skip";skip.click();await wait(()=>!document.querySelector(".onboarding [role=dialog][aria-modal=true]"),"onboarding overlay dismissal after Skip action");phase="verify-onboarding-dismissed";await report("onboarding-dismissed");
 phase="click-globe";const globe=await wait(()=>document.querySelector(".app-chrome__browser-toggle,.modern-chrome__workspace-actions button:has(svg.lucide-globe)"),"Globe button");const gr=globe.getBoundingClientRect(),ghit=document.elementFromPoint(gr.left+gr.width/2,gr.top+gr.height/2);if(gr.width<1||gr.height<1||gr.left<0||gr.top<0||gr.right>innerWidth||gr.bottom>innerHeight||!(ghit===globe||globe.contains(ghit)))throw new Error("Globe is not an unobstructed visible hit target after onboarding dismissal");globe.click();
 phase="first-browser-page";
 const tabs=()=>[...document.querySelectorAll(".dock-tab [role=tab]:has(svg.lucide-globe)")];
 await wait(()=>tabs().length===1&&document.querySelector('.browser-panel[data-native-visible=true]'),"one visible browser page");
 phase="open-dock-start";await wait(()=>document.querySelector(".workbench-dock:not([hidden])"),"visible workspace dock");if(!document.querySelector(".dock-start")){const add=await wait(()=>document.querySelector(".dock-add"),"dock new tab control");add.click();}await wait(()=>document.querySelector(".dock-start"),"new workspace page");
 phase="click-new-browser-page";const add=await wait(()=>document.querySelector(".dock-start__choices button:has(svg.lucide-globe)"),"new browser page choice");add.click();
 phase="wait-browser-panel";await wait(()=>document.querySelector(".browser-panel__address input"),"real BrowserPanel toolbar");
 phase="wait-selected-tab";await wait(()=>tabs().length===2&&tabs()[1].ariaSelected==="true","second page selected");
 phase="submit-local-address";const input=document.querySelector(".browser-panel__address input"),setter=Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,"value").set;setter.call(input,target);input.dispatchEvent(new InputEvent("input",{bubbles:true,inputType:"insertText",data:target}));input.closest("form").dispatchEvent(new SubmitEvent("submit",{bubbles:true,cancelable:true,submitter:input.closest("form").querySelector("button[type=submit]")}));
 phase="wait-local-navigation";await wait(()=>{const tab=[...document.querySelectorAll(".dock-tab [role=tab][aria-selected=true]")].find(x=>x.querySelector("svg.lucide-globe"));return input.value===target&&tab&&tab.textContent.includes("ORCA Browser UI fixture")?tab:null;},"httptest page title and toolbar address");
 phase="open-work-monitor";
 const monitor=await wait(()=>document.querySelector("button.sidebar__navitem:has(svg.lucide-activity)"),"work monitor toggle");
 monitor.click();
 await wait(()=>document.querySelector(".sidebar--monitor-open"),"docked work monitor");
 phase="switch-page";
 tabs()[0].click();
 await wait(()=>tabs()[0].ariaSelected==="true"&&input.value==="about:blank","first page restored");
 tabs()[1].click();
 await wait(()=>tabs()[1].ariaSelected==="true"&&input.value===target,"fixture page restored");
 phase="test-toolbar";
 const more=document.querySelector(".browser-panel__more");
 more.click();
 await wait(()=>document.querySelector(".browser-panel__tools")&&document.querySelector('.browser-panel[data-native-visible=true]'),"tools without hiding page");
 const zoom=document.querySelector(".browser-panel__zoom");
 zoom.nextElementSibling.click();
 await wait(()=>parseInt(zoom.textContent)>100,"page zoom applied");
 zoom.click();
 await wait(()=>zoom.textContent==="100%","page zoom reset");
 more.click();
 phase="collapse-reopen";
 document.querySelector(".dock-header > .dock-icon:last-child").click();
 const reopen=await wait(()=>document.querySelector("button[data-browser-state=background]"),"background globe");
 reopen.click();
 await wait(()=>document.querySelector('.browser-panel[data-native-visible=true]')&&input.value===target,"visible after reopening");
 phase="maximize-restore";
 const resizeDock=()=>document.querySelector(".dock-header > button:nth-last-child(2)");
 resizeDock().click();
 await wait(()=>document.querySelector('.layout--workspace-maximized .browser-panel[data-native-visible=true]'),"maximized page");
 const menu=document.querySelector(".modern-chrome__menu-row").getBoundingClientRect();
 if(Math.abs(menu.bottom-document.querySelector(".dock-header").getBoundingClientRect().top)>1)throw new Error("redundant header in maximized workspace");
 resizeDock().click();
 await wait(()=>document.querySelector('.layout--workspace-open .browser-panel[data-native-visible=true]')&&tabs()[1]?.ariaSelected==="true"&&input.value===target,"same page after restoring split view");
 await new Promise(r=>setTimeout(r,350));
 const title=document.querySelector(".modern-chrome__workspace-row").getBoundingClientRect();
 const strip=document.querySelector(".dock-header").getBoundingClientRect();
 if(Math.abs(title.top-strip.top)>1||Math.abs(title.bottom-strip.bottom)>1||title.right>strip.left+1)throw new Error("dock must share the conversation title row");
 const list=document.querySelector(".dock-tabs").getBoundingClientRect();
 if(list.width>=212&&tabs().some(tab=>{const r=tab.parentElement.getBoundingClientRect();return r.left<list.left-1||r.right>list.right+1}))throw new Error("clipped tab in two-page switcher");
 if(document.querySelector(".browser-panel__toolbar").getBoundingClientRect().height>46)throw new Error("wrapped toolbar");
 phase="verify-viewport-dom";await wait(()=>{const r=document.querySelector(".browser-panel__viewport").getBoundingClientRect();return r.width>200&&r.height>100?r:null;},"nonzero native viewport geometry");await report("navigated");
 phase="expired-observation";
 await wait(()=>document.querySelector(".browser-panel__notice")&&document.querySelector(".browser-panel[data-native-visible=true]"),"page retained after task expiry");
 await new Promise(r=>setTimeout(r,350));
 await report("expired");
 const consent=setInterval(()=>{
   const prompt=document.querySelector(".browser-panel__approval");
   if (prompt && [target,destination].some(url=>prompt.innerText.includes(url))) prompt.querySelector("button:has(svg.lucide-check)")?.click();
 },100);
 phase="wait-native-capture";await window.go.main.BrowserWailsUIFixture.WaitForBrowserUICapture();
 clearInterval(consent);
 phase="new-independent-chat";
 const originalOwner=(await window.go.main.App.ListTabs()).find(t=>t.active)?.id;
 if(!originalOwner)throw new Error("missing active conversation");
 const savedAddress=document.querySelector(".browser-panel__address input").value;
 await visibleClick(await wait(()=>document.querySelector("button.sidebar__new"),"new conversation"));
 await visibleClick(await wait(()=>document.querySelector(".new-session__primary"),"independent workspace"));
 await wait(()=>!document.querySelector(".new-session-backdrop,.browser-panel[data-native-visible=true]") &&
   ![...document.querySelectorAll(".workbench-dock--browser, .browser-panel")].some(el=>el.getClientRects().length && el.getBoundingClientRect().width>0),"new conversation without a browser");
 await new Promise(r=>setTimeout(r,350));
 await report("fresh");await window.go.main.BrowserWailsUIFixture.WaitForConversationCheck();
 __BROWSER_CHAT__
 phase="restore-first-conversation";
 await visibleClick(await wait(()=>[...document.querySelectorAll(".project-tree__topic-main")].find(el=>el.textContent.includes("Browser UI acceptance")),"first conversation"));
 await wait(()=>document.querySelector(".browser-panel[data-native-visible=true]")&&document.querySelector(".browser-panel__address input")?.value===savedAddress,"restored browser");
 if(!(await window.go.main.App.ListTabs()).some(t=>t.active&&t.id===originalOwner))throw new Error("restored wrong conversation");
 await new Promise(r=>setTimeout(r,350));
 await report("restored");await window.go.main.BrowserWailsUIFixture.WaitForConversationCheck();
 phase="manual-browse";
 document.querySelector(".browser-panel__more").click();
 (await wait(()=>document.querySelector(".browser-panel__tools button:has(svg.lucide-mouse-pointer-click):not([disabled])"),"manual browsing action")).click();
 const manual=await wait(()=>document.querySelector("#browser-address-confirm"),"handoff confirmation");
 if(!manual.textContent.includes(savedAddress))throw new Error("handoff address differs from the visible page");
 manual.closest("[role=alertdialog]").querySelector("button").click();
 await wait(()=>tabs().length===3&&tabs()[2].ariaSelected==="true"&&document.querySelector(".browser-panel[data-native-visible=true]")&&document.querySelector(".browser-panel__address input").value===savedAddress&&tabs()[2].innerText===tabs()[1].innerText,"manual tab");
 await new Promise(r=>setTimeout(r,300));
 await report("manual");await window.go.main.BrowserWailsUIFixture.WaitForConversationCheck();
 phase="close-manual-tab";
 tabs()[2].closest(".dock-tab").querySelector("button.dock-icon").click();
 await wait(()=>tabs().length===2&&tabs()[1].ariaSelected==="true"&&document.querySelector(".browser-panel[data-native-visible=true]"),"return to original tab");
 await new Promise(r=>setTimeout(r,300));
 await report("returned");await window.go.main.BrowserWailsUIFixture.WaitForConversationCheck();
 phase="open-settings-overlay";const settings=await wait(()=>document.querySelector("button.sidebar__navitem svg.lucide-settings"),"Settings navigation button");settings.closest("button").click();await wait(()=>document.querySelector("[role=dialog][aria-modal=true]"),"Settings overlay");await new Promise(r=>setTimeout(r,500));await report("overlay");
}catch(e){try{await report("error",String(e&&e.stack||e));}catch(_){}}
})();`
	chat := ""
	if os.Getenv("ORCA_BROWSER_POINTER_TEST") == "1" {
		chat = strings.Replace(browserChatUIFlow, "__LIVE_COMPOSER__", strconv.FormatBool(liveComposerEnabled()), 1)
	}
	script = strings.Replace(script, "__BROWSER_CHAT__", chat, 1)
	return strings.Replace(script, "__TARGET__", string(encoded), 1)
}

func TestBrowserWailsUIFlowUsesUnifiedDockOffline(t *testing.T) {
	script := browserWailsUIFlow("http://127.0.0.1:12345/synthetic/", "http://127.0.0.1:23456/")
	for _, old := range []string{"workbench-dock__tab", "browser-panel__tab"} {
		if strings.Contains(script, old) {
			t.Fatal("obsolete tab selector")
		}
	}
	for _, selector := range []string{".dock-start", ".dock-tab [role=tab]", ".browser-panel__address input", ".browser-panel__viewport"} {
		if !strings.Contains(script, selector) {
			t.Fatal("missing current UI selector", selector)
		}
	}
}
