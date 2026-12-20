package builtin

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/fileutil/encoding"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

func TestApplyPatchInvalid(t *testing.T) {
	for _, body := range []string{
		"", "*** End Patch", "*** Add File: ", "*** Delete File:  ",
		"*** Add File: bogus\nmissing plus", "*** Delete File: b\n-extra",
		"*** Update File: f", "*** Update File: f\n@@", "*** Update File: f\n@@\n context",
		"*** Update File: f\n@@\n-old\n+new\n*** End of File\n@@\n-x",
		"*** Update File: f\n@@\n-old\n+new\n*** Move to: h",
		"*** Update File: f\n*** Move to: ", "*** Move to: g",
		"*** Add File: a\n+content\n*** Delete File: ./a",
		"*** Update File: a\n*** Move to: b\n*** Add File: b",
		"*** Update File: a\n*** Move to: a",
		"*** Delete File: ../escape", "*** Add File: sub/../other",
		"*** Add File: a:stream", "*** Delete File: //remote/dir/name",
		"*** Add File: folder/", "*** Add File: f\n+bad\x00char",
		"*** Add File: f\n+bad\rchar", "*** Add File: f\n+good\n*** Unknown File: z",
	} {
		if paths, err := PatchPaths(patchArgs(body)); err == nil || paths != nil {
			t.Errorf("accepted partial or invalid patch %q: %v, %v", body, paths, err)
		}
	}
	valid := `"*** Begin Patch\n*** Add File: a\n+x\n*** End Patch"`
	for _, args := range []string{
		"", "null", "{}", "[]", valid,
		`{"patch":null}`, `{"patch":"*** Begin Patch\n*** Delete File: f"}`,
		`{"patch":` + valid + `,"patch":` + valid + "}",
		`{"patch":` + valid + `,"input":` + valid + "}",
		`{"patch":` + valid + `,"path":"unrelated"}`,
		`{"patch":` + valid + "} {}",
	} {
		if _, err := PatchPaths(json.RawMessage(args)); err == nil {
			t.Errorf("accepted invalid JSON args: %s", args)
		}
	}
	if runtime.GOOS == "windows" {
		for _, name := range []string{`C:dir\a`, `\\?\C:\a`, `\dir\a`, `\/host\a`, `/\host/a`, "CON.txt", "NUL", "a./file", "a."} {
			if _, err := PatchPaths(patchArgs("*** Add File: " + name)); err == nil {
				t.Errorf("accepted unsafe Windows path %q", name)
			}
		}
	}
}

func TestApplyPatchHunks(t *testing.T) {
	for _, tc := range []struct{ title, input, hunk, want string }{
		{"first header optional", "a\nb\n", "-a\n+c\n b", "c\nb\n"},
		{"mixed", "a\r\nb\nc\r\nd", "@@\n a\n b\n-c\n+C\n+D\n d", "a\r\nb\nC\r\nD\r\nd"},
		{"eof", "a\na\n", "@@\n-a\n+b\n*** End of File", "a\nb\n"},
		{"anchor", "repeat\nfunc x\nrepeat", "@@ func x\n-repeat\n+done", "repeat\nfunc x\ndone"},
		{"anchor insert", "a\nb", "@@ a\n+new", "a\nnew\nb"},
		{"append no EOL", "a", "@@\n+b", "a\nb"},
		{"empty", "", "@@\n+line", "line\n"},
		{"delete all", "remove\n", "@@\n-remove", ""},
		{"whitespace", "  a \n\tb\n", "@@\n   a \n-\tb\n+  x ", "  a \n  x \n"},
		{"blank context", "a\n\nb", "@@\n a\n \n-b\n+z", "a\n\nz"},
		{"adjacent", "a\nb\n", "@@\n-a\n+X\n@@\n-b\n+Y", "X\nY\n"},
	} {
		t.Run(tc.title, func(t *testing.T) {
			files, err := parsePatch(patchArgs("*** Update File: f\n" + tc.hunk))
			if err != nil {
				t.Fatal(err)
			}
			if got, err := applyPatchHunks(tc.input, files[0].hunks); err != nil || got != tc.want {
				t.Errorf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestApplyPatchEncoding(t *testing.T) {
	const old = "alpha\r\n\u4e2d\u6587\r\nomega"
	const newText = "alpha\r\n\u53d8\u66f4\r\nnext\r\nomega"
	body := "*** Begin Patch\n*** Update File: f\n@@\n-\u4e2d\u6587\n+\u53d8\u66f4\n+next\n*** End Patch\n"
	args, _ := json.Marshal(map[string]string{"input": strings.ReplaceAll(body, "\n", "\r\n")})
	for _, enc := range []encoding.Kind{encoding.UTF8, encoding.UTF8BOM, encoding.UTF16LE,
		encoding.UTF16BE, encoding.UTF16LENoBOM, encoding.UTF16BENoBOM, encoding.GB18030} {
		t.Run(fmt.Sprint(enc), func(t *testing.T) {
			dir := t.TempDir()
			path := patchSeed(t, dir, "f", string(encoding.Encode(old, enc)))
			writer := NewApplyPatch(dir, nil)
			if ch, ok := tool.PreviewChange(writer, args); !ok || ch.NewText != newText || ch.OldText != old {
				t.Fatalf("single-file preview mismatch: %+v", ch)
			}
			if _, err := writer.Execute(t.Context(), args); err != nil {
				t.Fatal(err)
			}
			patchAssert(t, path, string(encoding.Encode(newText, enc)))
		})
	}
}
