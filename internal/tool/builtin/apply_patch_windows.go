package builtin

import (
	"os"
	"syscall"
)

func patchIsLink(info os.FileInfo) bool {
	attr, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return !ok || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 ||
		attr.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func patchSingleLink(file *os.File, _ os.FileInfo) bool {
	var info syscall.ByHandleFileInformation
	return syscall.GetFileInformationByHandle(syscall.Handle(file.Fd()), &info) == nil &&
		info.NumberOfLinks == 1 && info.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0
}
