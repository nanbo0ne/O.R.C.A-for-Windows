package boot

import (
	"fmt"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/billing"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/modelmeta"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider/openai"
)

// mediaImageTool deliberately leaves ordinary attachments and task.WithVision
// alone. The selected chat model is not necessarily cfg.DefaultModel.
func mediaImageTool(cfg *config.Config, task *agent.TaskTool) *agent.ViewImageTool {
	if cfg == nil || task == nil {
		return agent.NewViewImageTool(nil)
	}
	store := modelmeta.Load("")
	return agent.NewViewImageTool(task).WithMediaRoute(func(base string) (agent.MediaRoute, error) {
		return resolveMediaRoute(cfg, store, base)
	})
}

func resolveMediaRoute(cfg *config.Config, store *modelmeta.Store, base string) (agent.MediaRoute, error) {
	current, ok := cfg.ResolveModel(base)
	name, _, qualified := strings.Cut(base, "/")
	if !ok || (qualified && current.Name != name) || !config.IsLikelyChatModel(current.Model) {
		return agent.MediaRoute{}, fmt.Errorf("cannot identify the current chat model; no image sent")
	}
	if role := strings.TrimSpace(cfg.Agent.SubagentModels[config.VisionSubagentRole]); role != "" {
		target, ok := exactMediaTarget(cfg, role)
		if !ok || !target.Configured() {
			return agent.MediaRoute{}, fmt.Errorf("vision role must name an available provider/model; no image sent")
		}
		route := mediaTargetRoute(target, store)
		if route.Capability == modelmeta.CapabilityUnsupported {
			return agent.MediaRoute{}, fmt.Errorf("configured vision role %q is text-only; no image sent", route.Model)
		}
		if route.Capability != modelmeta.CapabilitySupported && target.Name != current.Name {
			return agent.MediaRoute{}, fmt.Errorf("vision support for %q is unconfirmed; no image sent to another provider", route.Model)
		}
		return route, nil
	}

	route := mediaTargetRoute(current, store)
	// Unknown is not a reason to export to a different model. Keep the same
	// single attempt permitted for the active chat model, with host approval.
	if route.Capability != modelmeta.CapabilityUnsupported {
		return route, nil
	}
	// An installed preset, even an official one, is not the user's choice to
	// export a local or third-party model's images to that provider.
	fallback, ok := exactMediaTarget(cfg, cfg.ResolveVisionModelRef())
	if !ok || fallback.Name != current.Name || fallback.BaseURL != current.BaseURL ||
		fallback.Kind != "openai" || !fallback.Configured() ||
		billing.OfficialDeepSeekModel(fallback.Name, fallback.BaseURL, fallback.Model) != config.OfficialDeepSeekFlashModel {
		return agent.MediaRoute{}, fmt.Errorf("current model %q is text-only and has no verified same-provider vision fallback; select a vision model or specify the vision role explicitly; no image sent", route.Model)
	}
	next := mediaTargetRoute(fallback, store)
	if next.Capability != modelmeta.CapabilitySupported {
		return agent.MediaRoute{}, fmt.Errorf("vision fallback is not confirmed; no image sent")
	}
	next.FallbackFrom = route.Model
	return next, nil
}

// ResolveModel can retarget historical provider aliases or interpret a missing
// qualified ref as a bare model ID on another provider. Neither is an explicit
// image destination. Allow only the verified same-provider Flash aliases.
func exactMediaTarget(cfg *config.Config, ref string) (*config.ProviderEntry, bool) {
	name, model, qualified := strings.Cut(ref, "/")
	if !qualified || name == "" || model == "" {
		return nil, false
	}
	entry, ok := cfg.ResolveModel(ref)
	if !ok || entry.Name != name || !config.IsLikelyChatModel(entry.Model) {
		return nil, false
	}
	if model != entry.Model && !(config.IsDeepSeekV41OfficialProvider(entry) &&
		entry.Model == config.OfficialDeepSeekFlashModel &&
		billing.OfficialDeepSeekModel(name, entry.BaseURL, model) == entry.Model) {
		return nil, false
	}
	return entry, true
}

func mediaTargetRoute(entry *config.ProviderEntry, store *modelmeta.Store) agent.MediaRoute {
	meta := modelmeta.Resolve(entry, store)
	route := agent.MediaRoute{Model: meta.ModelRef, Endpoint: strings.TrimSpace(entry.BaseURL), Capability: meta.Vision}
	if entry.Model == "lens-main" {
		// Boot can see the live slot generation, but the desktop's live vision
		// bit is not part of LiveReasoning. A prior slot's cache is not proof.
		route.Generation = openai.LiveReasoning(entry.Name, entry.BaseURL, entry.APIKey(), entry.Model).Generation
		if route.Generation > 0 {
			route.Capability = modelmeta.CapabilityUnknown
		}
	}
	return route
}
