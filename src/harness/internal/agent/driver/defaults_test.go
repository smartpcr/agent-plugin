package driver_test

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// The driver's default-model service reads the tree's current bindings on every
// read: the catalogue and the storage.default-model component (over a persisted
// SQLite default) mounted after it are seen, a replaced catalogue is the one the
// next read resolves against, and an unmounted saved default falls back to the
// catalogue's.
func TestServiceDefaultsFollowTheTree(t *testing.T) {
	entry := func(id vocab.RouteID, model string) llm.Entry {
		return llm.Entry{ID: id, Route: "vendor", Model: model, Wire: llm.WireOpenAIChat, DisplayName: "Vendor " + model, ContextWindow: 128000}
	}
	db := must(sqlite.Open(bg, temphome.New(t).DB()))
	t.Cleanup(func() { _ = db.Close(bg) })
	must(0, must(settings.OpenDefaultModel(bg, db)).Save(bg, "vendor/model-a"))

	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	defaults := driver.ServiceDefaults(root)
	want := func(model string) {
		t.Helper()
		sel, ok, err := defaults.Current(scope.Key{})
		if err != nil || ok != (model != "") || sel.Model != model {
			t.Fatalf("default %+v, %v, %v; want %q", sel, ok, err, model)
		}
	}
	want("")

	must(kv.DBKey.Provide(root, db))
	saved := must(root.Use(settings.DefaultModelComponent, cordis.None{}))
	must(0, saved.Wait())
	want("") // a saved default without a catalogue names nothing

	must(llm.CatalogueKey.Provide(root, must(llm.NewCatalogue("vendor/model-b", entry("vendor/model-a", "model-a"), entry("vendor/model-b", "model-b")))))
	want("model-a")

	must(0, llm.CatalogueKey.Set(root, must(llm.NewCatalogue("vendor/model-c", entry("vendor/model-c", "model-c")))))
	want("model-c") // the replacement no longer holds the saved model-a

	must(0, llm.CatalogueKey.Set(root, must(llm.NewCatalogue("vendor/model-b", entry("vendor/model-a", "model-a"), entry("vendor/model-b", "model-b")))))
	want("model-a")
	saved.Dispose()
	want("model-b")
}
