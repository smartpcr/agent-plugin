package builtin_test

import (
	"context"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate"
	translatemodel "github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/model"
)

// The translation seam and the model provider compose from the build catalogue
// through the loader: with both entries the service offers the model provider,
// and with translatemodel disabled it offers none.
func TestTranslateComposesFromTheCatalogue(t *testing.T) {
	for _, modelOff := range []bool{false, true} {
		cat, err := builtin.Catalog()
		if err != nil {
			t.Fatal(err)
		}
		root := testkit.Tree(t)
		if _, err := views.Key.Provide(root, views.New()); err != nil {
			t.Fatal(err)
		}
		if _, err := llm.RuntimeKey.Provide(root, llm.New(llm.WithInterception(root))); err != nil {
			t.Fatal(err)
		}
		if err := mustFiber(t)(root.Use(loader.Component, loader.Options{Resolver: cat})); err != nil {
			t.Fatal(err)
		}
		if err := get(t, root, loader.Key).Apply([]loader.EntryOptions{
			{ID: translate.Name, Name: translate.Name},
			{ID: translatemodel.Name, Name: translatemodel.Name, Disabled: modelOff},
		}); err != nil {
			t.Fatal(err)
		}
		got := get(t, root, translate.Key).Providers(context.Background())
		want := 1
		if modelOff {
			want = 0
		}
		if len(got) != want || (want == 1 && (got[0].ID != translatemodel.ID || got[0].Class != translate.ClassModel)) {
			t.Fatalf("model off %v: providers %+v", modelOff, got)
		}
	}
}
