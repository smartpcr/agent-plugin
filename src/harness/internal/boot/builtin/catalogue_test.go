package builtin

import (
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
)

func twoModels() CatalogueConfig {
	return CatalogueConfig{Default: "vendor/model-a", Entries: []CatalogueEntryConfig{
		{ID: "vendor/model-a", Route: "vendor", Model: "model-a", Wire: string(llm.WireAnthropic), DisplayName: "Model A", ContextWindow: 200000,
			Images: &CatalogueImageConfig{MaxImages: 4, MaxBytes: 5 << 20, MaxEdge: 2000}},
		{ID: "vendor/model-b", Route: "vendor", Model: "model-b", Wire: string(llm.WireAnthropic), DisplayName: "Model B", ContextWindow: 100000,
			Price: &CataloguePriceConfig{Input: 3, Output: 15}},
	}}
}

// llm.catalogue provides the configured catalogue, entries in order and exact
// lookup only, and refuses a configuration llm.NewCatalogue refuses without
// providing anything.
func TestCatalogueItemProvidesTheCatalogue(t *testing.T) {
	root := testkit.Tree(t)
	f, err := root.Use(catalogueComponent, twoModels())
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	cat, ok := llm.CatalogueKey.Lookup(root)
	if !ok {
		t.Fatal("llm.catalogue is not provided")
	}
	es := cat.Entries()
	if len(es) != 2 || es[0].ID != "vendor/model-a" || es[1].ID != "vendor/model-b" || cat.Default().ID != "vendor/model-a" {
		t.Fatalf("entries %v, default %s", es, cat.Default().ID)
	}
	if es[0].Images.MaxImages != 4 || es[0].Price != nil || es[1].Price == nil || es[1].Price.Output != 15 {
		t.Fatalf("budget or price lost: %+v", es)
	}
	if _, err := cat.Lookup("vendor/model-"); err == nil {
		t.Fatal("a prefix of an id was accepted")
	}

	bad := map[string]func(*CatalogueConfig){
		"no entries":      func(c *CatalogueConfig) { c.Entries = nil },
		"unknown default": func(c *CatalogueConfig) { c.Default = "vendor/model-c" },
		"repeated id":     func(c *CatalogueConfig) { c.Entries[1].ID = c.Entries[0].ID },
		"unknown wire":    func(c *CatalogueConfig) { c.Entries[0].Wire = "smoke-signals" },
	}
	for name, mutate := range bad {
		cfg := twoModels()
		mutate(&cfg)
		root := testkit.Tree(t)
		f, err := root.Use(catalogueComponent, cfg)
		if err == nil {
			err = f.Wait()
		}
		if err == nil || !strings.Contains(err.Error(), CatalogueName) {
			t.Errorf("%s: %v, want a refusal naming %s", name, err, CatalogueName)
		}
		if _, ok := llm.CatalogueKey.Lookup(root); ok {
			t.Errorf("%s: a catalogue was provided", name)
		}
	}
}
