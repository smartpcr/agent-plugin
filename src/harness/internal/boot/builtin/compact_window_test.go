package builtin

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
)

// 25.3: compact.basic's window is the catalogue entry of the selected model.
// A selection names the entry's runtime route and model, which differ from the
// entry id, and two models on one route have their own windows. The reserved
// output is what the runtime will send: the selection's max_output_tokens,
// else its route's default, so W=8000 with O=2000 and the default headroom of
// 1600 compacts at 4400 tokens, not 6400.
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
	rt := llm.New()
	fakemodel.RegisterRoute(t, rt, llm.Route{ID: "vendor", Adapter: fakemodel.NewAdapter(fakemodel.NewTransport(t)), Defaults: vocab.Controls{MaxOutputTokens: 2000}})
	window := catalogueWindow(root, rt.Defaults)
	if w, _, _ := window(agent.ModelSelection{Route: "vendor", Model: "model-a"}); w != 0 {
		t.Fatalf("window with no catalogue = %d, want 0", w)
	}
	if _, err := llm.CatalogueKey.Provide(root, cat); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		sel          agent.ModelSelection
		want, output int
	}{
		{agent.ModelSelection{Route: "vendor", Model: "model-a"}, 8000, 2000},
		{agent.ModelSelection{Route: "vendor", Model: "model-a", Controls: vocab.Controls{MaxOutputTokens: 3000}}, 8000, 3000},
		{agent.ModelSelection{Route: "vendor", Model: "model-b-2026"}, 64000, 2000},
		{agent.ModelSelection{Route: "vendor/model-b"}, 64000, 0},
		{agent.ModelSelection{Route: "vendor", Model: "unlisted"}, 0, 0},
		{agent.ModelSelection{Route: "other", Model: "model-a"}, 0, 0},
	} {
		if w, o, err := window(c.sel); w != c.want || o != c.output || err != nil {
			t.Errorf("window(%+v) = %d, %d, %v; want %d, %d", c.sel, w, o, err, c.want, c.output)
		}
	}
	w, o, _ := window(agent.ModelSelection{Route: "vendor", Model: "model-a"})
	if th := compact.Default().Threshold(w, o); th != 4400 {
		t.Fatalf("threshold for W=%d O=%d = %d, want 4400", w, o, th)
	}
}
