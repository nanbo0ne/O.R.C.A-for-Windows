package main

import (
	"os"
	"syscall"
	"testing"
)

type historyWindowsInfo struct {
	os.FileInfo
	attributes uint32
}

func (i historyWindowsInfo) Sys() any {
	return &syscall.Win32FileAttributeData{FileAttributes: i.attributes}
}

func (i historyWindowsInfo) Mode() os.FileMode { return 0 }

func TestAutomationHistoryWindowsReparseAttributes(t *testing.T) {
	// A reparse point need not be reported as ModeSymlink.
	if !historyLink(historyWindowsInfo{attributes: syscall.FILE_ATTRIBUTE_REPARSE_POINT}) {
		t.Fatal("accepted a reparse point with regular file mode")
	}
	if historyLink(historyWindowsInfo{attributes: syscall.FILE_ATTRIBUTE_NORMAL}) {
		t.Fatal("rejected an ordinary Windows file")
	}
}
