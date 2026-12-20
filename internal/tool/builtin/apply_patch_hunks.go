package builtin

import (
	"fmt"
	"strings"
)

// Match on LF-delimited whole lines, but copy context from the original so
// even mixed line endings outside the replacement are left byte-for-byte intact.
func applyPatchHunks(original string, hunks []patchHunk) (string, error) {
	if len(hunks) == 0 {
		return original, nil
	}
	sep := "\n"
	if i := strings.IndexByte(original, '\n'); i > 0 && original[i-1] == '\r' {
		sep = "\r\n"
	}
	lines := strings.SplitAfter(original, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	text := "\n" + strings.ReplaceAll(original, "\r\n", "\n")
	noFinalEOL := !strings.HasSuffix(text, "\n")
	if noFinalEOL {
		text += "\n"
		lines[len(lines)-1] += sep
	}
	var out strings.Builder
	pos := 0
	// text begins with a sentinel LF, shared by adjacent matches. Advance
	// the raw-line index and the normalized search window together.
	advance := func(n int) {
		pos += strings.Count(text[:n], "\n")
		text = text[n:]
	}
	for index, h := range hunks {
		from := pos
		if h.anchor != "" {
			anchor := "\n" + h.anchor + "\n"
			i, err := patchMatch(text, anchor, false)
			if err != nil {
				return "", fmt.Errorf("hunk %d anchor: %w", index+1, err)
			}
			advance(i + len(anchor) - 1)
		}
		var old strings.Builder
		old.WriteByte('\n')
		for _, line := range h.lines {
			if line[0] != '+' {
				old.WriteString(line[1:])
				old.WriteByte('\n')
			}
		}
		if old.Len() > 1 {
			i, err := patchMatch(text, old.String(), h.eof)
			if err != nil {
				return "", fmt.Errorf("hunk %d: %w", index+1, err)
			}
			advance(i)
		} else if h.anchor == "" {
			advance(len(text) - 1)
		} else if h.eof && len(text) != 1 {
			return "", fmt.Errorf("hunk %d anchor is not at end of file", index+1)
		}
		for _, line := range lines[from:pos] {
			out.WriteString(line)
		}
		lineNum := pos
		for _, line := range h.lines {
			switch line[0] {
			case '+':
				out.WriteString(line[1:])
				out.WriteString(sep)
			case ' ':
				out.WriteString(lines[lineNum])
				lineNum++
			case '-':
				lineNum++
			}
		}
		advance(old.Len() - 1)
	}
	for _, line := range lines[pos:] {
		out.WriteString(line)
	}
	result := out.String()
	if noFinalEOL {
		result = strings.TrimSuffix(strings.TrimSuffix(result, "\n"), "\r")
	}
	return result, nil
}

func patchMatch(text, pattern string, eof bool) (int, error) {
	if eof {
		if strings.HasSuffix(text, pattern) {
			return len(text) - len(pattern), nil
		}
	} else if i := strings.Index(text, pattern); i >= 0 {
		if strings.Contains(text[i+1:], pattern) {
			return 0, fmt.Errorf("ambiguous context; include more surrounding lines")
		}
		return i, nil
	}
	return 0, fmt.Errorf("context not found; read the file again")
}
