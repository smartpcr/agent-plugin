package builtin_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/translate"
	translatemodel "github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/model"
	translateview "github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/view"
	translateweb "github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/web"
)

// The translation seam and the model provider compose from the build catalogue
// through the loader: with both entries the service offers the model provider,
// and with translatemodel disabled it offers none. translate.web adds bing and
// google, unavailable while its own setting is off; translate.view mounts its
// two routes. Providers lists model-class before web-class, each by id, so the
// order does not depend on which component loaded first.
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
		routes := web.New(web.Config{}, web.Options{})
		if _, err := web.Key.Provide(root, routes); err != nil {
			t.Fatal(err)
		}
		if _, err := prefs.Key.Provide(root, prefs.NewMemory()); err != nil {
			t.Fatal(err)
		}
		if _, err := session.Key.Provide(root, session.NewService(root, memstore.New(), session.Config{Folder: get(t, root, views.Key)})); err != nil {
			t.Fatal(err)
		}
		if err := mustFiber(t)(root.Use(loader.Component, loader.Options{Resolver: cat})); err != nil {
			t.Fatal(err)
		}
		if err := get(t, root, loader.Key).Apply([]loader.EntryOptions{
			{ID: translate.Name, Name: translate.Name},
			{ID: translatemodel.Name, Name: translatemodel.Name, Disabled: modelOff},
			{ID: translateweb.Name, Name: translateweb.Name},
			{ID: translateview.Name, Name: translateview.Name, Config: json.RawMessage(`{"provider":"` + translatemodel.ID + `"}`)},
		}); err != nil {
			t.Fatal(err)
		}
		var mounted []string
		for _, r := range routes.List() {
			mounted = append(mounted, r.Name)
		}
		if !slices.Contains(mounted, translateview.RouteShow) || !slices.Contains(mounted, translateview.RouteChange) {
			t.Fatalf("translate.view routes not mounted: %v", mounted)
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
