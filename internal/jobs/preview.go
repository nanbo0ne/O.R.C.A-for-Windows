package jobs

import (
	"encoding/json"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/monitor"
)

const previewLimit = 16 << 10

// Filter before displaying, without advancing Output's cursor. A partial JSON
// object cannot safely be treated as a shell log. Escape expansion during JSON
// filtering can itself exceed the byte limit, so also cap the final text.
func previewText(raw string) (string, bool) {
	partial := len(raw) > previewLimit
	if partial {
		raw = string(validEnd([]byte(raw[:previewLimit])))
	}
	if json.Valid([]byte(raw)) {
		out, changed := monitor.Text(raw)
		return capPreview(out, changed || partial)
	}
	var out strings.Builder
	for i, line := range strings.Split(raw, "\n") {
		if i != 0 {
			out.WriteByte('\n')
		}
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "{") && !json.Valid([]byte(trim)) {
			// The remainder may contain multi-line credential values.
			out.WriteString("[incomplete JSON omitted]")
			partial = true
			break
		}
		clean, changed := monitor.Text(line)
		partial = partial || changed
		out.WriteString(clean)
		if out.Len() > previewLimit {
			break
		}
	}
	return capPreview(out.String(), partial)
}

func capPreview(out string, partial bool) (string, bool) {
	if len(out) <= previewLimit {
		return out, partial
	}
	return string(validEnd([]byte(out[:previewLimit]))), true
}
