package boot

import (
	"slices"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/permission"
)

func TestHistoryReadPermissionCompatibility(t *testing.T) {
	const broker, history = "conversation_read", "conversation_history_read"
	p := permission.New("ask", []string{broker}, []string{broker}, []string{broker + "(private*)"})
	inheritHistoryReadRestrictions(&p)
	for _, name := range []string{broker, history} {
		if p.DecideSubject(name, true, "private#1") != permission.Deny || p.DecideSubject(name, true, "other") != permission.Ask {
			t.Errorf("lost legacy deny/ask for %s", name)
		}
	}
	if len(p.Allow) != 1 || p.Allow[0].Tool != broker {
		t.Fatal("legacy grant was expanded")
	}
	p = permission.New("ask", nil, nil, []string{history})
	inheritHistoryReadRestrictions(&p)
	if p.Decide(broker, true, nil) != permission.Allow || p.Decide(history, true, nil) != permission.Deny {
		t.Fatal("new history rules must not change broker policy")
	}
	p = permission.New("ask", []string{history}, nil, []string{broker})
	inheritHistoryReadRestrictions(&p)
	if p.Decide(history, true, nil) != permission.Deny || p.Decide("conversation_search", true, nil) != permission.Allow {
		t.Fatal("legacy deny must take precedence and stay scoped to the reader")
	}
}

func TestConversationHistoryRouting(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		settings := config.DefaultToolLibrarySettings()
		settings.ConversationSearchEnabled = enabled
		settings.REPLRuntimeEnabled = false
		for _, text := range []string{
			config.BuildActiveToolRoutingPolicy(settings),
			config.BuildWorkToolRoutingPolicy(settings),
			config.BuildBashHostToolSteer(settings),
		} {
			for _, name := range []string{"conversation_search", "conversation_history_read"} {
				if strings.Contains(text, name) != enabled {
					t.Errorf("routing for %s disagrees with the feature switch", name)
				}
			}
			if strings.Contains(text, "conversation_read") || strings.Contains(text, "python_repl_exec") {
				t.Fatal("routing advertised the wrong reader or a disabled runtime")
			}
		}
	}
	cfg := config.Default()
	if rendered := config.RenderTOML(cfg); !strings.Contains(rendered, "conversation_search/conversation_history_read") || strings.Contains(rendered, "conversation_search/conversation_read") {
		t.Fatal("rendered tool library documents the wrong history reader")
	}
	cfg.ToolLibrary.ConversationSearchEnabled = false
	cfg.Tools.Enabled = []string{"conversation_search", "conversation_history_read"}
	before := slices.Clone(cfg.Tools.Enabled)
	if search, read := enabledHistoryTools(cfg); search || read || !slices.Equal(before, cfg.Tools.Enabled) {
		t.Fatal("allowlist must not override the disabled group or be rewritten")
	}
}
