package main

import (
	"io/fs"
	"path"
	"strings"
)

// Finder and desktop launchers often omit developer tools. Only append fixed
// Unix locations; keep the inherited PATH (including its order) byte-for-byte.
func desktopToolPath(goos, current, home string, uid uint32, lstat func(string) (fs.FileMode, uint32)) string {
	var dirs []string
	switch goos {
	case "darwin":
		dirs = []string{"/usr/bin", "/bin", "/opt/homebrew/bin", "/usr/local/bin"}
	case "linux":
		dirs = []string{"/usr/bin", "/bin", "/usr/local/bin", "/home/linuxbrew/.linuxbrew/bin"}
	default:
		return current
	}
	if path.IsAbs(home) && home != "/" && path.Clean(home) == home && !strings.ContainsAny(home, ":\x00\r\n") {
		for _, sub := range []string{".local/bin", "bin", ".cargo/bin", "go/bin", ".volta/bin", ".npm-global/bin", ".bun/bin"} {
			dirs = append(dirs, path.Join(home, sub))
		}
	}

	seen := make(map[string]bool)
	for entry := range strings.SplitSeq(current, ":") {
		seen[path.Clean(entry)] = true
	}
	for _, dir := range dirs {
		if seen[dir] || !trustedLauncherDir(dir, uid, lstat) {
			continue
		}
		seen[dir] = true
		if current != "" {
			current += ":"
		}
		current += dir
	}
	return current
}

// Inspect from the root down: even a private bin is replaceable if an
// ancestor is a link, writable by others, or controlled by another account.
func trustedLauncherDir(dir string, uid uint32, lstat func(string) (fs.FileMode, uint32)) bool {
	if parent := path.Dir(dir); parent != dir && !trustedLauncherDir(parent, uid, lstat) {
		return false
	}
	mode, owner := lstat(dir)
	return mode.IsDir() && mode.Perm()&0o022 == 0 && mode.Perm()&0o111 != 0 && (owner == 0 || owner == uid)
}
