package hosttools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

// Three independent pages: two distinct strings and an image-only red page.
// Build a proper xref table so this tests actual parsers, not error recovery.
func SyntheticPagesPDF() []byte {
	page := func(content int) string {
		return fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 100] /Resources << /Font << /F1 6 0 R >> /XObject << /Scan 10 0 R >> >> /Contents %d 0 R >>", content)
	}
	stream := func(attrs, data string) string {
		return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", attrs, len(data), data)
	}
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Count 3 /Kids [3 0 R 4 0 R 5 0 R] >>",
		page(7), page(8), page(9),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		stream("", "BT /F1 14 Tf 10 40 Td (ALPHA-123) Tj ET"),
		stream("", "BT /F1 14 Tf 10 40 Td (BETA-456) Tj ET"),
		stream("", "q 200 0 0 100 0 0 cm /Scan Do Q"),
		stream("/Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceRGB /BitsPerComponent 8", "\xff\x00\x00"),
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	var offsets []int
	for i, obj := range objs {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, obj)
	}
	pos := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, n := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", n)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, pos)
	return b.Bytes()
}

func pdfFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "sample.pdf"), SyntheticPagesPDF(), 0600); err != nil {
		t.Fatal(err)
	}
	return root
}

func pdfAllow() *permission.Gate {
	return permission.NewGate(permission.New("allow", nil, nil, nil), nil)
}

func TestPDFPagesTextLayer(t *testing.T) {
	root := pdfFixture(t)
	reader := NewReadPDFTool(root, pdfAllow(), nil)
	if reader.Name() != "read_pdf" || reader.ReadOnly() || !json.Valid(reader.Schema()) {
		t.Fatal("tool registration")
	}
	ctx := agent.WithTaskImageResolver(context.Background(), func(context.Context, []string, string) ([]provider.ImageContent, error) {
		t.Fatal("text extraction must not send images")
		return nil, nil
	})
	out, err := reader.Execute(ctx, []byte(`{"path":"sample.pdf","page":2}`))
	if err != nil && strings.Contains(err.Error(), "requires Poppler") {
		t.Skip(err)
	}
	if err != nil || !strings.Contains(out, "BETA-456") || strings.Contains(out, "ALPHA-123") {
		t.Fatalf("single page: %q %v", out, err)
	}
	out, err = reader.Execute(ctx, []byte(`{"path":"sample.pdf","pages":"2-3,1,2"}`))
	if err != nil || strings.Count(out, "BETA-456") != 1 || !strings.Contains(out, "No extractable text") || !strings.Contains(out, "ALPHA-123") || strings.Index(out, "BETA-456") > strings.Index(out, "ALPHA-123") {
		t.Fatalf("multi-page: %q %v", out, err)
	}
	t.Logf("text extraction: %s", out)
	if out, err := reader.Execute(ctx, []byte(`{"path":"sample.pdf","page":4}`)); err == nil || out != "" {
		t.Fatalf("out of range: %q %v", out, err)
	}
}

func pdfVisionTool(root string, prov provider.Provider) *agent.ViewImageTool {
	task := agent.NewTaskTool(prov, nil, tool.NewRegistry(), 1, 4096, 0, 0, 0, 0, "", "", pdfAllow(), "", "", nil).
		WithTranscripts(nil, root, "synthetic/vision", "").
		WithVision("on", func(string) string { return "supported" }, nil)
	return agent.NewViewImageTool(task)
}

