//go:build !windows

package config

import (
	"io"
	"os"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/fileutil"
)

func publishDeepSeekV41File(tmp, path string, validate func(io.Reader) error) error {
	if validate == nil {
		return os.Link(tmp, path)
	}
	return fileutil.RenameReplaceChecked(tmp, path, func() error {
		current, err := os.Open(path)
		if err != nil {
			return err
		}
		defer current.Close()
		return validate(current)
	})
}
