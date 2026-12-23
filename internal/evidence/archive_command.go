package evidence

import (
	"regexp"
	"sort"
	"strings"
)

// Only recognize direct literal extractions. This is a replay heuristic,
// never a shell parser, a source of actual paths, or an authorization check.
const archiveArg = `("[^"$\x60;\r\n]+"|'[^';\r\n]+'|[^\s"'$\x60;&|<>()]+)`

var (
	expandArchive = regexp.MustCompile(`(?i)^Expand-Archive\s+(?:-Force\s+)?(?:(?:-LiteralPath|-Path)\s+)?` + archiveArg +
		`(?:\s+(?:-DestinationPath\s+)?` + archiveArg + `)?(?:\s+-Force)?(?:\s+-ErrorAction\s+Stop)?$`)
	expandDestFirst = regexp.MustCompile(`(?i)^Expand-Archive\s+(?:-Force\s+)?-DestinationPath\s+` + archiveArg +
		`\s+(?:(?:-LiteralPath|-Path)\s+)?` + archiveArg + `(?:\s+-Force)?(?:\s+-ErrorAction\s+Stop)?$`)
	tarExtract   = regexp.MustCompile(`^(?:bsd)?tar(?:\.exe)?\s+-?(?:x[vzjJ]*f|[vzjJ]+xf)\s+` + archiveArg + `(?:\s+-C\s+` + archiveArg + `)?$`)
	extractOther = regexp.MustCompile(`(?i)^(?:7z(?:z|a)?|unrar|rar)(?:\.exe)?\s+[xe]\s+|^unzip(?:\.exe)?\s+(?:-(?:o|n|q|qq)\s+)*[^-\s]`)
)

// ArchiveExtractionKey preserves distinct targets while ignoring cosmetic
// changes such as an extra -Force, quotes or swapping independent invocations.
func ArchiveExtractionKey(command string) string {
	if len(command) > 32<<10 || strings.ContainsRune(command, 0) {
		return ""
	}
	var ops []string
	for _, part := range strings.FieldsFunc(command, func(r rune) bool { return r == ';' || r == '\r' || r == '\n' }) {
		line := strings.TrimSpace(part)
		if line == "" {
			continue
		}
		if len(ops) >= 64 {
			return ""
		}
		m := expandArchive.FindStringSubmatch(line)
		if m == nil {
			m = expandDestFirst.FindStringSubmatch(line)
			if m != nil {
				m[1], m[2] = m[2], m[1]
			}
		}
		if m != nil {
			src, dst := archiveLiteral(m[1]), archiveDirectory(m[2])
			if m[2] == "" || strings.EqualFold(m[2], "-Force") {
				// The default destination is the archive stem under the current directory.
				dst = ""
				srcName := src[strings.LastIndexAny(src, `/\`)+1:]
				if len(srcName) > 4 && strings.EqualFold(srcName[len(srcName)-4:], ".zip") {
					dst = srcName[:len(srcName)-4]
				}
			}
			ops = append(ops, "expand\x00"+src+"\x00"+dst)
		} else if m := tarExtract.FindStringSubmatch(line); m != nil && m[1] != "-" {
			ops = append(ops, "tar\x00"+archiveLiteral(m[1])+"\x00"+archiveDirectory(m[2]))
		} else if extractOther.MatchString(line) {
			ops = append(ops, "exact\x00"+line)
		} else {
			return ""
		}
	}
	sort.Strings(ops)
	return strings.Join(ops, "\x00\x00")
}

func archiveLiteral(s string) string {
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') {
		s = s[1 : len(s)-1]
	}
	return strings.TrimPrefix(strings.TrimPrefix(s, "./"), `.\`)
}

func archiveDirectory(arg string) string {
	dir := archiveLiteral(arg)
	if dir == "" && arg != "" {
		return "."
	}
	if len(dir) > 1 && !strings.HasSuffix(dir, `:\`) && !strings.HasSuffix(dir, ":/") {
		dir = strings.TrimRight(dir, `/\`)
	}
	return dir
}
