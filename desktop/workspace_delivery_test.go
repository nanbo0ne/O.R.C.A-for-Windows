package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func deliveryFixture(t *testing.T) (*App, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tab := &WorkspaceTab{ID: "synthetic", TopicID: "one", WorkspaceRoot: root}
	return &App{activeTabID: tab.ID, tabs: map[string]*WorkspaceTab{tab.ID: tab}}, root
}

func deliveryFixtureFile(t *testing.T, root, name, content string) string {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Both actions are simulated. Even an accidental allow must never open a
// native application or the system file manager from these tests.
func checkDeliveryAction(t *testing.T, current func() deliveryOwner, name, path string, revealOnly bool, want string) {
	t.Helper()
	var calls []string
	record := func(action string) func(string) error {
		return func(got string) error {
			calls = append(calls, action)
			if got != path {
				t.Errorf("%s received %q, want %q", action, got, path)
			}
			return nil
		}
	}
	open := record("open")
	if revealOnly {
		open = nil
	}
	err := dispatchWorkspaceDelivery(name, current, open, record("reveal"))
	if want == "" {
		if err == nil || len(calls) != 0 {
			t.Fatalf("accepted %q: actions=%v err=%v", name, calls, err)
		}
	} else if err != nil || len(calls) != 1 || calls[0] != want {
		t.Fatalf("dispatch %q: actions=%v err=%v, want %s", name, calls, err, want)
	}
}

func TestWorkspaceDeliveryDocumentActions(t *testing.T) {
	a, root := deliveryFixture(t)
	for name, content := range map[string]string{
		"docs/\u4e2d\u6587 (1) #50%.md": "# Synthetic report",
		"note %20 & more.txt":           "plain text",
		"data.csv":                      "a,b\n1,2",
		"draft.PDF":                     "%PDF-1.7\nfixture",
		"draft.docx":                    "PK\x03\x04fixture",
		"sheet.xlsx":                    "PK\x03\x04fixture",
		"slides.pptx":                   "PK\x03\x04fixture",
		"preview.png":                   "\x89PNG\r\n\x1a\nfixture",
	} {
		path := deliveryFixtureFile(t, root, name, content)
		checkDeliveryAction(t, a.workspaceDeliveryOwner, name, path, false, "open")
		checkDeliveryAction(t, a.workspaceDeliveryOwner, name, path, true, "reveal")
	}
	checkDeliveryAction(t, a.workspaceDeliveryOwner, "docs", filepath.Join(root, "docs"), false, "reveal")
	checkDeliveryAction(t, a.workspaceDeliveryOwner, "docs", filepath.Join(root, "docs"), true, "reveal")
	checkDeliveryAction(t, a.workspaceDeliveryOwner, "missing.txt", "", false, "")
}

func TestWorkspaceDeliveryNeverLaunchesActiveContent(t *testing.T) {
	a, root := deliveryFixture(t)
	for _, ext := range []string{
		".exe", ".com", ".scr", ".msi", ".dll", ".bat", ".cmd", ".ps1", ".psm1", ".vbs",
		".wsf", ".sh", ".js", ".py", ".hta", ".reg", ".application", ".command", ".jar",
		".html", ".xhtml", ".svg", ".docm", ".xlsm", ".chm", ".iso", ".unknown", "",
	} {
		if workspaceDocument(ext, []byte("synthetic")) {
			t.Errorf("default-app routing allowed %q", ext)
		}
	}
	for name, content := range map[string]string{
		"invoice.pdf.ExE": "inert fixture",
		"script.PS1":      "inert fixture",
		"shell.cmd":       "inert fixture",
		"site.html":       "inert fixture",
		"renamed.txt":     "MZsynthetic",
		"unix.txt":        "\x7fELFsynthetic",
		"renamed.md":      "\xef\xbb\xbf  #!synthetic",
		"renamed.csv":     "[InternetShortcut]",
		"bad.pdf":         "MZsynthetic",
		"bad.docx":        "\x7fELF\x00",
		"bad.jpg":         "not a jpeg",
		"disguised.log":   "L\x00\x00\x00\x01\x14\x02\x00",
	} {
		path := deliveryFixtureFile(t, root, name, content)
		checkDeliveryAction(t, a.workspaceDeliveryOwner, name, path, false, "reveal")
		checkDeliveryAction(t, a.workspaceDeliveryOwner, name, path, true, "reveal")
	}
	if runtime.GOOS != "windows" {
		path := deliveryFixtureFile(t, root, "executable.txt", "inert fixture")
		if err := os.Chmod(path, 0o700); err != nil {
			t.Fatal(err)
		}
		checkDeliveryAction(t, a.workspaceDeliveryOwner, "executable.txt", path, false, "reveal")
	}
}

func TestWorkspaceDeliveryRejectsForgedPathsBeforeIO(t *testing.T) {
	_, root := deliveryFixture(t)
	for _, name := range []string{
		"", ".", "..", "../outside.txt", "dir/../file.txt", "dir/./file.txt", "dir//file.txt",
		".git/config", ".orca/secret", "dir/.env", "trailing. /report.txt", "report.pdf.", "report.txt ",
		"/rooted.txt", filepath.Join(root, "absolute.txt"), "C:relative", "C:/outside.txt",
		`\\host.invalid\share\report.txt`, "//host.invalid/share/other", `\\?\C:\path\report.txt`,
		`\\.\pipe\test`, `\rooted.txt`, `..\outside.txt`, "file:///outside.txt", "shell:appsFolder",
		"name.txt:stream", "doc\x00.pdf", "bad\nname", "spoof\u202e.exe.txt", "ctrl\u200b.md",
		"doc.lNk", "site.URL", "other.webLoc", "run.desktop", "browse.SCF", "item.PIF",
		"item.library-ms", "item.search-ms", "item.searchConnector-ms", "a.appref-ms", "a.settingcontent-ms",
		"desktop.ini", "autorun.inf", "namespace.{synthetic}/report.md", "redirect.LNK/child.pdf",
		strings.Repeat("x", 1025),
	} {
		if path, err := workspaceDeliveryPath(root, name); err == nil || path != "" {
			t.Errorf("accepted %q as %q", name, path)
		}
	}
	for _, base := range []string{"", ".", "relative", "//host.invalid/share", `\\host.invalid\share`, `\\?\C:\dir`, root + "/child/.."} {
		if _, err := workspaceDeliveryPath(base, "normal.txt"); err == nil {
			t.Errorf("accepted ambiguous workspace root %q", base)
		}
	}
}

func TestWorkspaceDeliveryBindsOriginatingTab(t *testing.T) {
	a, root := deliveryFixture(t)
	path := deliveryFixtureFile(t, root, "sample.txt", "fixture")
	checkDeliveryAction(t, a.deliveryForTab("synthetic"), "sample.txt", path, false, "open")
	for _, id := range []string{"", "previous"} {
		checkDeliveryAction(t, a.deliveryForTab(id), "sample.txt", "", false, "")
		checkDeliveryAction(t, a.deliveryForTab(id), "sample.txt", "", true, "")
	}
}

func TestWorkspaceDeliveryRejectsStaleOwner(t *testing.T) {
	for _, change := range []string{"switch", "replace", "close", "root", "topic", "generation"} {
		t.Run(change, func(t *testing.T) {
			a, root := deliveryFixture(t)
			deliveryFixtureFile(t, root, "result.md", "synthetic")
			other := t.TempDir()
			calls := 0
			current := func() deliveryOwner {
				calls++
				if calls == 2 {
					a.mu.Lock()
					tab := a.activeTabLocked()
					switch change {
					case "switch":
						a.activeTabID = "other"
						a.tabs["other"] = &WorkspaceTab{ID: "other", WorkspaceRoot: root}
					case "replace":
						a.tabs[tab.ID] = &WorkspaceTab{ID: tab.ID, TopicID: tab.TopicID, WorkspaceRoot: root}
					case "close":
						tab.closing = true
					case "root":
						tab.WorkspaceRoot = other
					case "topic":
						tab.TopicID = "other"
					case "generation":
						tab.runtimeGeneration++
					}
					a.mu.Unlock()
				}
				return a.workspaceDeliveryOwner()
			}
			checkDeliveryAction(t, current, "result.md", "", false, "")
			if calls != 2 {
				t.Fatal("did not revalidate the active workspace")
			}
		})
	}
	a := &App{}
	checkDeliveryAction(t, a.workspaceDeliveryOwner, "file.md", "", false, "")
}

func TestWorkspaceDeliveryReleasesPinsOnError(t *testing.T) {
	a, root := deliveryFixture(t)
	path := deliveryFixtureFile(t, root, "sample.txt", "synthetic")
	want := errors.New("simulated failure")
	fail := func(string) error { return want }
	if err := dispatchWorkspaceDelivery("sample.txt", a.workspaceDeliveryOwner, fail, fail); !errors.Is(err, want) {
		t.Fatalf("lost handler error: %v", err)
	}
	if err := os.Rename(path, filepath.Join(root, "moved.txt")); err != nil {
		t.Fatalf("pin leaked after failed dispatch: %v", err)
	}
}

func TestWorkspaceDeliveryRejectsLinkedFiles(t *testing.T) {
	a, root := deliveryFixture(t)
	outside := deliveryFixtureFile(t, t.TempDir(), "outside.txt", "synthetic")
	if err := os.Link(outside, filepath.Join(root, "alias.txt")); err != nil {
		t.Fatalf("create temporary hard link: %v", err)
	}
	for _, reveal := range []bool{false, true} {
		checkDeliveryAction(t, a.workspaceDeliveryOwner, "alias.txt", "", reveal, "")
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(outside, filepath.Join(root, "file.txt")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Dir(outside), filepath.Join(root, "subdir")); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"file.txt", "subdir/outside.txt"} {
			checkDeliveryAction(t, a.workspaceDeliveryOwner, name, "", false, "")
			checkDeliveryAction(t, a.workspaceDeliveryOwner, name, "", true, "")
		}
	}
}
