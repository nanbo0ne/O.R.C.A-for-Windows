package permission

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

type imageRoute struct {
	Model        string `json:"destination_model"`
	EndpointID   string `json:"destination_endpoint_id,omitempty"`
	FallbackFrom string `json:"fallback_from,omitempty"`
}

var errImageDestination = errors.New("missing or ambiguous image destination")

// Legacy task attachments use path for the model, not a filename. The host
// resolver also supplies destination_model. Never pick one over the other.
func imageSendSubject(args json.RawMessage) (string, error) {
	if !utf8.Valid(args) || !json.Valid(args) {
		return "", errImageDestination
	}
	d := json.NewDecoder(bytes.NewReader(args))
	if start, _ := d.Token(); start != json.Delim('{') {
		return "", errImageDestination
	}
	var route imageRoute
	seen := make(map[string]bool)
	for d.More() {
		key, _ := d.Token()
		name, ok := key.(string)
		if !ok || seen[name] {
			return "", errImageDestination
		}
		seen[name] = true
		if name == "images" {
			var ignored json.RawMessage
			if d.Decode(&ignored) != nil {
				return "", errImageDestination
			}
			continue
		}
		field, err := d.Token()
		value, ok := field.(string)
		if err != nil || !ok || strings.TrimSpace(value) != value ||
			strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return "", errImageDestination
		}
		switch name {
		case "path", "destination_model":
			if value == "" || (route.Model != "" && route.Model != value) {
				return "", errImageDestination
			}
			route.Model = value
		case "fallback_from":
			route.FallbackFrom = value
		case "destination_endpoint_id", "endpoint_id", "destination_endpoint", "endpoint":
			// Prefer the host's frozen endpoint ID. An older URL, if
			// provided, must never be copied into the approval subject.
			if value != "" && !strings.HasSuffix(name, "_id") && !strings.HasPrefix(value, "sha256:") {
				sum := sha256.Sum256([]byte(value))
				value = "sha256:" + hex.EncodeToString(sum[:])
			}
			if route.EndpointID != "" && route.EndpointID != value {
				return "", errImageDestination
			}
			route.EndpointID = value
		default:
			return "", errImageDestination
		}
	}
	if !route.valid() {
		return "", errImageDestination
	}
	if route.EndpointID == "" && route.FallbackFrom == "" {
		return route.Model, nil
	}
	return scopeJSON(route), nil
}

func (r imageRoute) valid() bool {
	if !validImageModel(r.Model) || (r.FallbackFrom != "" && !validImageModel(r.FallbackFrom)) {
		return false
	}
	if r.EndpointID == "" {
		return true
	}
	digest, ok := strings.CutPrefix(r.EndpointID, "sha256:")
	if !ok || len(digest) != 2*sha256.Size {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

func validImageModel(model string) bool {
	return model != "" && strings.TrimSpace(model) == model && strings.IndexFunc(model, unicode.IsControl) < 0 &&
		!strings.HasPrefix(model, "{") && !strings.Contains(model, "://") && !strings.HasPrefix(strings.ToLower(model), "data:")
}

func (p Policy) decideImageSend(subject string) (Decision, DecisionSource) {
	model := subject
	if strings.HasPrefix(subject, "{") {
		var route imageRoute
		if json.Unmarshal([]byte(subject), &route) != nil || !route.valid() || scopeJSON(route) != subject {
			return Deny, DecisionDenyRule
		}
		model = route.Model
	}
	switch {
	case !validImageModel(model), matchAny(p.Deny, "image_send", model), matchAny(p.Deny, "image_send", subject):
		return Deny, DecisionDenyRule
	case matchAny(p.Ask, "image_send", model), matchAny(p.Ask, "image_send", subject):
		return Ask, DecisionAskRule
	default:
		// Never honor old tool-wide or model-only persisted grants. Automatic
		// mode still reviews each send; interactive mode asks on every call.
		return p.Mode, DecisionFallback
	}
}
