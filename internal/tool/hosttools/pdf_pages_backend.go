package hosttools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/proc"
)

type pdfOutput struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (w *pdfOutput) Write(p []byte) (int, error) {
	n := min(len(p), w.limit-w.buf.Len())
	w.buf.Write(p[:n])
	w.truncated = w.truncated || n < len(p)
	return len(p), nil
}

// Only fixed executable names and numeric page arguments cross the process
// boundary. Feed the bounded snapshot on stdin, never a path that can change.
func pdfCommand(ctx context.Context, exe string, args []string, doc []byte, limit int) ([]byte, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out := pdfOutput{limit: limit}
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = filepath.Dir(exe)
	cmd.Stdin = bytes.NewReader(doc)
	cmd.Stdout = &out
	cmd.WaitDelay = time.Second
	proc.HideWindow(cmd)
	proc.SetProcessGroupKill(cmd)
	cmd.Cancel = func() error { proc.KillTree(cmd); return nil }
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	if err != nil {
		return nil, false, err
	}
	return out.buf.Bytes(), out.truncated, nil
}

func pdfExecutable(names ...string) string {
	for _, name := range names {
		exe, err := exec.LookPath(name)
		if err != nil || !filepath.IsAbs(exe) {
			continue
		}
		if runtime.GOOS == "windows" {
			// Do not invoke shell shims or the Windows Store install alias.
			if !strings.EqualFold(filepath.Ext(exe), ".exe") || strings.EqualFold(filepath.Base(filepath.Dir(exe)), "WindowsApps") {
				continue
			}
		}
		return exe
	}
	return ""
}

const pdfPython = `
import io, sys
mode, page = sys.argv[1], int(sys.argv[2]) - 1
data = sys.stdin.buffer.read()
if mode == "text":
    try:
        from pypdf import PdfReader
    except ImportError:
        try:
            from PyPDF2 import PdfReader
        except ImportError:
            PdfReader = None
    if PdfReader is not None:
        doc = PdfReader(io.BytesIO(data))
        if not 0 <= page < len(doc.pages):
            sys.exit(4)
        text = doc.pages[page].extract_text() or ""
        sys.stdout.buffer.write(text[:24577].encode("utf-8", "replace"))
        sys.exit(0)
try:
    import pymupdf as pdf
except ImportError:
    sys.exit(3)
with pdf.open(stream=data, filetype="pdf") as doc:
    if not 0 <= page < len(doc):
        sys.exit(4)
    p = doc[page]
    if mode == "text":
        text = p.get_text() or ""
        sys.stdout.buffer.write(text[:24577].encode("utf-8", "replace"))
    else:
        scale = 1600.0 / max(p.rect.width, p.rect.height)
        pix = p.get_pixmap(matrix=pdf.Matrix(scale, scale), alpha=False)
        sys.stdout.buffer.write(pix.tobytes("png"))
`

func pdfPageCommand(ctx context.Context, doc []byte, page int, render bool) ([]byte, bool, error) {
	n := strconv.Itoa(page)
	mode, bin, deps, limit := "text", "pdftotext", "pypdf, PyPDF2 or PyMuPDF", pdfTextBudget
	args := []string{"-f", n, "-l", n, "-layout", "-enc", "UTF-8", "-", "-"}
	if render {
		mode, bin, deps, limit = "vision", "pdftoppm", "PyMuPDF", 10<<20
		args = []string{"-f", n, "-l", n, "-singlefile", "-scale-to", "1600", "-png", "-"}
	}
	exe := pdfExecutable(bin)
	python := exe == ""
	missing := fmt.Errorf("PDF %s unavailable: requires Poppler %s on PATH or Python with %s", mode, bin, deps)
	if python {
		if runtime.GOOS == "windows" {
			exe = pdfExecutable("python", "python3")
		} else {
			exe = pdfExecutable("python3", "python")
		}
		if exe == "" {
			return nil, false, missing
		}
		args = []string{"-I", "-B", "-c", pdfPython, mode, n}
	}
	output, truncated, err := pdfCommand(ctx, exe, args, doc, limit)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, false, err
		}
		var exit *exec.ExitError
		if python && errors.As(err, &exit) {
			switch exit.ExitCode() {
			case 3:
				return nil, false, missing
			case 4:
				return nil, false, fmt.Errorf("page is outside the PDF")
			}
		}
		return nil, false, fmt.Errorf("PDF %s failed; check page number, document validity and encryption", mode)
	}
	return output, truncated, nil
}

func pdfTextPage(ctx context.Context, doc []byte, page int) ([]byte, bool, error) {
	return pdfPageCommand(ctx, doc, page, false)
}

func pdfRenderPage(ctx context.Context, doc []byte, page int) ([]byte, error) {
	out, truncated, err := pdfPageCommand(ctx, doc, page, true)
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, fmt.Errorf("rendered page exceeds 10 MB")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(out))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 1601 || cfg.Height > 1601 {
		return nil, fmt.Errorf("renderer returned invalid or oversized PNG")
	}
	if _, err := png.Decode(bytes.NewReader(out)); err != nil {
		return nil, fmt.Errorf("renderer returned incomplete PNG")
	}
	return out, nil
}
