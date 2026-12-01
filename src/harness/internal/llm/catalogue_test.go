package llm_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

func entry(id vocab.RouteID, model string) llm.Entry {
	return llm.Entry{
		ID: id, Route: "vendor", Model: model, Wire: llm.WireOpenAIChat,
		DisplayName: "Vendor " + model, ContextWindow: 128000,
		Images: llm.ImageBudget{MaxImages: 4, MaxBytes: 5 << 20, MaxEdge: 2048},
		Price:  &llm.Price{Input: 1_000_000, Output: 2_000_000},
	}
}

// TestCatalogueLookupExactID is the stage 2.1 scenario "Route validated by exact
// id": only the byte-exact id resolves; a prefix, a case variant and a padded id
// are the typed llm/unknown-route error.
func TestCatalogueLookupExactID(t *testing.T) {
	c, err := llm.NewCatalogue("vendor/model-a", entry("vendor/model-a", "model-a"), entry("vendor/model-a-mini", "model-a-mini"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Lookup("vendor/model-a")
	if err != nil || got.ID != "vendor/model-a" || got.Model != "model-a" {
		t.Fatalf("Lookup(vendor/model-a) = %+v, %v", got, err)
	}
	for _, id := range []vocab.RouteID{"vendor/model-", "VENDOR/model-a", "vendor/model-a ", "", "vendor/model-a-min"} {
		_, err := c.Lookup(id)
		var u *llm.UnknownRouteError
		if !errors.As(err, &u) || u.ID != id {
			t.Errorf("Lookup(%q) = %v; want *UnknownRouteError", id, err)
		}
		if !errors.Is(err, llm.ErrUnknownRoute) || !herr.Has(err, llm.ReasonUnknownRoute) {
			t.Errorf("Lookup(%q) = %v; want reason %s", id, err, llm.ReasonUnknownRoute)
		}
	}
	if !llm.ReasonUnknownRoute.Valid() {
		t.Fatal("the reason is not of the form <domain>/<reason>")
	}
}

// A lookup returns a copy: changing it does not change the catalogue.
func TestCatalogueEntriesAreCopies(t *testing.T) {
	c, err := llm.NewCatalogue("vendor/model-a", entry("vendor/model-a", "model-a"))
	if err != nil {
		t.Fatal(err)
	}
	e, _ := c.Lookup("vendor/model-a")
	e.Price.Input = 7
	e.DisplayName = "changed"
	if again := c.Default(); again.Price.Input != 1_000_000 || again.DisplayName != "Vendor model-a" {
		t.Fatalf("the catalogue changed through a lookup: %+v", again)
	}
	if ids := c.IDs(); len(ids) != 1 || ids[0] != "vendor/model-a" {
		t.Fatalf("IDs = %v", ids)
	}
}

func TestCatalogueRefusesInvalidEntries(t *testing.T) {
	ok := entry("vendor/model-a", "model-a")
	for name, tc := range map[string]struct {
		def     vocab.RouteID
		entries []llm.Entry
		want    string
	}{
		"duplicate":         {"vendor/model-a", []llm.Entry{ok, ok}, "listed twice"},
		"default missing":   {"vendor/other", []llm.Entry{ok}, "default"},
		"padded id":         {" x", []llm.Entry{with(ok, func(e *llm.Entry) { e.ID = " x" })}, "blank or padded"},
		"no display name":   {"vendor/model-a", []llm.Entry{with(ok, func(e *llm.Entry) { e.DisplayName = " " })}, "display name"},
		"unknown wire":      {"vendor/model-a", []llm.Entry{with(ok, func(e *llm.Entry) { e.Wire = "smtp" })}, "wire protocol"},
		"no window":         {"vendor/model-a", []llm.Entry{with(ok, func(e *llm.Entry) { e.ContextWindow = 0 })}, "context window"},
		"blank model":       {"vendor/model-a", []llm.Entry{with(ok, func(e *llm.Entry) { e.Model = "" })}, "model name"},
		"no route":          {"vendor/model-a", []llm.Entry{with(ok, func(e *llm.Entry) { e.Route = "" })}, "blank or padded"},
		"image no edge":     {"vendor/model-a", []llm.Entry{with(ok, func(e *llm.Entry) { e.Images.MaxEdge = 0 })}, "edge limit"},
		"negative images":   {"vendor/model-a", []llm.Entry{with(ok, func(e *llm.Entry) { e.Images.MaxImages = -1 })}, "negative image"},
		"negative price":    {"vendor/model-a", []llm.Entry{with(ok, func(e *llm.Entry) { e.Price = &llm.Price{Output: -1} })}, "negative price"},
		"no entries at all": {"vendor/model-a", nil, "default"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := llm.NewCatalogue(tc.def, tc.entries...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("NewCatalogue = %v; want an error naming %q", err, tc.want)
			}
		})
	}
	// An entry with no image budget and an unknown price is valid.
	plain := with(ok, func(e *llm.Entry) { e.Images = llm.ImageBudget{}; e.Price = nil })
	c, err := llm.NewCatalogue(plain.ID, plain)
	if err != nil || c.Default().Images.Accepts() || c.Default().Price != nil {
		t.Fatalf("plain entry: %v", err)
	}
}

func TestWireValidate(t *testing.T) {
	for _, w := range llm.Wires() {
		if err := w.Validate(); err != nil {
			t.Errorf("%s: %v", w, err)
		}
	}
	if llm.Wire("").Validate() == nil || llm.Wire("OPENAI-CHAT").Validate() == nil {
		t.Fatal("an unknown wire validates")
	}
	rt := llm.New()
	if _, err := rt.Register("t", llm.Route{ID: "r", Wire: "smtp", Adapter: nopAdapter{}}); err == nil {
		t.Fatal("a route with an unknown wire registered")
	}
	if _, err := rt.Register("t", llm.Route{ID: "r", Wire: llm.WireGemini, Adapter: nopAdapter{}}); err != nil {
		t.Fatal(err)
	}
}

type nopAdapter struct{}

func (nopAdapter) Prepare(context.Context, vocab.RouteID, string, vocab.CallConfig) (llm.Call, error) {
	return nil, errors.New("nop")
}

func with(e llm.Entry, f func(*llm.Entry)) llm.Entry {
	f(&e)
	return e
}
