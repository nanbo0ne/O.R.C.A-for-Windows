//go:build windows

package hosttools

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

// Reject UNC, device namespaces and mapped remote drives before inspecting
// directory entries. A drive letter alone does not imply a local path.
func localVolume(path string) bool {
	volume := filepath.VolumeName(path)
	if len(volume) != 2 {
		return false
	}
	root, err := windows.UTF16PtrFromString(volume + "\\")
	if err != nil {
		return false
	}
	switch windows.GetDriveType(root) {
	case windows.DRIVE_FIXED, windows.DRIVE_REMOVABLE, windows.DRIVE_RAMDISK:
		return true
	default:
		return false
	}
}
