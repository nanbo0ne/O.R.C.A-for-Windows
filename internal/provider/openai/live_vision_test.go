package openai

import (
	"context"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

func TestLiveVisionRejectsBeforeHTTP(t *testing.T) {
	c := &client{name: "vision-test", model: "lens-main", baseURL: "https://vision.invalid"}
	v, source := modelVisionMetadata(map[string]any{"vision": false})
	if v == nil || *v || source != "vision" {
		t.Fatal("explicit negative lost")
	}
	PublishReasoning(c.name, c.baseURL, "", map[string]CatalogReasoning{c.model: {Vision: v}})
	t.Cleanup(func() { PublishReasoning(c.name, "", "", nil) })
	*v = true
	if LiveReasoning(c.name, c.baseURL, "other", c.model).Vision != nil {
		t.Fatal("vision crossed credential boundary")
	}
	_, err := c.Stream(context.Background(), provider.Request{Messages: []provider.Message{
		{Role: provider.RoleUser, Images: []provider.ImageContent{{Data: "synthetic"}}},
	}})
	if err == nil || !strings.Contains(err.Error(), "no image sent") {
		t.Fatalf("expected local rejection, got %v", err)
	}
}
