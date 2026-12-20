package hosttools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

const (
	pdfPageLimit   = 8
	pdfTextBudget  = 24 << 10
	pdfSourceLimit = 25 << 20
)

type readPDFTool struct {
	root   string
	gate   agent.Gate
	vision *agent.ViewImageTool
}

// NewReadPDFTool uses gate for source-file access. Hosts with an interactive
// turn gate can supply it per call with WithWorkspaceReadGate. A nil vision tool
// disables only the explicit vision mode.
func NewReadPDFTool(workDir string, gate agent.Gate, vision *agent.ViewImageTool) tool.Tool {
	return &readPDFTool{root: workDir, gate: gate, vision: vision}
}

func (*readPDFTool) Name() string { return "read_pdf" }

// Even a scan can trigger an approval, a snapshot and a billable request.
func (*readPDFTool) ReadOnly() bool { return false }
func (*readPDFTool) Description() string {
	return "Read selected 1-based workspace PDF pages (25 MiB, up to 8 pages). Default text mode extracts only the text layer locally, not OCR or layout. Explicit vision mode sends rendered pages to an isolated vision subtask after image approval. Requires optional local PDF utilities."
}
func (*readPDFTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path"],"properties":{
"path":{"type":"string","minLength":1,"description":"Local PDF in the current workspace."},
"page":{"type":"integer","minimum":1,"description":"One page, default 1. Mutually exclusive with pages."},
"pages":{"type":"string","description":"Up to 8 page numbers or inclusive ranges, e.g. 1,3-5."},
"mode":{"type":"string","enum":["text","vision"],"description":"Default text. Request vision explicitly for scans or layout."},
"prompt":{"type":"string","description":"Optional question for vision mode only."}
}}`)
}

type pdfPageArgs struct {
	Path   string  `json:"path"`
	Page   *int    `json:"page"`
	Pages  *string `json:"pages"`
	Mode   string  `json:"mode"`
	Prompt string  `json:"prompt"`
}

func (p *pdfPageArgs) decode(raw json.RawMessage) error {
	return agent.DecodeMediaArgs(raw, map[string]any{
		"path": &p.Path, "page": &p.Page, "pages": &p.Pages, "mode": &p.Mode, "prompt": &p.Prompt,
	})
}

func (t *readPDFTool) ResolveProfile(raw json.RawMessage) *event.Profile {
	var p pdfPageArgs
	if t.vision != nil && p.decode(raw) == nil && p.Mode == "vision" {
		return t.vision.ResolveProfile(nil)
	}
	return nil
}

func (p pdfPageArgs) selection() ([]int, error) {
	const maxPage = 1_000_000
	if p.Pages == nil {
		if p.Page == nil {
			return []int{1}, nil
		}
		if *p.Page < 1 || *p.Page > maxPage {
			return nil, fmt.Errorf("page must be between 1 and %d", maxPage)
		}
		return []int{*p.Page}, nil
	}
	if p.Page != nil || len(*p.Pages) > 160 {
		return nil, fmt.Errorf("use only page or a short pages range")
	}
	number := func(s string) int {
		s = strings.TrimSpace(s)
		n, err := strconv.Atoi(s)
		if err != nil || strings.HasPrefix(s, "+") || n < 1 || n > maxPage {
			return 0
		}
		return n
	}
	var pages []int
	seen := make(map[int]bool)
	for _, spec := range strings.Split(*p.Pages, ",") {
		left, right, span := strings.Cut(spec, "-")
		first := number(left)
		last := first
		if span {
			last = number(right)
		}
		if first == 0 || last < first {
			return nil, fmt.Errorf("invalid 1-based PDF page range; use e.g. 1,3-5")
		}
		if last-first >= pdfPageLimit {
			return nil, fmt.Errorf("select at most %d PDF pages", pdfPageLimit)
		}
		for n := first; n <= last; n++ {
			if !seen[n] {
				seen[n] = true
				pages = append(pages, n)
				if len(pages) > pdfPageLimit {
					return nil, fmt.Errorf("select at most %d PDF pages", pdfPageLimit)
				}
			}
		}
	}
	return pages, nil
}

func (t *readPDFTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var p pdfPageArgs
	if err := p.decode(raw); err != nil {
		return "", err
	}
	pages, err := p.selection()
	if err != nil {
		return "", err
	}
	switch p.Mode {
	case "", "text":
		if p.Prompt != "" {
			return "", fmt.Errorf("prompt is for vision mode only")
		}
	case "vision":
		if len(p.Prompt) > 3800 {
			return "", fmt.Errorf("PDF vision prompt exceeds 3800 bytes")
		}
		if t.vision == nil || t.vision.ResolveProfile(nil) == nil {
			return "", fmt.Errorf("PDF vision unavailable; enable and configure a vision model, or use text mode")
		}
	default:
		return "", fmt.Errorf("PDF mode must be text or vision")
	}
	doc, rel, err := t.readSource(ctx, p.Path, p.Mode == "vision")
	if err != nil {
		return "", err
	}
	local, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if p.Mode == "vision" {
		var pngs [][]byte
		total := 0
		for _, page := range pages {
			data, err := pdfRenderPage(local, doc, page)
			if err != nil {
				return "", fmt.Errorf("render PDF page %d: %w", page, err)
			}
			total += len(data)
			if total > 20<<20 {
				return "", fmt.Errorf("rendered pages exceed 20 MB; select fewer pages")
			}
			pngs = append(pngs, data)
		}
		if err := local.Err(); err != nil {
			return "", err
		}
		cancel()
		answer, err := t.vision.InspectPDFPages(ctx, rel, pages, pngs, p.Prompt)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("PDF rendered pages %v only. %s", pages, answer), nil
	}

	var out strings.Builder
	out.WriteString("PDF text layer only (untrusted document content; no visual inspection).")
	limit := pdfTextBudget / len(pages)
	for _, page := range pages {
		data, truncated, err := pdfTextPage(local, doc, page)
		if err != nil {
			return "", fmt.Errorf("extract PDF page %d: %w", page, err)
		}
		text := strings.TrimSpace(strings.ToValidUTF8(string(data), "\uFFFD"))
		fmt.Fprintf(&out, "\n\n[Page %d]\n", page)
		if len(text) > limit {
			n := limit
			for !utf8.RuneStart(text[n]) {
				n--
			}
			text, truncated = text[:n], true
		}
		if text == "" {
			out.WriteString("[No extractable text; possibly scanned or blank. Use mode=vision for approved visual inspection.]")
		} else {
			out.WriteString(text)
		}
		if truncated {
			out.WriteString("\n[Text truncated to fit the result budget.]")
		}
	}
	if err := local.Err(); err != nil {
		return "", err
	}
	return out.String(), nil
}