func TestPDFPagesRenderedVision(t *testing.T) {
	root := pdfFixture(t)
	mock := testutil.NewMock("vision", testutil.Turn{Text: "red scan"})
	reader := NewReadPDFTool(root, pdfAllow(), pdfVisionTool(root, mock))
	args := []byte(`{"path":"sample.pdf","pages":"3,1","mode":"vision","prompt":"Check scan."}`)
	ctx, end := agent.WithParentTurn(context.Background())
	defer end()
	seen := 0
	approved := false
	resolve := func(call context.Context, names []string, model string) ([]provider.ImageContent, error) {
		seen++
		if model != "synthetic/vision" || !reflect.DeepEqual(names, []string{"sample.pdf.page-3.png", "sample.pdf.page-1.png"}) {
			t.Fatalf("destination=%s pages=%q", model, names)
		}
		images := agent.TurnImages(call)
		if len(images) != 2 || images[0].MediaType != "image/png" || images[0].Path != names[0] {
			t.Fatal("rendered inputs missing")
		}
		if !approved {
			return nil, errors.New("image_send denied")
		}
		for i := range images {
			images[i].Path = fmt.Sprintf("snapshot-%d.png", i)
		}
		return images, nil
	}
	scoped := agent.WithTaskImageResolver(ctx, resolve)
	out, err := reader.Execute(scoped, args)
	if err != nil && strings.Contains(err.Error(), "requires Poppler") {
		t.Skip(err)
	}
	if err == nil || !strings.Contains(err.Error(), "image_send denied") || out != "" || seen != 1 || len(mock.Requests()) != 0 {
		t.Fatalf("denial: out=%q err=%v approvals=%d", out, err, seen)
	}
	approved = true
	out, err = reader.Execute(scoped, args)
	if err != nil || !strings.Contains(out, "red scan") || !strings.Contains(out, "Vision subtask") || strings.Contains(out, "iVBOR") || seen != 2 {
		t.Fatalf("vision: %q %v", out, err)
	}
	if len(agent.TurnImages(scoped)) != 0 || len(mock.Requests()) != 1 {
		t.Fatal("render context leaked or wrong request count")
	}
	msg := mock.Requests()[0].Messages[1]
	if !strings.Contains(msg.Content, "[3 1]") || !strings.Contains(msg.Content, "Check scan.") || len(msg.Images) != 2 {
		t.Fatalf("lost page order: %q", msg.Content)
	}
	for i, img := range msg.Images {
		raw, err := base64.StdEncoding.DecodeString(img.Data)
		if err != nil {
			t.Fatal(err)
		}
		page, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		w, h := page.Bounds().Dx(), page.Bounds().Dy()
		r, g, b, _ := page.At(w/2, h/2).RGBA()
		if w != 1600 || h != 800 || (i == 0) != (r > 60000 && b < 5000 && g < 5000) {
			t.Fatalf("wrong rendered page %d: %dx%d pixel=%d,%d,%d", i, w, h, r, g, b)
		}
		t.Logf("image %d: %dx%d center RGB %d,%d,%d", i, w, h, r>>8, g>>8, b>>8)
	}
	files, err := os.ReadDir(root)
	if err != nil || len(files) != 1 || files[0].Name() != "sample.pdf" {
		t.Fatal("unexpected renderer files")
	}
}

