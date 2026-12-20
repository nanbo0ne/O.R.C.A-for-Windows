package builtin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/diff"
)

type patchFile struct {
	kind       diff.Kind
	path, move string
	add        string
	hunks      []patchHunk
}

type patchHunk struct {
	anchor string
	lines  []string
	eof    bool
}

// PatchPaths returns every affected path in patch order, including both ends
// of a move. Paths are relative to the tool's workDir unless already absolute.
// It parses the entire patch without reading the filesystem. Authorization
// must cover ALL returned paths; a parse error must not grant a partial edit.
func PatchPaths(args json.RawMessage) ([]string, error) {
	files, err := parsePatch(args)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, f := range files {
		paths = append(paths, f.path)
		if f.move != "" {
			paths = append(paths, f.move)
		}
	}
	return paths, nil
}

func parsePatch(args json.RawMessage) ([]patchFile, error) {
	// Reject duplicate fields as well as trailing JSON: approval and execution
	// must never disagree about which of two patches the caller meant.
	if len(args) > 8<<20 || !utf8.Valid(args) || !json.Valid(args) {
		return nil, fmt.Errorf("invalid or oversized apply_patch arguments")
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	start, _ := dec.Token()
	key, _ := dec.Token()
	var body string
	if start != json.Delim('{') || (key != "patch" && key != "input") || dec.Decode(&body) != nil || dec.More() {
		return nil, fmt.Errorf("expected one patch string")
	}
	body = strings.ReplaceAll(body, "\r\n", "\n")
	if strings.ContainsAny(body, "\r\x00") || strings.Count(body, "\n") > 100000 {
		return nil, fmt.Errorf("invalid characters or too many lines in patch")
	}
	lines := strings.Split(strings.Trim(body, "\n"), "\n")
	if len(lines) < 3 || lines[0] != "*** Begin Patch" || lines[len(lines)-1] != "*** End Patch" {
		return nil, fmt.Errorf("expected *** Begin Patch, file operations and *** End Patch")
	}
	lines = lines[:len(lines)-1]
	var files []patchFile
	seen := map[string]bool{}
	for i := 1; i < len(lines); {
		f := patchFile{}
		switch {
		case strings.HasPrefix(lines[i], "*** Add File: "):
			f.kind, f.path = diff.Create, strings.TrimPrefix(lines[i], "*** Add File: ")
		case strings.HasPrefix(lines[i], "*** Delete File: "):
			f.kind, f.path = diff.Delete, strings.TrimPrefix(lines[i], "*** Delete File: ")
		case strings.HasPrefix(lines[i], "*** Update File: "):
			f.kind, f.path = diff.Modify, strings.TrimPrefix(lines[i], "*** Update File: ")
		default:
			return nil, fmt.Errorf("expected a file operation at patch line %d", i+1)
		}
		i++
		if err := checkPatchPath(f.path, seen); err != nil {
			return nil, err
		}
		switch f.kind {
		case diff.Create:
			var b strings.Builder
			for i < len(lines) && strings.HasPrefix(lines[i], "+") {
				b.WriteString(lines[i][1:])
				b.WriteByte('\n')
				i++
			}
			f.add = b.String()
		case diff.Modify:
			if i < len(lines) && strings.HasPrefix(lines[i], "*** Move to: ") {
				f.move = strings.TrimPrefix(lines[i], "*** Move to: ")
				if err := checkPatchPath(f.move, seen); err != nil {
					return nil, err
				}
				i++
			}
			for i < len(lines) && !strings.HasPrefix(lines[i], "*** ") {
				if len(f.hunks) == 512 {
					return nil, fmt.Errorf("too many hunks in %q", f.path)
				}
				h := patchHunk{}
				if anchor, ok := strings.CutPrefix(lines[i], "@@ "); ok || lines[i] == "@@" {
					if ok {
						h.anchor = anchor
					}
					i++
				} else if len(f.hunks) != 0 {
					return nil, fmt.Errorf("expected @@ at patch line %d", i+1)
				}
				begin, changed := i, false
				for i < len(lines) && len(lines[i]) > 0 && strings.ContainsAny(lines[i][:1], " +-") {
					changed = changed || lines[i][0] != ' '
					i++
				}
				if !changed {
					return nil, fmt.Errorf("expected + or - lines in %q at patch line %d", f.path, begin+1)
				}
				h.lines = lines[begin:i]
				if i < len(lines) && lines[i] == "*** End of File" {
					h.eof = true
					i++
				}
				f.hunks = append(f.hunks, h)
				if h.eof {
					break
				}
			}
			if f.move == "" && len(f.hunks) == 0 {
				return nil, fmt.Errorf("empty update for %q", f.path)
			}
		}
		if len(seen) > 128 {
			return nil, fmt.Errorf("too many patch paths (maximum 128)")
		}
		files = append(files, f)
	}
	return files, nil
}

func checkPatchPath(path string, seen map[string]bool) error {
	if path == "" || len(path) > 32767 || strings.TrimSpace(path) != path ||
		strings.IndexFunc(path, unicode.IsControl) >= 0 || filepath.Base(path) == "." ||
		strings.HasPrefix(filepath.FromSlash(path), `\\`) || strings.HasPrefix(path, "//") ||
		os.IsPathSeparator(path[len(path)-1]) {
		return fmt.Errorf("invalid patch path %q", path)
	}
	vol := filepath.VolumeName(path)
	rest := path[len(vol):]
	if strings.Contains(rest, ":") || (vol != "" && !filepath.IsAbs(path)) ||
		(runtime.GOOS == "windows" && vol == "" && strings.HasPrefix(filepath.FromSlash(rest), `\`)) {
		return fmt.Errorf("invalid volume or stream in patch path %q", path)
	}
	parts := strings.Split(filepath.FromSlash(rest), string(filepath.Separator))
	if len(parts) > 256 {
		return fmt.Errorf("patch path has too many components")
	}
	for _, part := range parts {
		if part == ".." || (runtime.GOOS == "windows" && patchInvalidWindowsName(part)) {
			return fmt.Errorf("invalid path component in %q", path)
		}
	}
	key := filepath.Clean(path)
	if runtime.GOOS == "windows" {
		key = strings.ToUpper(key)
	}
	if key == "." || seen[key] {
		return fmt.Errorf("duplicate or invalid patch path %q", path)
	}
	seen[key] = true
	return nil
}

func patchInvalidWindowsName(part string) bool {
	if part == "" || part == "." {
		return false
	}
	// Device names with an extension are OS-version dependent. Reject the
	// bare device stem too so a patch has the same meaning across machines.
	stem, _, _ := strings.Cut(part, ".")
	stem = strings.TrimRight(stem, " ")
	return strings.TrimRight(part, " .") != part || strings.ContainsAny(part, `<>:"|?*`) ||
		(stem != "" && !filepath.IsLocal(stem))
}
