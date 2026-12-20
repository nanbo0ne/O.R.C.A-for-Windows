//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sys/unix"
)

func pinWorkspaceDelivery(path string) (*os.File, func(), error) {
	const flags = unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	fd, err := unix.Open("/", flags|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, nil, err
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	var before unix.Stat_t
	for i, part := range parts {
		mode := flags
		if i < len(parts)-1 {
			mode |= unix.O_DIRECTORY
		} else {
			// Do not even open a device, socket or FIFO to classify it.
			err := unix.Fstatat(fd, part, &before, unix.AT_SYMLINK_NOFOLLOW)
			kind := before.Mode & unix.S_IFMT
			if err != nil || (kind != unix.S_IFDIR && (kind != unix.S_IFREG || before.Nlink != 1)) {
				_ = unix.Close(fd)
				return nil, nil, os.ErrPermission
			}
		}
		next, err := unix.Openat(fd, part, mode, 0)
		_ = unix.Close(fd)
		if err != nil {
			return nil, nil, err
		}
		fd = next
	}
	var after unix.Stat_t
	if unix.Fstat(fd, &after) != nil || before.Dev != after.Dev || before.Ino != after.Ino ||
		before.Mode != after.Mode || before.Nlink != after.Nlink {
		_ = unix.Close(fd)
		return nil, nil, os.ErrPermission
	}
	f := os.NewFile(uintptr(fd), path)
	return f, func() { f.Close() }, nil
}

func revealWorkspaceDelivery(path string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("/usr/bin/open", "-R", path).Start()
	}
	// A reveal action never passes the untrusted item to xdg-open.
	return exec.Command("xdg-open", filepath.Dir(path)).Start()
}
