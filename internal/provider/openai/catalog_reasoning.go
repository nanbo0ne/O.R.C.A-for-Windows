package openai

import (
	"crypto/sha256"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
)

// CatalogReasoning is declared by the serving slot, not inferred from its name.
// A boolean true alone does not tell us which levels the server accepts.
type CatalogReasoning struct {
	Vision        *bool
	Efforts       []string
	Default       string
	Disabled      bool
	Aliases       map[string]string
	ContextWindow int
	Generation    int64
}

// CatalogCapabilities is the authenticated model-card representation. The
// gateway's "reasoning" object is used only in the absence of a relay policy.
type CatalogCapabilities struct {
	Vision   *bool             `json:"vision"`
	Status   string            `json:"reasoning_status"`
	Efforts  []string          `json:"reasoning_efforts"`
	Distinct []string          `json:"reasoning_distinct_efforts"`
	Default  string            `json:"default_effort"`
	Revision int64             `json:"reasoning_revision"`
	Aliases  map[string]string `json:"reasoning_aliases"`
}

func (c CatalogCapabilities) Resolve(r CatalogReasoning, id, weight string, generation int64, window int) CatalogReasoning {
	if c.Status != "" {
		// The relay rejects overrides for unknown/unconfirmed managed models.
		r = CatalogReasoning{Disabled: true}
		if c.Status == "confirmed" && c.Revision >= 0 {
			r = DeclaredReasoning(c.Efforts, c.Default)
			r.Aliases = c.Aliases
			r.Disabled = len(r.Efforts) == 0
		}
	}
	r = r.ForLens(id, weight, generation)
	r.Vision = c.Vision
	if id != "lens-main" || generation <= 0 {
		return r
	}
	r.Generation, r.ContextWindow = generation, window
	if c.Distinct != nil && c.Status == "confirmed" {
		// A distinct list can only narrow the authorized set. Never keep a
		// saved alias whose canonical target was removed by the current card.
		r.Efforts = slices.DeleteFunc(slices.Clone(r.Efforts), func(v string) bool { return !slices.Contains(c.Distinct, v) })
		for alias, target := range r.Aliases {
			if !slices.Contains(r.Efforts, target) {
				delete(r.Aliases, alias)
			}
		}
		if !slices.Contains(r.Efforts, r.Default) {
			r.Default = ""
		}
		r.Disabled = len(r.Efforts) == 0
	}
	return r
}

func (r *CatalogReasoning) UnmarshalJSON(raw []byte) error {
	*r = CatalogReasoning{}
	if string(raw) == "false" {
		r.Disabled = true
		return nil
	}
	var spec struct {
		Efforts   []string
		Default   string
		Supported *bool
	}
	if json.Unmarshal(raw, &spec) != nil {
		return nil // Unknown metadata must not hide an otherwise usable model.
	}
	if spec.Supported != nil && !*spec.Supported {
		r.Disabled = true
		return nil
	}
	*r = DeclaredReasoning(spec.Efforts, spec.Default)
	return nil
}

func DeclaredReasoning(levels []string, defaultLevel string) CatalogReasoning {
	r := CatalogReasoning{}
	for _, v := range levels {
		switch v {
		case "none", "minimal", "low", "medium", "high", "xhigh", "max":
			if !slices.Contains(r.Efforts, v) {
				r.Efforts = append(r.Efforts, v)
			}
		}
	}
	if slices.Contains(r.Efforts, defaultLevel) {
		r.Default = defaultLevel
	}
	return r
}

// Canonical returns the effective level of a previously saved selection.
// Missing or removed settings are validated separately by the caller.
func (r CatalogReasoning) Canonical(level string) string {
	if v := r.Aliases[level]; v != "" {
		return v
	}
	return level
}

func (r CatalogReasoning) browserEffort(selected string, steps int) string {
	if r.Disabled {
		return ""
	}
	current := r.Canonical(selected)
	if !slices.Contains(r.Efforts, current) {
		current = r.Canonical(r.Default)
	}
	if current == "" || !slices.Contains(r.Efforts, current) {
		return ""
	}
	order := []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
	for i := slices.Index(order, current) - 1; i >= 0 && steps > 0; i-- {
		if slices.Contains(r.Efforts, order[i]) && r.Canonical(order[i]) == order[i] {
			current = order[i]
			steps--
		}
	}
	return current
}

