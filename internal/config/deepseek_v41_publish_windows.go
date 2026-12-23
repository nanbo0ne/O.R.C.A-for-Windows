package config

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func publishDeepSeekV41File(tmp, path string, validate func(io.Reader) error) error {
	src, err := windows.UTF16PtrFromString(tmp)
	if err != nil {
		return err
	}
	dest, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if validate == nil {
		// No MOVEFILE_REPLACE_EXISTING: never clobber a racing backup.
		return windows.MoveFileEx(src, dest, 0)
	}

	// Wait for existing readers before taking the final snapshot. Do not
	// release the guard between validating the bytes and replacing the name.
	var h windows.Handle
	for attempt := 0; ; attempt++ {
		h, err = windows.CreateFile(dest, windows.GENERIC_READ, windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
		if err == nil {
			break
		}
		if attempt == 6 || (!errors.Is(err, windows.ERROR_SHARING_VIOLATION) &&
			!errors.Is(err, windows.ERROR_LOCK_VIOLATION) && !errors.Is(err, windows.ERROR_ACCESS_DENIED)) {
			return &os.PathError{Op: "open migration source", Path: path, Err: err}
		}
		time.Sleep(10 * time.Millisecond << attempt)
	}
	current := os.NewFile(uintptr(h), path)
	defer current.Close()
	if err = validate(current); err != nil {
		return err
	}
	return renameDeepSeekV41File(src, current)
}

// FileRenameInfoEx with POSIX semantics replaces the directory entry while
// the old file is still open. An unsupported filesystem must fail closed.
func renameDeepSeekV41File(src *uint16, current *os.File) error {
	path := current.Name()
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	name, err := windows.UTF16FromString(abs)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(src, windows.DELETE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)

	type renameInfo struct {
		Flags          uint32
		RootDirectory  windows.Handle
		FileNameLength uint32
		FileName       [1]uint16
	}
	buf := make([]byte, int(unsafe.Sizeof(renameInfo{}))+2*len(name))
	info := (*renameInfo)(unsafe.Pointer(&buf[0]))
	info.Flags = windows.FILE_RENAME_REPLACE_IF_EXISTS | windows.FILE_RENAME_POSIX_SEMANTICS
	info.FileNameLength = uint32(2 * (len(name) - 1))
	copy(unsafe.Slice(&info.FileName[0], len(name)), name)
	// FILE_SHARE_DELETE also permits an editor to move the old name aside
	// and create a different file. Never publish over a displaced source.
	expected, err := current.Stat()
	if err != nil {
		return err
	}
	actual, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(expected, actual) {
		return &os.PathError{Op: "migration source replaced", Path: path, Err: os.ErrExist}
	}
	if err := windows.SetFileInformationByHandle(h, windows.FileRenameInfoEx, &buf[0], uint32(len(buf))); err != nil {
		return &os.PathError{Op: "replace model settings", Path: path, Err: err}
	}
	return nil
}
