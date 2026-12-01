package agent_test

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// The stage 2.1 scenario "Saved default model survives restart": the default
// saved in the home database is the one a fresh agent resolves after the store
// is closed and reopened; with none saved, or one the catalogue no longer holds,
// it is the catalogue's default.
func TestSavedDefaultModelSurvivesRestart(t *testing.T) {
	entry := func(id vocab.RouteID, model string) llm.Entry {
		return llm.Entry{ID: id, Route: "vendor", Model: model, Wire: llm.WireOpenAIChat, DisplayName: "Vendor " + model, ContextWindow: 128000}
	}
	cat := must(llm.NewCatalogue("vendor/model-b", entry("vendor/model-a", "model-a"), entry("vendor/model-b", "model-b")))
	path := temphome.New(t).DB()

	// session is one process's life: it opens the home database, resolves a
	// fresh agent's model, runs then on the saved default, and closes the store.
	session := func(want string, then func(d *settings.DefaultModel)) {
		t.Helper()
		db := must(sqlite.Open(bg, path))
		d := must(settings.OpenDefaultModel(bg, db))
		e := newEnv(t)
		e.seat(t)
		a := e.create(t, "a").Agent()
		m := must(agent.OpenModel(bg, openTurn(t, a, 1), agent.ModelOptions{Defaults: agent.CatalogueDefaults(cat, d), Scope: a.ScopeKey()}))
		if sel, src := must2(m.Current(bg)); sel.Route != "vendor" || sel.Model != want || src != agent.SourceDefault {
			t.Fatalf("a fresh agent resolves %s %s from %s, want vendor %s from default", sel.Route, sel.Model, src, want)
		}
		if then != nil {
			then(d)
		}
		if err := db.Close(bg); err != nil {
			t.Fatal(err)
		}
	}
	session("model-b", func(d *settings.DefaultModel) { must(0, d.Save(bg, "vendor/model-a")) })
	session("model-a", func(d *settings.DefaultModel) { must(0, d.Save(bg, "vendor/gone")) })
	session("model-b", func(d *settings.DefaultModel) { must(0, d.Clear(bg)) })
	session("model-b", nil)
}