// Lens templates can accept fewer distinct levels than the public API.
// The older catalog only exposes the accepted spellings. Restrict its fallback
// to exact cards on a versioned slot; never match a family or grant a level.
func (r CatalogReasoning) ForLens(id, weight string, generation int64) CatalogReasoning {
	aliases := r.Aliases
	r.Aliases = nil
	if id != "lens-main" || generation <= 0 || r.Disabled || len(r.Efforts) == 0 {
		return r
	}
	r.Generation = generation
	drop := ""
	if aliases == nil {
		switch weight {
		case "Qwen4-35B-A3B-uncensored-Q5_K_M-engram_Q8":
			aliases = map[string]string{"medium": "high", "max": "xhigh"}
		case "Chimera-v1.1-Q5_K_M":
			// Template c3cf9e34 rejects high, even though the old card lists it.
			drop = "high"
			aliases = map[string]string{"max": "xhigh"}
		case "Qwen3.8-Flash-Next-IQ3_S", "Qwen3.8-Flash-Next-GSQ-RCO-abliterated-IQ3_S-00001-of-00002":
			aliases = map[string]string{"high": "xhigh", "max": "xhigh"}
		default:
			return r
		}
	}
	out := CatalogReasoning{Aliases: make(map[string]string), ContextWindow: r.ContextWindow, Generation: r.Generation}
	for _, level := range r.Efforts {
		if level == drop {
			continue
		}
		if target := aliases[level]; target != "" && level != target && level != "none" && target != "none" {
			if target != drop && aliases[target] == "" && slices.Contains(r.Efforts, target) {
				out.Aliases[level] = target
			}
			continue
		}
		out.Efforts = append(out.Efforts, level)
	}
	if def := out.Canonical(r.Default); slices.Contains(out.Efforts, def) {
		out.Default = def
	}
	out.Disabled = len(out.Efforts) == 0
	return out
}

type catalogSnapshot struct {
	owner  [32]byte
	models map[string]CatalogReasoning
}

var liveReasoning = struct {
	sync.RWMutex
	byProvider map[string]catalogSnapshot
}{byProvider: make(map[string]catalogSnapshot)}

func reasoningOwner(base, key string) [32]byte {
	return sha256.Sum256([]byte(strings.TrimRight(base, "/") + "\x00" + key))
}

// Replace the whole catalog, including negative declarations. A changed key,
// URL or removed model can never inherit the previous slot's capabilities.
func PublishReasoning(name, base, key string, models map[string]CatalogReasoning) {
	liveReasoning.Lock()
	defer liveReasoning.Unlock()
	if models == nil {
		delete(liveReasoning.byProvider, name)
		return
	}
	frozen := make(map[string]CatalogReasoning, len(models))
	for id, spec := range models {
		spec.Efforts = slices.Clone(spec.Efforts)
		spec.Aliases = maps.Clone(spec.Aliases)
		spec.Vision = cloneVision(spec.Vision)
		frozen[id] = spec
	}
	liveReasoning.byProvider[name] = catalogSnapshot{reasoningOwner(base, key), frozen}
}

func cloneVision(v *bool) *bool {
	if v == nil {
		return nil
	}
	return boolPtr(*v)
}

func LiveReasoning(name, base, key, model string) CatalogReasoning {
	liveReasoning.RLock()
	defer liveReasoning.RUnlock()
	if snapshot, ok := liveReasoning.byProvider[name]; ok && snapshot.owner == reasoningOwner(base, key) {
		spec := snapshot.models[model]
		spec.Vision = cloneVision(spec.Vision)
		spec.Efforts = slices.Clone(spec.Efforts)
		spec.Aliases = maps.Clone(spec.Aliases)
		return spec
	}
	return CatalogReasoning{}
}
