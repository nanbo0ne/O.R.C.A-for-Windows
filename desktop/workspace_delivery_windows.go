package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Pin each component from the local drive down without following a final
// reparse point. Deny delete sharing through native dispatch, and also deny
// write sharing on the inspected file.
func pinWorkspaceDelivery(path string) (*os.File, func(), error) {
	volume := filepath.VolumeName(path)
	if len(volume) != 2 || !filepath.IsLocal(strings.TrimPrefix(path[len(volume):], "\\")) {
		return nil, nil, os.ErrInvalid
	}
	drive, err := windows.UTF16PtrFromString(volume + "\\")
	if err != nil {
		return nil, nil, err
	}
	switch windows.GetDriveType(drive) {
	case windows.DRIVE_FIXED, windows.DRIVE_REMOVABLE, windows.DRIVE_RAMDISK:
	default:
		return nil, nil, os.ErrPermission
	}
	var paths []string
	for p := path; ; p = filepath.Dir(p) {
		paths = append(paths, p)
		if filepath.Dir(p) == p {
			break
		}
	}
	var parents []windows.Handle
	closeParents := func() {
		for i := len(parents) - 1; i >= 0; i-- {
			_ = windows.CloseHandle(parents[i])
		}
	}
	for i := len(paths) - 1; i >= 0; i-- {
		handle, err := openDeliveryHandle(paths[i], i == 0)
		if err != nil {
			closeParents()
			return nil, nil, err
		}
		if i == 0 {
			f := os.NewFile(uintptr(handle), path)
			return f, func() {
				f.Close()
				closeParents()
			}, nil
		}
		parents = append(parents, handle)
	}
	return nil, nil, os.ErrInvalid
}

func openDeliveryHandle(path string, leaf bool) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	access := uint32(windows.FILE_READ_ATTRIBUTES)
	share := uint32(windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE)
	if leaf {
		access, share = windows.GENERIC_READ, windows.FILE_SHARE_READ
	}
	h, err := windows.CreateFile(name, access, share, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, err
	}
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &info) != nil || !deliveryAttributesAllowed(info, leaf) {
		_ = windows.CloseHandle(h)
		return 0, os.ErrPermission
	}
	if leaf {
		buf := make([]uint16, 32768)
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil || n >= uint32(len(buf)) || !strings.EqualFold(windows.UTF16ToString(buf[:n]), "\\\\?\\"+path) {
			_ = windows.CloseHandle(h)
			return 0, os.ErrPermission
		}
	}
	return h, nil
}

func deliveryAttributesAllowed(info windows.ByHandleFileInformation, leaf bool) bool {
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_OFFLINE) != 0 {
		return false
	}
	return info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 || (leaf && info.NumberOfLinks == 1)
}

// Select an absolute shell item, not an Explorer command line. A zero child
// count tells the shell to select the item in its parent directory.
func revealWorkspaceDelivery(path string) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil && err != syscall.Errno(1) {
		return err
	}
	defer windows.CoUninitialize()
	shell := windows.NewLazySystemDLL("shell32.dll")
	var item *byte
	hr, _, _ := shell.NewProc("SHParseDisplayName").Call(uintptr(unsafe.Pointer(name)), 0, uintptr(unsafe.Pointer(&item)), 0, 0)
	if int32(hr) < 0 || item == nil {
		return os.ErrInvalid
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(item))
	hr, _, _ = shell.NewProc("SHOpenFolderAndSelectItems").Call(uintptr(unsafe.Pointer(item)), 0, 0, 0)
	if int32(hr) < 0 {
		return syscall.Errno(hr)
	}
	return nil
}
