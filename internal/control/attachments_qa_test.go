package control

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func qaAttachmentProjects(t *testing.T) (string, string, string) {
	t.Helper()
	base := t.TempDir()
	home := filepath.Join(base, "QA-Data")
	a, b := filepath.Join(base, "one", "project"), filepath.Join(base, "two", "project")
	for _, path := range []string{home, a, b} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.SetIsolatedProfileHome(home); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = config.SetIsolatedProfileHome("") })
	return home, a, b
}

func TestAttachmentProfileCompatibility(t *testing.T) {
	for _, profile := range []string{"stable", "ORCA beta", "QA-Data"} {
		t.Run(profile, func(t *testing.T) {
			base := t.TempDir()
			workspace := filepath.Join(base, "project")
			if profile != "stable" {
				home := filepath.Join(base, profile)
				if err := os.MkdirAll(home, 0700); err != nil {
					t.Fatal(err)
				}
				if err := config.SetIsolatedProfileHome(home); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = config.SetIsolatedProfileHome("") })
				if profile == "ORCA beta" {
					if _, err := SaveImageBytesAt(workspace, "image/png", taskImagePNG(t, 15)); err == nil {
						t.Fatal("Beta gained external attachment storage")
					}
				}
				workspace = filepath.Join(home, "workspace")
			}
			raw := taskImagePNG(t, 42)
			ref, err := SaveImageBytesAt(workspace, "image/png", raw)
			if err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(filepath.Join(workspace, ref)); err != nil || !bytes.Equal(data, raw) {
				t.Fatalf("original attachment location changed: %v", err)
			}
			if got, err := LoadImageContent(t.Context(), workspace, provider.ImageContent{Path: ref}); err != nil || got.Data != base64.StdEncoding.EncodeToString(raw) {
				t.Fatalf("original attachment reload failed: %v", err)
			}
		})
	}
}

func TestQAExternalAttachmentRoundTrip(t *testing.T) {
	home, a, b := qaAttachmentProjects(t)
	raw := taskImagePNG(t, 16)
	encoded := base64.StdEncoding.EncodeToString(raw)
	url := "data:image/png;base64," + encoded
	const text = "synthetic document"
	picture, err := SaveImageDataURLAt(a, url)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := SaveAttachmentDataURLAt(a, "sample.txt", "data:text/plain;base64,"+base64.StdEncoding.EncodeToString([]byte(text)))
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{picture, doc} {
		want := config.ProjectStatePath(a, "attachments", filepath.Base(ref))
		path, err := cleanAttachmentPathAt(ref, a)
		if err != nil || path != want || config.ValidateProfileDataPath(path) != nil || !strings.HasPrefix(ref, ".orca/attachments/") {
			t.Fatalf("ref=%q path=%q want=%q err=%v", ref, path, want, err)
		}
		if fileRefExists(ref, b) {
			t.Fatal("cross-project reference")
		}
	}
	c := &Controller{cpRoot: a}
	line := "@" + picture + " @" + doc
	block, images, errs, err := c.resolveRefsWithImages(t.Context(), line, true)
	if !c.HasRefs(line) || err != nil || len(errs) != 0 || !strings.Contains(block, text) || strings.Contains(block, home) ||
		len(images) != 1 || images[0].Path != picture || images[0].Data != encoded {
		t.Fatalf("block=%q images=%v errs=%v err=%v", block, images, errs, err)
	}
	if got, err := ImageDataURLAt(picture, a); err != nil || got != url {
		t.Fatalf("image preview: %v", err)
	}
	if _, err := ImageDataURLAt(picture, b); err == nil {
		t.Fatal("preview crossed projects")
	}
	src := putTaskImage(t, b, "original.png", taskImagePNG(t, 128))
	other, err := SaveImageFileAt(src, b)
	if err != nil {
		t.Fatal(err)
	}
	dirA := config.ProjectStatePath(a, "attachments")
	dirB := config.ProjectStatePath(b, "attachments")
	if dirA == dirB || fileRefExists(other, a) {
		t.Fatal("same-basename projects shared a directory")
	}
	putTaskImage(t, dirB, filepath.Base(picture), taskImagePNG(t, 128))
	if got, err := ImageDataURLAt(picture, b); err != nil || got == url {
		t.Fatalf("same logical name failed to resolve independently: %v", err)
	}
	fork, err := CopyWorkspaceImage(picture, a, b)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ImageDataURLAt(fork, b); err != nil || got != url {
		t.Fatalf("forked image: %v", err)
	}
	textFile := putTaskImage(t, a, "sample.txt", []byte(text))
	fileRef, err := SaveAttachmentFileAt(textFile, b)
	if err != nil {
		t.Fatal(err)
	}
	if got, _, err := readFileRef(fileRef, b); err != nil || got != text {
		t.Fatalf("file ref: %q %v", got, err)
	}
	for _, project := range []string{a, b} {
		if _, err := os.Stat(filepath.Join(project, ".orca")); !os.IsNotExist(err) {
			t.Fatal("wrote into external project state")
		}
	}
}

