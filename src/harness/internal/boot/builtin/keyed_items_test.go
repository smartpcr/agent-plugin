package builtin

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/keyed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/openaichat"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// keyedTree is a tree providing what a keyed route item injects: a runtime, an
// empty secret store, egress and a configured gate with model-request enabled
// when enabled is set.
func keyedTree(t *testing.T, enabled bool) (*cordis.Context, *llm.Runtime) {
	t.Helper()
	root := testkit.Tree(t)
	rt := llm.New()
	gate := sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.ModelRequest: {Enabled: enabled, Endpoint: "https://api.keyed.invalid"}}}
	for _, provide := range []func() error{
		func() error { _, err := llm.RuntimeKey.Provide(root, rt); return err },
		func() error { _, err := secret.Key.Provide(root, secret.NewStore()); return err },
		func() error { _, err := egress.Key.Provide(root, egress.New(egress.Config{})); return err },
		func() error { _, err := sharing.ConfiguredKey.Provide(root, sharing.New(gate, nil)); return err },
	} {
		if err := provide(); err != nil {
			t.Fatal(err)
		}
	}
	return root, rt
}

func useKeyed(root *cordis.Context, c *cordis.Component, cfg KeyedConfig) error {
	f, err := root.Use(c, cfg)
	if err == nil {
		err = f.Wait()
	}
	return err
}

// Each keyed route item registers its route under the configured id with the
// configured models, and two items may not serve one id.
func TestKeyedItemsRegisterTheirRoutes(t *testing.T) {
	root, rt := keyedTree(t, true)
	items := keyedItems()
	for i, it := range items {
		id := "keyed-" + string(rune('a'+i))
		cfg := KeyedConfig{Route: id, BaseURL: "https://api.keyed.invalid", Key: "secret://keyed/" + id, Models: []string{"m1", "m2"}, MaxConcurrent: 2}
		if err := useKeyed(root, it.Component, cfg); err != nil {
			t.Fatalf("%s: %v", it.Name, err)
		}
		if !slices.Contains(rt.Routes(), vocab.RouteID(id)) {
			t.Fatalf("%s: routes = %v, want %s", it.Name, rt.Routes(), id)
		}
	}
	dup := KeyedConfig{Route: "keyed-a", BaseURL: "https://api.keyed.invalid", Models: []string{"m"}}
	if err := useKeyed(root, keyedComponent("llm.keyed-dup", openaichat.Route), dup); err == nil {
		t.Fatal("a second item registered an id already served")
	}
}

// A keyed route item refuses a bad configuration, a gate that withholds
// model-request and a route its vendor will not build, and registers nothing.
func TestKeyedItemsRefuseBeforeRegistering(t *testing.T) {
	ok := KeyedConfig{Route: "keyed-x", BaseURL: "https://api.keyed.invalid", Models: []string{"m"}}
	edit := func(f func(*KeyedConfig)) KeyedConfig { c := ok; c.Models = slices.Clone(ok.Models); f(&c); return c }
	build := func(c keyed.Config) (llm.Route, error) {
		return keyed.Route(keyed.Wire{Name: "test", Protocol: llm.WireOpenAIChat}, c)
	}
	broken := func(keyed.Config) (llm.Route, error) { return llm.Route{}, errors.New("the vendor refused") }
	for name, tc := range map[string]struct {
		cfg     KeyedConfig
		build   keyedRoute
		enabled bool
		want    string
	}{
		"negative cap":   {edit(func(c *KeyedConfig) { c.MaxConcurrent = -1 }), build, true, "negative"},
		"no models":      {edit(func(c *KeyedConfig) { c.Models = nil }), build, true, "models is empty"},
		"empty model":    {edit(func(c *KeyedConfig) { c.Models = []string{"m", ""} }), build, true, "model name is empty"},
		"bad key":        {edit(func(c *KeyedConfig) { c.Key = "sk-pasted-key" }), build, true, "key:"},
		"gate withholds": {ok, build, false, "llm.keyed-test"},
		"vendor refuses": {ok, broken, true, "the vendor refused"},
		"no key":         {edit(func(c *KeyedConfig) { c.Key = "" }), build, true, "no key reference"},
	} {
		root, rt := keyedTree(t, tc.enabled)
		err := useKeyed(root, keyedComponent("llm.keyed-test", tc.build), tc.cfg)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "llm.keyed-test") {
			t.Errorf("%s: %v, want a refusal naming llm.keyed-test and %q", name, err, tc.want)
		}
		if len(rt.Routes()) != 0 {
			t.Errorf("%s: routes = %v, want none", name, rt.Routes())
		}
	}
}
