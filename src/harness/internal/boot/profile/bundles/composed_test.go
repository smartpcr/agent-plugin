// Package bundles_test holds the default-off composition golden of M5 (M5-TC-56,
// architecture.md sec. 3.4 rules 2 and 3, INV-M5-6): every shipped profile,
// composed from the bundles beside this file, mounts no experimental entry, no
// cloud model provider and no web translation provider.
package bundles_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// shipped are the shipped profiles of architecture.md sec. 3.4 rule 2, each with
// the bundles it stacks (bundle-preset.md sec. 6.2). core, web, headless, sdk and
// acp are profile definitions; base is the host plane over the kernel, minimal
// is the sdk-minimal stack and offline is the admin stack, the one composition
// that stacks offline.yml.
var shipped = []shippedProfile{
	{"base", []string{"admin", "core", "base"}},
	{"core", []string{"admin", "core"}},
	{"web", []string{"admin", "core", "base", "web"}},
	{"headless", []string{"admin", "core", "base", "headless"}},
	{"sdk", []string{"admin", "core", "base", "sdk"}},
	{"acp", []string{"admin", "core", "base", "acp"}},
	{"minimal", []string{"admin", "core", "minimal", "sdk"}},
	{"offline", []string{"admin", "offline"}},
}

type shippedProfile struct {
	name    string
	bundles []string
}

// forbidden are the component names no shipped profile mounts besides any
// profile.OptionalPrefix entry: the build-tagged cloud providers (rule 3) and
// the web translation provider (x/translate/web).
var forbidden = []string{"llm.bedrock", "llm.vertex", "llm.azure-entra", "translate.web"}

// TestShippedProfilesComposeNoExperimentalEntry is M5-TC-56: each shipped
// profile's entry list equals testdata/composed/<profile>.golden and holds no
// "x." entry, no cloud provider and no web translation provider, as a tree
// entry or as a component a preset's config names.
func TestShippedProfilesComposeNoExperimentalEntry(t *testing.T) {
	for _, s := range shipped {
		t.Run(s.name, func(t *testing.T) {
			tree := compose(t, s.name, s.bundles)
			for _, p := range defaultOffProblems(tree) {
				t.Error(p)
			}
			golden.Assert(t, "composed/"+s.name, entryList(tree))
		})
	}
}

// The profile definitions the shipped table copies are still the ones the
// binary launches: a bundle added to a definition fails here until the table,
// and so the golden, follow.
func TestShippedTableMatchesTheDefinitions(t *testing.T) {
	defs := map[string][]string{}
	for _, d := range slices.Concat(profile.Definitions(), profile.Builtins()) {
		defs[d.Name] = d.Bundles
	}
	for name, def := range map[string]string{"core": profile.Core, "web": profile.Web, "headless": profile.Headless, "sdk": profile.SDK, "acp": profile.ACP, "minimal": profile.SDKMinimal, "offline": profile.Admin} {
		i := slices.IndexFunc(shipped, func(s shippedProfile) bool { return s.name == name })
		if i < 0 {
			t.Fatalf("no shipped row %s", name)
		}
		if !slices.Equal(shipped[i].bundles, defs[def]) {
			t.Errorf("shipped %s stacks %v; profile %s stacks %v", name, shipped[i].bundles, def, defs[def])
		}
	}
	for _, s := range shipped {
		for _, b := range s.bundles {
			if !slices.Contains(profile.BundleNames(), b) {
				t.Errorf("shipped %s stacks %s, which is not an embedded bundle", s.name, b)
			}
		}
	}
}

// optional are the M5-TC-56 rows of the x.*.yml bundles (M5-OPT-1): each is an
// embedded bundle no shipped profile stacks, and composed on its own it is one
// disabled group of exactly these components.
var optional = []struct {
	bundle string
	mounts []string
}{
	// DH-D-XMISC-6 (C234): reasoning translation without the web provider.
	{"x.reasoning-translation", []string{"translate.service", "translate.model", "translate.view"}},
	// DH-D-XMISC-6 (C234): the feature guide, a skill and no tool.
	{"x.feature-guide", []string{"x.feature-guide"}},
	// DH-D-XINSPECT-6 (C226): the history tools.
	{"x.session-recall", []string{"x.recall.tools"}},
	// DH-D-XINSPECT-4, -5 (C225): the task tree, and the reports with their own switch.
	{"x.timeline", []string{"x.timeline.tree", "x.timeline.reports", "x.timeline.ui"}},
	// DH-D-XINSPECT-7 (C227, P-284): the chat import's web form.
	{"x.chat-import", []string{"x.chatimport"}},
}

func TestOptionalBundlesAreDefaultOff(t *testing.T) {
	for _, o := range optional {
		t.Run(o.bundle, func(t *testing.T) {
			if !slices.Contains(profile.BundleNames(), o.bundle) {
				t.Fatalf("%s is not an embedded bundle", o.bundle)
			}
			for _, s := range shipped {
				if slices.Contains(s.bundles, o.bundle) {
					t.Errorf("shipped %s stacks %s", s.name, o.bundle)
				}
			}
			layer, err := profile.Bundle(o.bundle)
			if err != nil {
				t.Fatal(err)
			}
			tree, _, issues := loader.Compose([]loader.Layer{layer})
			if len(issues) > 0 {
				t.Fatalf("compose: %v", issues)
			}
			if len(tree) != 1 || tree[0].ID != o.bundle || !tree[0].Group || !tree[0].Disabled {
				t.Fatalf("%s composes to %+v, want one disabled group %s", o.bundle, tree, o.bundle)
			}
			var names []string
			walk(tree[0].Children, o.bundle, func(_ string, e loader.EntryOptions) {
				if e.Name != "" {
					names = append(names, e.Name)
				}
				if isForbidden(e.Name) || slices.ContainsFunc(configComponents(e.Config), isForbidden) {
					t.Errorf("%s mounts %s, a cloud or web translation provider", o.bundle, e.Name)
				}
			})
			if !slices.Equal(names, o.mounts) {
				t.Errorf("%s mounts %v, want %v", o.bundle, names, o.mounts)
			}
		})
	}
}