func TestQAExternalAttachmentSnapshots(t *testing.T) {
	_, a, b := qaAttachmentProjects(t)
	raw := taskImagePNG(t, 60)
	encoded := base64.StdEncoding.EncodeToString(raw)
	putTaskImage(t, a, "screen.png", raw)
	c := &Controller{cpRoot: a}
	image, err := c.prepareVisionImage("screen.png")
	if err != nil || image.Data != encoded || !isAttachmentRef(image.Path) {
		t.Fatalf("workspace snapshot: %v", err)
	}
	putTaskImage(t, a, "screen.png", taskImagePNG(t, 80))
	_, _, _, frozen, err := c.snapshotGuidanceImages(image.Path, "", "", []provider.ImageContent{image})
	if err != nil || len(frozen) != 1 || frozen[0].Path == image.Path {
		t.Fatalf("guidance snapshot: %v", err)
	}
	image.Data = ""
	if _, _, err := resolveTaskImages(t.Context(), a, []string{image.Path}, "fixture", nil, allowTaskImages(), 1, maxVisionImageBytesPerTurn); err == nil {
		t.Fatal("private attachment accepted without current-turn membership")
	}
	gate := taskImagePolicyGate{Gate: allowTaskImages(), policy: permission.New("allow", nil, nil, nil), workspace: a}
	task, n, err := resolveTaskImages(t.Context(), a, []string{image.Path}, "fixture", []provider.ImageContent{image}, gate, 1, maxVisionImageBytesPerTurn)
	if err != nil || len(task) != 1 || task[0].Path == image.Path || n != int64(len(raw)) {
		t.Fatalf("task snapshot: %v", err)
	}
	for _, ref := range []string{image.Path, frozen[0].Path, task[0].Path} {
		got, err := LoadImageContent(t.Context(), a, provider.ImageContent{Path: ref})
		if err != nil || got.Data != encoded || got.Path != ref {
			t.Fatalf("snapshot reload: %q %v", ref, err)
		}
		if _, err := LoadImageContent(t.Context(), b, provider.ImageContent{Path: ref}); err == nil {
			t.Fatal("cross-project reload")
		}
		data, err := os.ReadFile(config.ProjectStatePath(a, "attachments", filepath.Base(ref)))
		if err != nil || !bytes.Equal(data, raw) {
			t.Fatalf("wrong stored bytes: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(a, ".orca")); !os.IsNotExist(err) {
		t.Fatal("wrote snapshots to external .orca")
	}
}

func TestQAExternalAttachmentReadPolicy(t *testing.T) {
	_, a, _ := qaAttachmentProjects(t)
	ref, err := SaveImageBytesAt(a, "image/png", taskImagePNG(t, 10))
	if err != nil {
		t.Fatal(err)
	}
	physical := config.ProjectStatePath(a, "attachments", filepath.Base(ref))
	for _, alias := range []string{ref, filepath.Join(a, ref), physical} {
		policy := permission.New("allow", nil, nil, []string{"read_file(" + filepath.ToSlash(alias) + ")"})
		policy.WorkspaceDir = a
		gate := taskImagePolicyGate{Gate: permission.NewGate(policy, nil), policy: policy, workspace: a}
		_, _, err := resolveTaskImages(t.Context(), a, []string{ref}, "fixture", []provider.ImageContent{{Path: ref}}, gate, 1, maxVisionImageBytesPerTurn)
		if err == nil || !strings.Contains(err.Error(), "read_file denied") {
			t.Errorf("deny rule for %s: %v", alias, err)
		}
	}
}

func TestQAExternalAttachmentNoFallback(t *testing.T) {
	_, a, b := qaAttachmentProjects(t)
	const ref = ".orca/attachments/fixture.png"
	raw := taskImagePNG(t, 7)
	putTaskImage(t, a, ref, raw)
	if _, err := ImageDataURLAt(ref, a); err == nil || fileRefExists(ref, a) {
		t.Fatal("read external project attachment as QA state")
	}
	if _, err := SaveImageFileAt(filepath.Join(a, ref), b); err == nil {
		t.Fatal("imported protected project state")
	}
	dir := config.ProjectStatePath(a, "attachments")
	putTaskImage(t, dir, filepath.Base(ref), raw)
	for _, path := range []string{".orca/attachments/../attachments/fixture.png", ".deepseek-orca/attachments/fixture.png", ref + ":data", filepath.Join(dir, filepath.Base(ref))} {
		if _, err := ImageDataURLAt(path, a); err == nil || fileRefExists(path, a) {
			t.Fatalf("invalid reference %q resolved", path)
		}
	}
	if err := os.Link(filepath.Join(dir, filepath.Base(ref)), filepath.Join(dir, "link.png")); err != nil {
		t.Fatal(err)
	}
	if _, err := ImageDataURLAt(ref, a); err == nil {
		t.Fatal("accepted hard-linked image")
	}
	if _, _, err := readFileRef(ref, a); err == nil {
		t.Fatal("accepted hard-linked file")
	}
}

func TestQAExternalAttachmentLinkedProject(t *testing.T) {
	_, a, b := qaAttachmentProjects(t)
	raw := taskImagePNG(t, 123)
	ref, err := SaveImageBytesAt(a, "image/png", raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(config.ProjectStatePath(a)), filepath.Dir(config.ProjectStatePath(b))); err != nil {
		t.Skipf("directory symlink unavailable: %v", err)
	}
	if _, err := SaveImageBytesAt(b, "image/png", raw); err == nil {
		t.Fatal("wrote through project link")
	}
	if _, err := ImageDataURLAt(ref, b); err == nil || fileRefExists(ref, b) {
		t.Fatal("read through project link")
	}
}
