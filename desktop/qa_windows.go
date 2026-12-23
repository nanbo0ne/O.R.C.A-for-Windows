package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func qaPlatformEnvironment(dir string) (map[string]string, error) {
	if !filepath.IsAbs(dir) || len(filepath.VolumeName(dir)) != 2 || strings.Contains(dir, ";") {
		return nil, errors.New("portable QA requires a local executable directory")
	}
	drive, err := windows.UTF16PtrFromString(filepath.VolumeName(dir) + `\`)
	if err != nil || windows.GetDriveType(drive) == windows.DRIVE_REMOTE {
		return nil, errors.New("portable QA cannot run from a network drive")
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	win := filepath.Dir(system)
	env := map[string]string{
		"SystemRoot": win, "WINDIR": win, "SystemDrive": filepath.VolumeName(win),
		"ComSpec": filepath.Join(system, "cmd.exe"), "PATHEXT": ".COM;.EXE;.BAT;.CMD",
		"PATH":                        strings.Join([]string{system, win, filepath.Join(system, "WindowsPowerShell", "v1.0"), dir}, ";"),
		"POWERSHELL_TELEMETRY_OPTOUT": "1", "POWERSHELL_UPDATECHECK": "Off",
	}
	for _, key := range []string{"OS", "PROCESSOR_ARCHITECTURE", "NUMBER_OF_PROCESSORS", "ProgramFiles", "ProgramFiles(x86)", "ProgramW6432", "ProgramData", "CommonProgramFiles", "CommonProgramFiles(x86)"} {
		if value, ok := os.LookupEnv(key); ok {
			env[key] = value
		}
	}
	return env, nil
}

// Attribute-only handles avoid reading data or contending with WebView2's
// exclusive file locks. Hard links are not reported as reparse points.
func qaPlainFile(path string) bool {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	h, err := windows.CreateFile(p, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	return windows.GetFileInformationByHandle(h, &info) == nil && info.NumberOfLinks == 1 &&
		info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) == 0
}
