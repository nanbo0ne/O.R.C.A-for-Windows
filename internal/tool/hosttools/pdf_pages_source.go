package hosttools

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

func pdfSourcePath(workDir, name string) (string, string, error) {
	if !strings.EqualFold(filepath.Ext(name), ".pdf") {
		return "", "", fmt.Errorf("a local workspace .pdf path is required")
	}
	return localSourcePath(workDir, name)
}

func (t *readPDFTool) readSource(ctx context.Context, name string, vision bool) ([]byte, string, error) {
	root, rel, err := pdfSourcePath(t.root, name)
	if err != nil {
		return nil, "", err
	}
	if err := approveWorkspaceRead(ctx, t.gate, root, rel, "read_pdf", vision); err != nil {
		return nil, "", err
	}
	path := filepath.Join(root, rel)
	if !config.ProfileDiscoveryAllowed(path) {
		return nil, "", fmt.Errorf("PDF path belongs to a protected profile")
	}
	parent, err := openLocalParent(filepath.Dir(path))
	if err != nil {
		return nil, "", err
	}
	defer parent.Close()
	base := filepath.Base(rel)
	before, err := parent.Lstat(base)
	if err != nil {
		return nil, "", err
	}
	if !before.Mode().IsRegular() || localFileLink(before) || before.Size() < 5 || before.Size() > pdfSourceLimit {
		return nil, "", fmt.Errorf("PDF must be a regular non-link file up to 25 MiB")
	}
	f, err := parent.Open(base)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(before, opened) || !opened.Mode().IsRegular() || !localSingleFile(f, opened) {
		return nil, "", fmt.Errorf("PDF changed during open or is a hard link/reparse point")
	}
	data, err := io.ReadAll(io.LimitReader(f, pdfSourceLimit+1))
	if err != nil {
		return nil, "", err
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	after, err := f.Stat()
	current, currentErr := parent.Lstat(base)
	if err != nil || currentErr != nil || !os.SameFile(opened, current) || localFileLink(current) || !localSingleFile(f, after) ||
		!after.ModTime().Equal(opened.ModTime()) || after.Size() != opened.Size() || int64(len(data)) != opened.Size() || len(data) > pdfSourceLimit {
		return nil, "", fmt.Errorf("PDF changed while reading")
	}
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		return nil, "", fmt.Errorf("invalid PDF header")
	}
	return data, filepath.ToSlash(rel), nil
}
