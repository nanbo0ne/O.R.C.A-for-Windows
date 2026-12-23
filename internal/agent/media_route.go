package agent

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
)

// MediaRoute is the host's decision for one vision subtask. Model must be the
// canonical provider/model accepted by the task's own runtime resolver.
type MediaRoute struct {
	Model, Endpoint string
	Capability      string
	Generation      int64
	FallbackFrom    string
}

// Retain the exact approval destination without carrying a raw URL (which
// may contain credentials) in the pending image queue.
type mediaRouteFingerprint struct {
	model, capability, fallbackFrom, effort string
	endpoint                                [sha256.Size]byte
	generation                              int64
}

func (r MediaRoute) fingerprint(effort string) mediaRouteFingerprint {
	return mediaRouteFingerprint{
		model: r.Model, capability: r.Capability, fallbackFrom: r.FallbackFrom, effort: effort,
		endpoint: sha256.Sum256([]byte(r.Endpoint)), generation: r.Generation,
	}
}

// WithMediaRoute restricts only this view_image/read_pdf pair. In particular it
// never changes the task's permissive attachment policy.
func (v *ViewImageTool) WithMediaRoute(resolve func(baseModel string) (MediaRoute, error)) *ViewImageTool {
	routed := *v
	routed.route = resolve
	return &routed
}

// Hosts without a catalog can supply a verified same-provider fallback through
// TaskTool. An unknown capability must never trigger a provider switch.
func taskMediaRoute(t *TaskTool) MediaRoute {
	status := func(model string) string {
		if model != "" && t.visionCapability != nil {
			return t.visionCapability(model)
		}
		return "unknown"
	}
	model := t.visionModel
	if model == "" {
		model = t.baseModel
	}
	route := MediaRoute{Model: model, Capability: status(model)}
	if t.visionModel == "" && route.Capability == "unsupported" && t.visionFallback != "" {
		from, _, qualified := strings.Cut(model, "/")
		to, _, target := strings.Cut(t.visionFallback, "/")
		if qualified && target && from == to && from != "" && status(t.visionFallback) == "supported" {
			route = MediaRoute{Model: t.visionFallback, Capability: "supported", FallbackFrom: model}
		}
	}
	if route.Capability != "supported" && (route.Model != t.baseModel || t.visionMode != "on") {
		return MediaRoute{}
	}
	route.Endpoint = t.subagentEndpoint(route.Model, t.subagentEffort)
	return route
}

type mediaDestinationKey struct{}

type mediaDestination struct {
	model, endpointID, fallbackFrom string
}

// MediaImageDestination supplies the task image resolver with the frozen
// destination for image_send. Never include a raw, possibly credential-bearing
// URL in an approval, tool argument or log. Empty model means a non-media call.
func MediaImageDestination(ctx context.Context) (model, endpointID, fallbackFrom string) {
	dest, _ := ctx.Value(mediaDestinationKey{}).(mediaDestination)
	return dest.model, dest.endpointID, dest.fallbackFrom
}

func withMediaDestination(ctx context.Context, model, endpoint, fallbackFrom string) context.Context {
	dest := mediaDestination{model: model, fallbackFrom: fallbackFrom}
	if endpoint != "" {
		dest.endpointID = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(endpoint)))
	}
	return context.WithValue(ctx, mediaDestinationKey{}, dest)
}
