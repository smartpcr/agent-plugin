package builtin_test

import (
	"context"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate"
	translatemodel "github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/model"
	translateweb "github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/web"
)

// The translation seam and the model provider compose from the build catalogue
// through the loader: with both entries the service offers the model provider,
// and with translatemodel disabled it offers none. translate.web adds bing and
// google, unavailable while its own setting is off.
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
		if _, err := egress.Key.Provide(root, egress.New(egress.Config{})); err != nil {
			t.Fatal(err)
		}
		if _, err := sharing.Key.Provide(root, sharing.New(sharing.Config{}, nil)); err != nil {
			t.Fatal(err)
		}
		if err := mustFiber(t)(root.Use(loader.Component, loader.Options{Resolver: cat})); err != nil {
			t.Fatal(err)
		}
		if err := get(t, root, loader.Key).Apply([]loader.EntryOptions{
			{ID: translate.Name, Name: translate.Name},
			{ID: translatemodel.Name, Name: translatemodel.Name, Disabled: modelOff},
			{ID: translateweb.Name, Name: translateweb.Name},
		}); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, st := range get(t, root, translate.Key).Providers(context.Background()) {
			ids = append(ids, st.ID)
			if st.Class == translate.ClassWeb && st.Available {
				t.Errorf("web provider %s is available with web.enabled off", st.ID)
			}
		}
		want := []string{translatemodel.ID, translateweb.Bing, translateweb.Google}
		if modelOff {
			want = want[1:]
		}
		if !slices.Equal(ids, want) {
			t.Fatalf("model off %v: providers %v, want %v", modelOff, ids, want)
		}
	}
}