func TestPDFPagesSelectionAndLimits(t *testing.T) {
	for _, raw := range []string{
		`{"path":"sample.pdf","Path":"other.pdf"}`,
		`{"path":"sample.pdf","path":"other.pdf"}`,
		`{"path":"sample.pdf","mode":"text","mode":"vision"}`,
		`{"path":"sample.pdf","pages":null}`,
		`{"path":"sample.pdf","page":null}`,
		`{"path":"sample.pdf","page":"2"}`,
		`{"path":"sample.pdf","path2":"other.pdf"}`,
		`{"path":"sample.pdf"}{}`,
	} {
		var p pdfPageArgs
		if p.decode([]byte(raw)) == nil {
			t.Errorf("ambiguous input accepted: %s", raw)
		}
	}
	for _, tc := range []struct {
		raw  string
		want []int
	}{
		{`{}`, []int{1}},
		{`{"page":7}`, []int{7}},
		{`{"pages":"4, 2-4, 1"}`, []int{4, 2, 3, 1}},
		{`{"pages":"1-8"}`, []int{1, 2, 3, 4, 5, 6, 7, 8}},
		{`{"pages":"1-9"}`, nil},
		{`{"pages":"1-8,10"}`, nil},
		{`{"pages":"4-2"}`, nil},
		{`{"pages":"1,2,"}`, nil},
		{`{"pages":"-1"}`, nil},
		{`{"pages":""}`, nil},
		{`{"page":0}`, nil},
		{`{"pages":"1-9999999999999999999999999"}`, nil},
		{`{"page":1,"pages":"2"}`, nil},
	} {
		var p pdfPageArgs
		if err := p.decode([]byte(tc.raw)); err != nil {
			t.Fatal(err)
		}
		got, err := p.selection()
		if !reflect.DeepEqual(got, tc.want) || (tc.want == nil) != (err != nil) {
			t.Errorf("%s => %v %v", tc.raw, got, err)
		}
	}
	buf := pdfOutput{limit: 5}
	if n, err := buf.Write([]byte("123456789")); n != 9 || err != nil || !buf.truncated || buf.buf.String() != "12345" {
		t.Fatal("output bound not enforced")
	}
}

type pdfApproval func(context.Context, string, string, json.RawMessage) (bool, bool, error)

func (a pdfApproval) Approve(ctx context.Context, name, subject string, args json.RawMessage) (bool, bool, error) {
	return a(ctx, name, subject, args)
}

func TestPDFPagesInteractiveReadApproval(t *testing.T) {
	root := pdfFixture(t)
	reader := &readPDFTool{root: root, gate: pdfAllow()}
	for _, approve := range []bool{false, true} {
		calls := 0
		host := permission.NewGate(permission.New("allow", nil, []string{"read_file(./sample.pdf)"}, nil),
			pdfApproval(func(_ context.Context, name, subject string, args json.RawMessage) (bool, bool, error) {
				calls++
				if name != "read_file" || subject != filepath.Join(root, "sample.pdf") || permission.Subject(args) != subject {
					t.Fatalf("wrong PDF approval: %s %s", name, subject)
				}
				return approve, false, nil
			}))
		ctx := WithWorkspaceReadGate(context.Background(), host)
		data, _, err := reader.readSource(ctx, "sample.pdf", false)
		if calls != 1 || (err == nil) != approve || (len(data) != 0) != approve {
			t.Fatalf("approve=%v calls=%d err=%v", approve, calls, err)
		}
		if host.Policy.Ask[0].Subject != "./sample.pdf" {
			t.Fatal("host gate mutated")
		}
	}
	if _, _, err := reader.readSource(WithWorkspaceReadGate(context.Background(), nil), "sample.pdf", false); err == nil {
		t.Fatal("missing bound gate fell back to permissive gate")
	}
}

