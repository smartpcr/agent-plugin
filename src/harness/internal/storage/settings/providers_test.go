package settings_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

type keyedConfig struct {
	Route   string   `json:"route,omitempty"`
	BaseURL string   `json:"baseURL,omitempty"`
	Key     string   `json:"key,omitempty"`
	Models  []string `json:"models"`
}

type convConfig struct {
	Route  string   `json:"route,omitempty"`
	Models []string `json:"models,omitempty"`
}

func providerFixture(t *testing.T) *fixture {
	t.Helper()
	items := []catalog.Item{{Name: settings.ConversationEntry, Config: reflect.TypeFor[convConfig](),
		Component: cordis.Define(settings.ConversationEntry, func(*cordis.Context, convConfig) error { return nil })}}
	for _, name := range settings.ProviderNames {
		items = append(items, catalog.Item{Name: name, Config: reflect.TypeFor[keyedConfig](),
			Component: cordis.Define(name, func(*cordis.Context, keyedConfig) error { return nil })})
	}
	cat, err := catalog.Build(items)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{home: temphome.Dir(t)}
	def := profile.Definition{Name: "probe"}
	f.profile, f.user = profile.LayerPath(f.home, def.Name), profile.UserLayerPath(f.home)
	temphome.Write(t, f.user, "- insert:\n    - id: shipped\n      name: llm.gemini\n      config:\n        models: [g-1]\n")
	temphome.Write(t, f.profile, "- insert:\n    - id: conv\n      name: "+settings.ConversationEntry+"\n")
	cs, err := config.NewService(config.ServiceOptions{Catalog: cat, Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
		return profile.Stack(def, profile.Sources{Home: f.home, Read: profile.ReadFile(read)})
	}})
	if err != nil {
		t.Fatal(err)
	}
	f.config, f.form = cs, settings.New(cs, cat)
	return f
}

func provider(t *testing.T, f *fixture, id string) (settings.Provider, bool) {
	t.Helper()
	for _, p := range f.form.Providers() {
		if p.ID == id {
			return p, true
		}
	}
	return settings.Provider{}, false
}

// DH-T-UISET-12 (storage half): a provider is added as one insert holding its
// key's reference only; its models are edited and it is removed from the
// writable layer, while a provider of another layer is listed read-only.
func TestProviderAddEditRemove(t *testing.T) {
	ctx := t.Context()
	f := providerFixture(t)
	if p, ok := provider(t, f, "shipped"); !ok || p.Editable || p.Layer != "user" || !reflect.DeepEqual(p.Models, []string{"g-1"}) {
		t.Fatalf("shipped = %+v, %v; want a read-only user-layer provider", p, ok)
	}

	res := f.form.AddProvider(ctx, f.config.Revision(), "llm.openai-chat", "work", "https://gw.example/v1", []string{"m-1", "m-2"})
	if res.Status != settings.Applied {
		t.Fatalf("add = %+v", res)
	}
	text := read(t, f.profile)
	if !strings.Contains(text, "secret://work/api-key") || !strings.Contains(text, "name: llm.openai-chat") || !strings.Contains(text, "route: work") {
		t.Errorf("writable layer = %q, want an insert holding the key reference and its route id", text)
	}
	p, ok := provider(t, f, "work")
	if !ok || !p.Editable || p.Key != settings.KeyRef("work") || p.BaseURL != "https://gw.example/v1" || len(p.Models) != 2 {
		t.Fatalf("work = %+v, %v", p, ok)
	}

	if res := f.form.SetModels(ctx, res.Revision, "work", []string{"m-3"}); res.Status != settings.Applied {
		t.Fatalf("models = %+v", res)
	} else if p, _ := provider(t, f, "work"); !reflect.DeepEqual(p.Models, []string{"m-3"}) {
		t.Errorf("models after the edit = %v", p.Models)
	}

	before := read(t, f.profile)
	for name, r := range map[string]settings.Result{
		"other layer": f.form.SetModels(ctx, f.config.Revision(), "shipped", []string{"x"}),
		"no models":   f.form.SetModels(ctx, f.config.Revision(), "work", nil),
		"bad id":      f.form.AddProvider(ctx, f.config.Revision(), "llm.gemini", "Bad Id", "", []string{"x"}),
		"protocol":    f.form.AddProvider(ctx, f.config.Revision(), "x.probe", "other", "", []string{"x"}),
		"url creds":   f.form.AddProvider(ctx, f.config.Revision(), "llm.gemini", "other", "https://u:p@h/", []string{"x"}),
		"remove ship": f.form.RemoveProvider(ctx, f.config.Revision(), "shipped", allKeyed),
		"stale":       f.form.AddProvider(ctx, "stale", "llm.gemini", "other", "", []string{"x"}),
	} {
		if r.Status == settings.Applied {
			t.Errorf("%s: applied, want refused", name)
		}
	}
	if after := read(t, f.profile); after != before {
		t.Errorf("refused edits changed the layer:\n%s", after)
	}

	if res := f.form.RemoveProvider(ctx, f.config.Revision(), "work", allKeyed); res.Status != settings.Applied {
		t.Fatalf("remove = %+v", res)
	}
	if _, ok := provider(t, f, "work"); ok {
		t.Error("the removed provider is still listed")
	}
}

