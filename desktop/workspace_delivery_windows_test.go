package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWorkspaceDeliveryWindowsAliases(t *testing.T) {
	const base = `C:\synthetic`
	for _, name := range []string{
		"CON", "NUL.txt", "LPT1.pdf", "COM1.md", "PRN", "aux.docx", "dir/CONOUT$",
		"sub/NUL .txt", "PRN.txt/fake.md", "CONIN$.md", "COM\u00b9.txt", "LPT\u00b2.md", "clock$.txt",
		"sub/SHORT~1.txt", `..\outside.md`, `docs\..\note.txt`, `docs\file.txt:stream`,
		`\\?\UNC\host.invalid\share\file.txt`, `\\.\C:\synthetic\file.txt`,
	} {
		if path, err := workspaceDeliveryPath(base, name); err == nil || path != "" {
			t.Errorf("accepted alias %q as %q", name, path)
		}
	}
	if path, err := workspaceDeliveryPath(base, `docs\report.md`); err != nil || path != `C:\synthetic\docs\report.md` {
		t.Fatalf("ordinary native relative path: %q, %v", path, err)
	}
}

func TestWorkspaceDeliveryWindowsAttributes(t *testing.T) {
	for _, tc := range []struct {
		attrs uint32
		links uint32
		leaf  bool
		want  bool
	}{
		{windows.FILE_ATTRIBUTE_NORMAL, 1, true, true},
		{windows.FILE_ATTRIBUTE_DIRECTORY, 1, false, true},
		{windows.FILE_ATTRIBUTE_NORMAL, 1, false, false},
		{windows.FILE_ATTRIBUTE_NORMAL, 2, true, false},
		{windows.FILE_ATTRIBUTE_REPARSE_POINT, 1, true, false},
		{windows.FILE_ATTRIBUTE_DIRECTORY | windows.FILE_ATTRIBUTE_REPARSE_POINT, 1, false, false},
		{windows.FILE_ATTRIBUTE_DIRECTORY | windows.FILE_ATTRIBUTE_REPARSE_POINT, 1, true, false},
		{windows.FILE_ATTRIBUTE_OFFLINE, 1, true, false},
	} {
		info := windows.ByHandleFileInformation{FileAttributes: tc.attrs, NumberOfLinks: tc.links}
		if got := deliveryAttributesAllowed(info, tc.leaf); got != tc.want {
			t.Errorf("unexpected result %t for %+v", got, tc)
		}
	}
}

func TestWorkspaceDeliveryWindowsPinsThroughDispatch(t *testing.T) {
	a, root := deliveryFixture(t)
	const name = "docs/demo.md"
	path := deliveryFixtureFile(t, root, name, "synthetic")
	called := false
	inspect := func(got string) error {
		called = true
		if got != path {
			t.Fatalf("unexpected path %q", got)
		}
		for _, p := range []string{path, filepath.Dir(path)} {
			if err := os.Rename(p, p+"-swapped"); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
				t.Fatalf("expected replacement to be blocked: %v", err)
			}
		}
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err == nil {
			f.Close()
			t.Fatal("inspected document was writable during dispatch")
		}
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			t.Fatalf("unexpected write denial: %v", err)
		}
		return nil
	}
	if err := dispatchWorkspaceDelivery(name, a.workspaceDeliveryOwner, inspect, func(string) error {
		return errors.New("unexpected reveal")
	}); err != nil || !called {
		t.Fatalf("simulated dispatch: called=%t err=%v", called, err)
	}
	if err := os.Rename(filepath.Dir(path), filepath.Join(root, "released")); err != nil {
		t.Fatalf("parent pin leaked after dispatch: %v", err)
	}
}