func TestPDFPagesPolicyAndSourceBoundaries(t *testing.T) {
	root := pdfFixture(t)
	ctx := context.Background()
	name := filepath.Join(root, "sample.pdf")
	aliases := []string{"sample.pdf", "./sample.pdf", name, filepath.ToSlash(name)}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		aliases = append(aliases, "SaMpLe.PDF", strings.ToUpper(filepath.ToSlash(name)))
	}
	for _, alias := range aliases {
		gate := permission.NewGate(permission.New("allow", nil, nil, []string{"read_file(" + alias + ")"}), nil)
		reader := NewReadPDFTool(root, gate, nil)
		if _, err := reader.Execute(ctx, []byte(`{"path":"sample.pdf"}`)); err == nil || !strings.Contains(err.Error(), "denied") {
			t.Fatalf("policy alias %q: %v", alias, err)
		}
	}
	ask := permission.NewGate(permission.New("allow", nil, []string{"read_file(./sample.pdf)"}, nil), nil)
	reader := NewReadPDFTool(root, pdfAllow(), nil)
	if _, err := reader.Execute(WithWorkspaceReadGate(ctx, ask), []byte(`{"path":"sample.pdf"}`)); err == nil || !strings.Contains(err.Error(), "interactive") {
		t.Fatalf("headless ask=%v", err)
	}
	if _, err := NewReadPDFTool(root, nil, nil).Execute(ctx, []byte(`{"path":"sample.pdf"}`)); err == nil || !strings.Contains(err.Error(), "permission") {
		t.Fatalf("missing gate=%v", err)
	}
	other := pdfFixture(t)
	for _, n := range []string{"", "../sample.pdf", filepath.Join(other, "sample.pdf"), ".orca/attachments/a.pdf", ".git/a.pdf", ".deepseek-orca/doc.pdf", "sample.pdf:stream.pdf", "//host/share/a.pdf", "file://sample.pdf", "bad\n.pdf", "a.txt"} {
		if _, _, err := pdfSourcePath(root, n); err == nil {
			t.Errorf("accepted %q", n)
		}
	}
	if runtime.GOOS == "windows" {
		for _, n := range []string{"NUL.pdf", "CON .pdf", "COM1.report.pdf", "private. /x.pdf", "ORCA~1/a.pdf", `\\?\C:\private.pdf`} {
			if _, _, err := pdfSourcePath(root, n); err == nil {
				t.Errorf("accepted %q", n)
			}
		}
	}
	tool := &readPDFTool{root: root, gate: pdfAllow()}
	if data, rel, err := tool.readSource(ctx, name, false); err != nil || rel != "sample.pdf" || !bytes.Equal(data, SyntheticPagesPDF()) {
		t.Fatalf("local read: %s %v", rel, err)
	}
	link := filepath.Join(root, "linked.pdf")
	if err := os.Link(filepath.Join(other, "sample.pdf"), link); err != nil {
		t.Logf("hard links unavailable: %v", err)
	} else if _, _, err := tool.readSource(ctx, link, false); err == nil {
		t.Fatal("accepted hard link")
	}
	dir := filepath.Join(root, "linked")
	if runtime.GOOS == "windows" {
		target := filepath.Join(root, "target")
		if err := os.Mkdir(target, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(target, "sample.pdf"), SyntheticPagesPDF(), 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", "linked", "target")
		cmd.Dir = root
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("create test junction: %v: %s", err, output)
		}
	} else if err := os.Symlink(other, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sample.pdf")); err != nil {
		t.Fatalf("invalid link fixture: %v", err)
	}
	if _, _, err := tool.readSource(ctx, filepath.Join(dir, "sample.pdf"), false); err == nil {
		t.Fatal("accepted linked directory")
	}
	if _, _, err := (&readPDFTool{root: dir, gate: pdfAllow()}).readSource(ctx, "sample.pdf", false); err == nil {
		t.Fatal("accepted linked workspace")
	}
	if err := os.WriteFile(name, []byte("invalid PDF"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tool.readSource(ctx, name, false); err == nil || !strings.Contains(err.Error(), "header") {
		t.Fatalf("header: %v", err)
	}
	if err := os.Truncate(name, pdfSourceLimit+1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tool.readSource(ctx, name, false); err == nil || !strings.Contains(err.Error(), "25 MiB") {
		t.Fatalf("oversize: %v", err)
	}
}

func TestPDFPagesMissingDependenciesAndCancel(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	reader := NewReadPDFTool(pdfFixture(t), pdfAllow(), pdfVisionTool("", testutil.NewMock("none")))
	for _, mode := range []string{"text", "vision"} {
		raw := []byte(fmt.Sprintf(`{"path":"sample.pdf","mode":"%s"}`, mode))
		out, err := reader.Execute(context.Background(), raw)
		if out != "" || err == nil || !strings.Contains(err.Error(), "requires Poppler") || !utf8.ValidString(err.Error()) {
			t.Fatalf("dependency %s: %q %v", mode, out, err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := reader.Execute(ctx, raw); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel: %v", err)
		}
	}
}