// DH-D-WEBAPP-3: the first provider added through setup becomes the
// conversation's route and models in the same edit, so a session asking for no
// model runs on it; a conversation already on a route is left alone, and a
// refused add changes neither.
func TestAddFirstProviderPointsTheConversation(t *testing.T) {
	ctx := t.Context()
	f := providerFixture(t)
	conv := func() convConfig {
		t.Helper()
		raw, ok := f.config.Effective("conv")
		var c convConfig
		if !ok || (len(raw) > 0 && json.Unmarshal(raw, &c) != nil) {
			t.Fatalf("the conversation entry is not running: %s", raw)
		}
		return c
	}
	if r := f.form.AddFirstProvider(ctx, f.config.Revision(), "llm.openai-chat", "Bad Id", "", []string{"m-1"}); r.Status == settings.Applied {
		t.Fatal("a bad id was applied")
	}
	if c := conv(); c.Route != "" {
		t.Fatalf("a refused add pointed the conversation at %q", c.Route)
	}
	if r := f.form.AddFirstProvider(ctx, f.config.Revision(), "llm.openai-chat", "first", "", []string{"m-1"}); r.Status != settings.Applied {
		t.Fatalf("first add = %+v", r)
	}
	if c := conv(); c.Route != "first" || !reflect.DeepEqual(c.Models, []string{"m-1"}) {
		t.Fatalf("conversation after the first add = %+v", c)
	}
	if r := f.form.AddFirstProvider(ctx, f.config.Revision(), "llm.gemini", "second", "", []string{"g-2"}); r.Status != settings.Applied {
		t.Fatalf("second add = %+v", r)
	}
	if c := conv(); c.Route != "first" {
		t.Fatalf("a second add moved the conversation to %q", c.Route)
	}
	if _, ok := provider(t, f, "second"); !ok {
		t.Fatal("the second provider is not listed")
	}

	// The conversation follows its provider's models and drops a removed route;
	// another provider's edit leaves it alone.
	if r := f.form.SetModels(ctx, f.config.Revision(), "second", []string{"g-3"}); r.Status != settings.Applied {
		t.Fatalf("set second's models = %+v", r)
	}
	if c := conv(); c.Route != "first" || !reflect.DeepEqual(c.Models, []string{"m-1"}) {
		t.Fatalf("another provider's edit moved the conversation: %+v", c)
	}
	if r := f.form.SetModels(ctx, f.config.Revision(), "first", []string{"m-2", "m-3"}); r.Status != settings.Applied {
		t.Fatalf("set first's models = %+v", r)
	}
	if c := conv(); c.Route != "first" || !reflect.DeepEqual(c.Models, []string{"m-2", "m-3"}) {
		t.Fatalf("the conversation kept models its route no longer serves: %+v", c)
	}
	// Removing the conversation's provider moves it onto a remaining provider
	// that lists a model, so a usable product stays usable: second, then the
	// user layer's shipped gemini on its vendor route.
	if r := f.form.RemoveProvider(ctx, f.config.Revision(), "first", allKeyed); r.Status != settings.Applied {
		t.Fatalf("remove first = %+v", r)
	}
	if c := conv(); c.Route != "second" || !reflect.DeepEqual(c.Models, []string{"g-3"}) {
		t.Fatalf("after removing first the conversation = %+v, want second's route and models", c)
	}
	if r := f.form.RemoveProvider(ctx, f.config.Revision(), "second", allKeyed); r.Status != settings.Applied {
		t.Fatalf("remove second = %+v", r)
	}
	if c := conv(); c.Route != "gemini" || !reflect.DeepEqual(c.Models, []string{"g-1"}) {
		t.Fatalf("after removing second the conversation = %+v, want shipped's gemini route", c)
	}
}

// allKeyed resolves every key reference.
func allKeyed(context.Context, string) bool { return true }

// A removed conversation provider hands over only to a provider whose key
// resolves: an uncredentialed provider listed first is skipped, so readiness
// and the conversation agree; with no resolving key the conversation drops its
// route rather than name one it cannot call.
func TestRemoveProviderSkipsAnUnkeyedProvider(t *testing.T) {
	ctx := t.Context()
	f := providerFixture(t)
	conv := func() convConfig {
		t.Helper()
		raw, _ := f.config.Effective("conv")
		var c convConfig
		if len(raw) > 0 && json.Unmarshal(raw, &c) != nil {
			t.Fatalf("conversation: %s", raw)
		}
		return c
	}
	for _, p := range []struct{ name, id, model string }{{"llm.openai-chat", "first", "m-1"}, {"llm.openai-chat", "nokey", "n-1"}} {
		if r := f.form.AddFirstProvider(ctx, f.config.Revision(), p.name, p.id, "", []string{p.model}); r.Status != settings.Applied {
			t.Fatalf("add %s = %+v", p.id, r)
		}
	}
	if c := conv(); c.Route != "first" {
		t.Fatalf("conversation = %+v, want first", c)
	}
	var asked []string
	keyed := func(_ context.Context, ref string) bool {
		asked = append(asked, ref)
		return ref != settings.KeyRef("nokey")
	}
	if r := f.form.RemoveProvider(ctx, f.config.Revision(), "first", keyed); r.Status != settings.Applied {
		t.Fatalf("remove first = %+v", r)
	}
	if c := conv(); c.Route != "gemini" || !reflect.DeepEqual(c.Models, []string{"g-1"}) {
		t.Fatalf("conversation = %+v (asked %v), want the keyed gemini route, not nokey", c, asked)
	}
	if !slices.Contains(asked, settings.KeyRef("nokey")) {
		t.Errorf("nokey's key was never checked: %v", asked)
	}
}
