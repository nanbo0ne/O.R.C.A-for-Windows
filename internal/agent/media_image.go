package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/nilutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
	_ "golang.org/x/image/webp"
)

const (
	mediaImageLimit  = 10 << 20
	mediaTotalLimit  = 20 << 20
	mediaPromptLimit = 4096
)

var _ tool.Tool = (*ViewImageTool)(nil)

// ViewImageTool uses the host's task routing and image approvals, never the
// parent's transcript, tool set, or a model-selected destination.
type ViewImageTool struct {
	task  *TaskTool
	route func(string) (MediaRoute, error)
}

// NewViewImageTool takes a fully configured task tool. Its configuration, like
// TaskTool's, must be frozen by the host before publication in a registry.
func NewViewImageTool(task *TaskTool) *ViewImageTool { return &ViewImageTool{task: task} }

func (*ViewImageTool) Name() string   { return "view_image" }
func (*ViewImageTool) ReadOnly() bool { return false }
func (*ViewImageTool) Description() string {
	return "Inspect one current-turn image attachment or workspace image. A separate, tool-free vision subtask receives only the approved image and question. Returns its analysis, not image bytes. Requires host read and selected-model image-send approval."
}
func (*ViewImageTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path"],"properties":{
"path":{"type":"string","minLength":1,"description":"Current attachment name, snapshot path, or local workspace image path."},
"prompt":{"type":"string","maxLength":4096,"description":"Optional focused question for the vision subtask. Do not include secrets or unrelated conversation."}}}`)
}

func (v *ViewImageTool) profile() (MediaRoute, *event.Profile, error) {
	if v == nil || v.task == nil {
		return MediaRoute{}, nil, fmt.Errorf("vision subtask unavailable: no host task configured")
	}
	t := v.task
	if t.visionMode == "off" {
		return MediaRoute{}, nil, fmt.Errorf("vision is disabled in Settings")
	}
	var route MediaRoute
	if v.route != nil {
		var err error
		route, err = v.route(t.baseModel)
		if err != nil {
			return MediaRoute{}, nil, err
		}
	} else {
		route = taskMediaRoute(t)
	}
	model := route.Model
	if model == "" || route.Capability == "unsupported" {
		return MediaRoute{}, nil, fmt.Errorf("no usable vision model; select a model that accepts image inputs")
	}
	if t.resolveProvider == nil && model != t.baseModel {
		return MediaRoute{}, nil, fmt.Errorf("vision model %q requires a host provider resolver", model)
	}
	identity, effort := t.effectiveIdentity(model, t.subagentEffort)
	if identity == "" {
		return MediaRoute{}, nil, fmt.Errorf("vision model has no destination identity")
	}
	if v.route != nil && (identity != model || route.Endpoint == "" || t.subagentEndpoint(model, t.subagentEffort) != route.Endpoint) {
		return MediaRoute{}, nil, fmt.Errorf("vision destination does not match the host model or endpoint; no image sent")
	}
	return route, &event.Profile{Model: identity, Effort: effort}, nil
}

func (v *ViewImageTool) ResolveProfile(json.RawMessage) *event.Profile {
	_, p, _ := v.profile()
	return p
}

// DecodeMediaArgs decodes a flat media tool object into field pointers. The
// permission subject is case sensitive, unlike encoding/json struct fields;
// ambiguous paths or mode selections must never survive approval.
func DecodeMediaArgs(raw json.RawMessage, fields map[string]any) error {
	if len(raw) > 32<<10 || !json.Valid(raw) {
		return fmt.Errorf("expected one media input object up to 32 KiB")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if start, _ := d.Token(); start != json.Delim('{') {
		return fmt.Errorf("media input must be an object")
	}
	seen := make(map[string]bool)
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || seen[name] || fields[name] == nil {
			return fmt.Errorf("unknown or duplicate media field")
		}
		seen[name] = true
		var value json.RawMessage
		if d.Decode(&value) != nil || string(value) == "null" || json.Unmarshal(value, fields[name]) != nil {
			return fmt.Errorf("invalid value for media field %q", name)
		}
	}
	return nil
}

func (v *ViewImageTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	var path, prompt string
	if err := DecodeMediaArgs(args, map[string]any{"path": &path, "prompt": &prompt}); err != nil {
		return "", err
	}
	if path == "" || strings.TrimSpace(path) != path || strings.ContainsAny(path, "\x00\r\n") || strings.HasPrefix(strings.ToLower(path), "data:") || strings.Contains(path, "://") {
		return "", fmt.Errorf("a local image path or attachment name is required")
	}
	return v.inspect(ctx, []string{path}, nil, prompt)
}

// InspectPDFPages is only for host-rendered PNGs from an already authorized
// document. The resolver still validates, budgets, approves and snapshots each
// page. The derived names are scoped to this call, never the parent turn.
func (v *ViewImageTool) InspectPDFPages(ctx context.Context, source string, pages []int, pngs [][]byte, prompt string) (string, error) {
	if resolve, _ := ctx.Value(taskImageResolverKey{}).(TaskImageResolver); resolve == nil {
		return "", fmt.Errorf("PDF vision requires a turn-scoped task image resolver with read and image_send approval")
	}
	if len(pages) == 0 || len(pages) > 8 || len(pages) != len(pngs) {
		return "", fmt.Errorf("expected 1 to 8 rendered pages")
	}
	names := make([]string, len(pages))
	images := make([]provider.ImageContent, len(pages))
	total := 0
	for i, page := range pages {
		raw := pngs[i]
		total += len(raw)
		if page < 1 || len(raw) == 0 || len(raw) > mediaImageLimit || total > mediaTotalLimit {
			return "", fmt.Errorf("invalid PDF page or images exceed the 10 MB image / 20 MB total budget")
		}
		names[i] = fmt.Sprintf("%s.page-%d.png", source, page)
		images[i] = provider.ImageContent{Path: names[i], Name: names[i], MediaType: "image/png", Size: int64(len(raw)), Data: base64.StdEncoding.EncodeToString(raw)}
	}
	return v.inspect(WithTurnImages(ctx, images), names, images, fmt.Sprintf("Document pages in image order: %v. Label observations by page number. %s", pages, prompt))
}

func (v *ViewImageTool) inspect(ctx context.Context, names []string, rendered []provider.ImageContent, prompt string) (string, error) {
	if _, lifetime := ParentTurn(ctx); lifetime != nil {
		if err := lifetime.Err(); err != nil {
			return "", err
		}
		// A detached caller can retain context values beyond their turn.
		call, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(lifetime, cancel)
		defer stop()
		ctx = call
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(prompt) > mediaPromptLimit {
		return "", fmt.Errorf("vision question exceeds 4096 bytes")
	}
	route, profile, err := v.profile()
	if err != nil {
		return "", err
	}
	t := *v.task
	if resolve, _ := ctx.Value(taskImageResolverKey{}).(TaskImageResolver); resolve == nil && nilutil.IsNil(t.gate) {
		return "", fmt.Errorf("image approval requires a host resolver or an attachment permission gate")
	}
	prov, pricing, _, err := t.resolveSubSessionRuntime(route.Model, t.subagentEffort)
	if err != nil {
		return "", fmt.Errorf("cannot resolve vision model %q: %w", profile.Model, err)
	}
	if nilutil.IsNil(prov) {
		return "", fmt.Errorf("no provider available for vision model %q", profile.Model)
	}
	if name, _, ok := strings.Cut(route.Model, "/"); v.route != nil && (!ok || name != prov.Name()) {
		return "", fmt.Errorf("vision provider does not match the selected destination; no image sent")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Pin the identity resolved for this effort before approval. selectImages
	// normally asks the task identity resolver with an empty effort.
	t.identityProfile = func(string, string) (string, string) { return profile.Model, profile.Effort }
	approval := withMediaDestination(ctx, profile.Model, route.Endpoint, route.FallbackFrom)
	images, err := t.selectImages(approval, names, route.Model)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(images) != len(names) {
		return "", fmt.Errorf("host did not authorize all requested images")
	}
	total := 0
	for i, img := range images {
		if img.Path == "" || img.Data == "" || len(img.Data) > base64.StdEncoding.EncodedLen(mediaImageLimit) || img.Size > mediaImageLimit {
			return "", fmt.Errorf("missing image data or image exceeds 10 MB")
		}
		raw, err := base64.StdEncoding.DecodeString(img.Data)
		if err != nil || len(raw) == 0 || len(raw) > mediaImageLimit || (img.Size != 0 && img.Size != int64(len(raw))) {
			return "", fmt.Errorf("invalid or oversized authorized image")
		}
		// Both supported wire adapters silently omit an image with no MIME.
		cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
		if err != nil || (format != "jpeg" && format != "png" && format != "gif" && format != "webp") ||
			img.MediaType != "image/"+format || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > (32<<20)/cfg.Height {
			return "", fmt.Errorf("invalid image type, header or dimensions returned by host")
		}
		total += len(raw)
		if total > mediaTotalLimit {
			return "", fmt.Errorf("images exceed 20 MB total budget")
		}
		if rendered != nil && (img.Data != rendered[i].Data || img.MediaType != "image/png") {
			return "", fmt.Errorf("approved page differs from the rendered PDF page")
		}
	}
	result, err := v.runMediaVision(ctx, prov, pricing, route, profile, images, strings.TrimSpace(prompt))
	if route.FallbackFrom != "" {
		reason := fmt.Sprintf("Text-only model %q; vision fallback: %q.", route.FallbackFrom, profile.Model)
		if err != nil {
			return "", fmt.Errorf("%s %w", reason, err)
		}
		result = reason + "\n" + result
	}
	return result, err
}
