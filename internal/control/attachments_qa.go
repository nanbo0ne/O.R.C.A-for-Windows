package control

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
)

// Portable QA fixes its isolated home at <executable dir>/QA-Data. Beta also
// enables isolation, but must continue rejecting external state writes. Roots
// already inside the private profile (including upload staging) stay in place.
func qaAttachmentDir(workspace string) string {
	if !config.IsolatedProfileEnabled() {
		return ""
	}
	home, err := config.ProfileHomeDir()
	if err != nil || !strings.EqualFold(filepath.Base(home), "QA-Data") {
		return ""
	}
	root, err := workspaceRootPath(workspace)
	if err != nil {
		return ""
	}
	if rel, err := filepath.Rel(home, root); err == nil && filepath.IsLocal(rel) {
		return ""
	}
	return config.ProjectStatePath(root, "attachments")
}

// Only the generated flat namespace is virtual. Never reinterpret a legacy
// profile, nested path, alternate data stream or traversal as a QA attachment.
func qaAttachmentName(path string) (string, error) {
	name, ok := strings.CutPrefix(filepath.ToSlash(path), ".orca/attachments/")
	if !ok || !filepath.IsLocal(name) || name == "." || strings.ContainsAny(name, "/\\:\x00\r\n") {
		return "", fmt.Errorf("invalid QA attachment reference")
	}
	return name, nil
}

// Pin each component, including the project key: a junction to another project
// inside QA-Data would still pass the profile-wide containment check.
func openQAAttachmentDir(dir string, create bool) (*os.Root, error) {
	if err := config.ValidateProfileDataPath(dir); err != nil {
		return nil, err
	}
	home, err := config.ProfileHomeDir()
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(home, dir)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return nil, fmt.Errorf("invalid QA attachment directory")
	}
	root, err := openTaskImageRoot(home)
	if err != nil {
		return nil, err
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if create {
			if err := root.Mkdir(part, 0o700); err != nil && !os.IsExist(err) {
				root.Close()
				return nil, err
			}
		}
		child, err := openTaskImageDir(root, part)
		root.Close()
		if err != nil {
			return nil, err
		}
		root = child
	}
	return root, nil
}

func qaAttachmentPath(dir, path string) (string, error) {
	name, err := qaAttachmentName(path)
	if err != nil {
		return "", err
	}
	root, err := openQAAttachmentDir(dir, false)
	if err != nil {
		return "", err
	}
	defer root.Close()
	info, err := taskImagePathInfo(root, name)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("QA attachment must be a regular file")
	}
	return filepath.Join(dir, name), nil
}

func readQAAttachment(dir, path string) ([]byte, error) {
	name, err := qaAttachmentName(path)
	if err != nil {
		return nil, err
	}
	root, err := openQAAttachmentDir(dir, false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return readPinnedTaskImage(root, name)
}

func readQAImage(dir, path string) ([]byte, string, error) {
	raw, err := readQAAttachment(dir, path)
	if err != nil {
		return nil, "", err
	}
	mime := detectedImageMime(raw)
	if mime == "" {
		return nil, "", fmt.Errorf("attachment is not an image")
	}
	return raw, mime, nil
}
