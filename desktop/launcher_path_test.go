package main

import (
	"io/fs"
	"os"
	"path"
	"testing"
)

// Model Unix directory metadata even when running the desktop tests on Windows.
func launcherTestTree(dirs ...string) func(string) (fs.FileMode, uint32) {
	tree := make(map[string]bool)
	for _, dir := range dirs {
		for ; !tree[dir]; dir = path.Dir(dir) {
			tree[dir] = true
		}
	}
	return func(dir string) (fs.FileMode, uint32) {
		if tree[dir] {
			return fs.ModeDir | 0o755, 0
		}
		return 0, 0
	}
}

func TestDesktopToolPath(t *testing.T) {
	const home = "/Users/Dev Account"
	stat := launcherTestTree("/usr/bin", "/bin", "/opt/homebrew/bin", "/usr/local/bin",
		"/home/linuxbrew/.linuxbrew/bin", home+"/.local/bin", home+"/bin", home+"/.volta/bin")
	for _, tt := range []struct {
		goos, current, home, want string
	}{
		{"darwin", "/app:/usr/bin:/bin", home,
			"/app:/usr/bin:/bin:/opt/homebrew/bin:/usr/local/bin:/Users/Dev Account/.local/bin:/Users/Dev Account/bin:/Users/Dev Account/.volta/bin"},
		{"darwin", "/app:/usr/local/bin/::/usr/bin:/usr/bin:/bin", "",
			"/app:/usr/local/bin/::/usr/bin:/usr/bin:/bin:/opt/homebrew/bin"},
		{"linux", "", "", "/usr/bin:/bin:/usr/local/bin:/home/linuxbrew/.linuxbrew/bin"},
		{"linux", "/app:/usr/bin:/bin:/usr/local/bin:/Users/Dev Account/bin", home,
			"/app:/usr/bin:/bin:/usr/local/bin:/Users/Dev Account/bin:/home/linuxbrew/.linuxbrew/bin:/Users/Dev Account/.local/bin:/Users/Dev Account/.volta/bin"},
		{"windows", "C:\\Windows;C:\\Tools", home, "C:\\Windows;C:\\Tools"},
	} {
		got := desktopToolPath(tt.goos, tt.current, tt.home, 501, stat)
		if got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.goos, got, tt.want)
		}
		if again := desktopToolPath(tt.goos, got, tt.home, 501, stat); again != got {
			t.Errorf("%s: second pass changed %q to %q", tt.goos, got, again)
		}
	}
}

func TestDesktopToolPathRejectsUnsafeDirectories(t *testing.T) {
	const home = "/home/dev"
	const bin = home + "/.local/bin"
	tree := launcherTestTree(bin)
	for _, tt := range []struct {
		name, dir string
		mode      fs.FileMode
		owner     uint32
		want      string
	}{
		{"owned", bin, fs.ModeDir | 0o700, 501, "/app:" + bin},
		{"missing", bin, 0, 0, "/app"},
		{"file", bin, 0o755, 501, "/app"},
		{"no search permission", bin, fs.ModeDir | 0o600, 501, "/app"},
		{"symlink", bin, fs.ModeSymlink | 0o777, 501, "/app"},
		{"foreign owner", bin, fs.ModeDir | 0o755, 502, "/app"},
		{"group writable", bin, fs.ModeDir | 0o775, 501, "/app"},
		{"shared ancestor", "/home", fs.ModeDir | 0o777, 0, "/app"},
		{"foreign ancestor", home, fs.ModeDir | 0o755, 502, "/app"},
		{"redirected ancestor", home + "/.local", fs.ModeSymlink | 0o777, 501, "/app"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stat := func(dir string) (fs.FileMode, uint32) {
				if dir == tt.dir {
					return tt.mode, tt.owner
				}
				if dir == bin {
					t.Fatal("inspected a child of an untrusted directory")
				}
				return tree(dir)
			}
			if got := desktopToolPath("linux", "/app", home, 501, stat); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDesktopToolPathRejectsUnsafeHome(t *testing.T) {
	stat := func(string) (fs.FileMode, uint32) { return fs.ModeDir | 0o755, 501 }
	for _, home := range []string{"", ".", "/", "relative", "/home/../project", "/home/dev:/tmp", "/home/dev\n"} {
		if got := desktopToolPath("darwin", "", home, 501, stat); got != "/usr/bin:/bin:/opt/homebrew/bin:/usr/local/bin" {
			t.Errorf("unexpected PATH for HOME %q: %q", home, got)
		}
	}
}

func TestDesktopToolPathsIsolated(t *testing.T) {
	t.Setenv("PATH", "/app")
	addDesktopToolPaths(true)
	if got := os.Getenv("PATH"); got != "/app" {
		t.Fatalf("changed isolated PATH to %q", got)
	}
}
