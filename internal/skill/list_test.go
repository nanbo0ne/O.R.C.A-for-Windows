package skill

import (
	"context"
	"strings"
	"testing"
)

func TestListEnabledSkillMetadata(t *testing.T) {
	list := listSkillsTool{func() []Skill {
		return []Skill{
			{Name: "one", Description: "Example", Body: "private-body"},
			{Name: "two", Description: "Other"},
			{Name: "three", Description: "example\r\nhelper", Path: "private-path", RunAs: RunSubagent},
		}
	}}
	raw, err := list.Execute(t.Context(), []byte(`{"query":"EXAMPLE","offset":1,"limit":1}`))
	if err != nil || strings.Contains(raw, "private") || strings.Contains(raw, "one") || !strings.Contains(raw, "example helper") || !strings.Contains(raw, `"total":2`) || !strings.Contains(raw, `"mode":"subagent"`) {
		t.Fatalf("unexpected metadata: %s %v", raw, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := list.Execute(ctx, []byte("{}")); err == nil {
		t.Fatal("cancelled search continued")
	}
	for _, bad := range []string{`{"offset":-1}`, `{"limit":0}`, `{"limit":51}`} {
		if _, err := list.Execute(t.Context(), []byte(bad)); err == nil {
			t.Fatal("invalid range accepted")
		}
	}
}
