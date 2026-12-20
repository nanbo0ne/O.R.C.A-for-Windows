package builtin

import (
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// EvalSymlinks can leave NTFS junctions intact. Open the directory itself
// (not the reparse point) to pin the final target for both roots and callers.
func commandFinalPath(path string) (string, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", err
		}
		if n >= uint32(len(buf)) {
			buf = make([]uint16, n+1)
			continue
		}
		resolved := windows.UTF16ToString(buf[:n])
		if suffix, ok := strings.CutPrefix(resolved, `\\?\UNC\`); ok {
			return filepath.Clean(`\\` + suffix), nil
		}
		return filepath.Clean(strings.TrimPrefix(resolved, `\\?\`)), nil
	}
}

// cmd.exe does not implement CommandLineToArgvW. /D disables AutoRun and /S
// removes just the outer pair of quotes, preserving literal inner quotes.
func configureCommandPrompt(cmd *exec.Cmd, command string) {
	cmd.SysProcAttr.CmdLine = `cmd.exe /D /S /C "` + command + `"`
}
