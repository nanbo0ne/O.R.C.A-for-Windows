//go:build darwin || linux

package main

import (
	"io/fs"
	"os"
	"os/user"
	"runtime"
	"syscall"
)

func addDesktopToolPaths(isolated bool) {
	if isolated || os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid() {
		return
	}
	// Never treat a redirected HOME (e.g. a workspace) as an installation root.
	var home string
	if account, err := user.Current(); err == nil && account.HomeDir == os.Getenv("HOME") {
		home = account.HomeDir
	}
	current := os.Getenv("PATH")
	if next := desktopToolPath(runtime.GOOS, current, home, uint32(os.Geteuid()), launcherDirInfo); next != current {
		_ = os.Setenv("PATH", next)
	}
}

func launcherDirInfo(dir string) (fs.FileMode, uint32) {
	info, err := os.Lstat(dir)
	if err != nil {
		return 0, 0
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0
	}
	return info.Mode(), stat.Uid
}
