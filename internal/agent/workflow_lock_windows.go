//go:build windows

package agent

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

func lockWorkflow(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
}

// Windows has no portable directory fsync. The file is flushed before rename.
func syncWorkflowDir(*os.Root) error { return nil }

// LastWriteTime alone is restorable. Also bind the file ID and NT change
// time, queried on the same handle as the authorized delivery read.
func workflowFileVersion(f *os.File) string {
	h := windows.Handle(f.Fd())
	var id windows.ByHandleFileInformation
	var basic [5]uint64 // aligned FILE_BASIC_INFO: four LARGE_INTEGERs, attributes, padding
	if windows.GetFileInformationByHandle(h, &id) != nil ||
		windows.GetFileInformationByHandleEx(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic))) != nil {
		return ""
	}
	change := basic[3]
	if change == 0 || id.FileIndexHigh == 0 && id.FileIndexLow == 0 {
		return ""
	}
	return fmt.Sprintf("%d:%d:%d:%d", id.VolumeSerialNumber, id.FileIndexHigh, id.FileIndexLow, change)
}
