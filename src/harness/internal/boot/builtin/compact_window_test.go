package builtin

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
)

// 25.3: compact.basic's window is the catalogue entry of the selected model.
// A selection names the entry's runtime route and model, which differ from the
// entry id, and two models on one route have their own windows.
func TestCompactWindowFollowsTheSelectedModel(t *testing.T) {
	entry := func(id, model string, window int) llm.Entry {
		return llm.Entry{ID: vocab.RouteID("vendor/" + id), Route: "vendor", Model: model, Wire: llm.WireAnthropic, DisplayName: model, ContextWindow: window}
	}
	cat, err := llm.NewCatalogue("vendor/model-a", entry("model-a", "model-a", 8000), entry("model-b", "model-b-2026", 64000))
	if err != nil {
		t.Fatal(err)
	}
	root := cordis.New()
	t.Cleanup(root.Dispose)
	window := catalogueWindow(root)
	if w, _, _ := window(agent.ModelSelection{Route: "vendor", Model: "model-a"}); w != 0 {
		t.Fatalf("window with no catalogue = %d, want 0", w)
	}
	if _, err := llm.CatalogueKey.Provide(root, cat); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		sel  agent.ModelSelection
		want int
	}{
		{agent.ModelSelection{Route: "vendor", Model: "model-a"}, 8000},
		{agent.ModelSelection{Route: "vendor", Model: "model-b-2026"}, 64000},
		{agent.ModelSelection{Route: "vendor/model-b"}, 64000},
		{agent.ModelSelection{Route: "vendor", Model: "unlisted"}, 0},
		{agent.ModelSelection{Route: "other", Model: "model-a"}, 0},
	} {
		if w, o, err := window(c.sel); w != c.want || o != 0 || err != nil {
			t.Errorf("window(%+v) = %d, %d, %v; want %d", c.sel, w, o, err, c.want)
		}
	}
}