// The default-off check names an "x." entry, a cloud provider in a group and a
// web translation provider a preset's config names; a disabled one is still
// mounted by the tree and is named too.
func TestDefaultOffProblemsNamesEachExperimentalEntry(t *testing.T) {
	tree := []loader.EntryOptions{
		{ID: "logging", Name: "boot.logging"},
		{ID: "x.oar", Group: true, Disabled: true, Children: []loader.EntryOptions{{ID: "oar", Name: "x.oar"}}},
		{ID: "models", Group: true, Children: []loader.EntryOptions{{ID: "bedrock", Name: "llm.bedrock"}}},
		{ID: "preset.main", Name: "agent.preset", Config: json.RawMessage(`{"children":{"tr":{"component":"x.translate.web"}}}`)},
	}
	got := defaultOffProblems(tree)
	want := []string{"x.oar (group)", "x.oar:oar (x.oar)", "models:bedrock (llm.bedrock)", "preset.main config names x.translate.web"}
	if len(got) != len(want) {
		t.Fatalf("defaultOffProblems = %q, want %d problems", got, len(want))
	}
	for i, w := range want {
		if !strings.Contains(got[i], w) {
			t.Errorf("problem %d = %q, want it to name %q", i, got[i], w)
		}
	}
	if p := defaultOffProblems([]loader.EntryOptions{{ID: "logging", Name: "boot.logging"}}); len(p) != 0 {
		t.Errorf("a plain tree has problems %q", p)
	}
}

// compose composes the embedded bundles of one shipped profile. A Required
// failure is not this test's concern: the trees of a profile whose required
// entries are still pending compose with that error (TestBuiltinProfilesCompose).
func compose(t *testing.T, name string, bundles []string) []loader.EntryOptions {
	t.Helper()
	def := profile.Definition{Name: name, Bundles: bundles}
	layers, err := profile.BundleLayers(def)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	tree, _, err := profile.Compose(def, layers)
	if err != nil && herr.Kind(err) != profile.ReasonMissingRequired {
		t.Fatalf("%s: compose: %v", name, err)
	}
	if len(tree) == 0 {
		t.Fatalf("%s composes to nothing", name)
	}
	return tree
}

// entryList renders tree one entry per line, depth first: the tree id (group
// ids joined with loader.Separator), the component name or "group", and
// "disabled" for an entry its literal flag or an expression may disable.
func entryList(tree []loader.EntryOptions) string {
	var b strings.Builder
	walk(tree, "", func(id string, e loader.EntryOptions) {
		b.WriteString(id + "\t" + nameOf(e))
		if e.Disabled || e.DisabledExpr != "" {
			b.WriteString("\tdisabled")
		}
		b.WriteString("\n")
	})
	return b.String()
}

// defaultOffProblems names every entry of tree that a shipped profile must not
// mount (rules 2 and 3): an id or component under profile.OptionalPrefix, a
// forbidden component, and a forbidden or "x." component that an entry's config
// names (a preset child).
func defaultOffProblems(tree []loader.EntryOptions) []string {
	var bad []string
	walk(tree, "", func(id string, e loader.EntryOptions) {
		switch {
		case experimental(e.ID) || experimental(e.Name):
			bad = append(bad, id+" ("+nameOf(e)+") is an experimental entry: it belongs to optional.yml or an x.*.yml bundle")
		case isForbidden(e.Name):
			bad = append(bad, id+" ("+e.Name+") is a cloud or web translation provider: no shipped profile mounts it")
		}
		for _, c := range configComponents(e.Config) {
			if experimental(c) || isForbidden(c) {
				bad = append(bad, id+" config names "+c+": no shipped profile mounts it")
			}
		}
	})
	return bad
}

func experimental(s string) bool { return strings.HasPrefix(s, profile.OptionalPrefix) }

func isForbidden(name string) bool {
	return slices.ContainsFunc(forbidden, func(f string) bool { return name == f || strings.HasSuffix(name, "."+f) })
}

func nameOf(e loader.EntryOptions) string {
	if e.Name == "" {
		return "group"
	}
	return e.Name
}

func walk(entries []loader.EntryOptions, parent string, fn func(id string, e loader.EntryOptions)) {
	for _, e := range entries {
		id := e.ID
		if parent != "" {
			id = parent + loader.Separator + e.ID
		}
		fn(id, e)
		walk(e.Children, id, fn)
	}
}

// configComponents returns every string a "component" key holds anywhere in
// config: the components a preset's children name.
func configComponents(config json.RawMessage) []string {
	if len(config) == 0 {
		return nil
	}
	var v any
	if json.Unmarshal(config, &v) != nil {
		return nil
	}
	var out []string
	var visit func(any)
	visit = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				if s, ok := x.(string); ok && k == "component" {
					out = append(out, s)
				}
				visit(x)
			}
		case []any:
			for _, x := range v {
				visit(x)
			}
		}
	}
	visit(v)
	slices.Sort(out)
	return out
}
