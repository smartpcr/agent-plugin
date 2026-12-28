package profile

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// files is an in-memory ReadFile.
func files(m map[string]string) ReadFile {
	return func(p string) ([]byte, error) {
		if data, ok := m[p]; ok {
			return []byte(data), nil
		}
		return nil, fs.ErrNotExist
	}
}

func mustParse(t *testing.T, label, file, data string) loader.Layer {
	t.Helper()
	layer, issues, err := ParseLayer(label, file, []byte(data))
	if err != nil || len(issues) > 0 {
		t.Fatalf("parse %s: %v %v", file, err, issues)
	}
	return layer
}

// TC-06a: bundle {model: a} < profile {model: b} < user {}: the profile wins and the
// ownership index names the profile layer.
//
//dsh:test DH-T-BOOT-7
func TestLayerStackPrecedence(t *testing.T) {
	bundle := mustParse(t, BundleLabel+"test", "bundle.yml", "- insert:\n    - id: agent\n      name: test.agent\n      config:\n        model: a\n")
	prof := mustParse(t, ProfileLabel, "profile.yml", "- id: agent\n  merge:\n    model: b\n")
	user := mustParse(t, UserLabel, "user.yml", "")

	tree, index, issues := loader.Compose([]loader.Layer{bundle, prof, user})
	if len(issues) > 0 {
		t.Fatalf("issues: %v", issues)
	}
	if len(tree) != 1 {
		t.Fatalf("tree = %d entries, want 1", len(tree))
	}
	var cfg struct{ Model string }
	if err := json.Unmarshal(tree[0].Config, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Model != "b" {
		t.Errorf("model = %q, want b", cfg.Model)
	}
	if owner, _ := index.Owner("agent", "config.model"); owner != ProfileLabel {
		t.Errorf("owner of config.model = %q, want %q", owner, ProfileLabel)
	}
	if owner, _ := index.Owner("agent", ""); owner != BundleLabel+"test" {
		t.Errorf("owner of entry = %q, want the bundle", owner)
	}
}

//dsh:test DH-T-BOOT-7
func TestStackOrderAndOneWritableLayer(t *testing.T) {
	root := filepath.Join("h")
	def, err := Lookup(SDKMinimal)
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join("o", "extra.yml")
	read := files(map[string]string{
		LayerPath(root, SDKMinimal): "- id: logging\n  merge:\n    level: debug\n",
		overlay:                     "- id: logging\n  merge:\n    level: warn\n",
	})
	launcher := []loader.Op{{Kind: loader.OpOverride, ID: "logging", Set: map[string]json.RawMessage{"disabled": json.RawMessage("true")}}}
	layers, issues, err := Stack(def, Sources{Home: root, Overlays: []string{overlay}, Launcher: launcher, Read: read})
	if err != nil || len(issues) > 0 {
		t.Fatalf("stack: %v %v", err, issues)
	}
	var labels []string
	writable := 0
	for _, l := range layers {
		labels = append(labels, l.Label)
		if l.Writable {
			writable++
			if l.Label != ProfileLabel || l.Path != LayerPath(root, SDKMinimal) {
				t.Errorf("writable layer = %s %s", l.Label, l.Path)
			}
		}
	}
	want := []string{"bundle:admin", "bundle:core", "bundle:minimal", "bundle:sdk", "profile", "user", "overlay:1", "launcher"}
	if !slices.Equal(labels, want) {
		t.Errorf("labels = %v, want %v", labels, want)
	}
	if writable != 1 {
		t.Errorf("%d writable layers, want 1", writable)
	}

	tree, index, issues := loader.Compose(layers)
	if _, problems := pendingIssues(issues, map[string]bool{}); len(problems) > 0 {
		t.Fatalf("compose: %v", problems)
	}
	if owner, _ := index.Owner("logging", "config.level"); owner != "overlay:1" {
		t.Errorf("owner of config.level = %q, want overlay:1", owner)
	}
	if owner, _ := index.Owner("logging", "disabled"); owner != LauncherLabel || !tree[0].Disabled {
		t.Errorf("launcher override not applied: owner %q disabled %v", owner, tree[0].Disabled)
	}
}

// TC-08a: the host-plane layers, then a user layer that removes one entry and merges
// a map, stacked and previewed as `dsh config show` previews them: the entry is
// gone, the map is merged key by key, and the preview names the layer that supplied
// each entry and each value.
func TestLayerOperations(t *testing.T) {
	cat, err := builtin.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	def := Definition{Name: "ops", Bundles: []string{"admin", "core", "base"}}
	user := "- id: egress\n  remove: true\n- id: logging\n  merge:\n    level: debug\n"
	for name, src := range map[string]Sources{
		"user layer file": {Home: "h", Read: files(map[string]string{UserLayerPath("h"): user})},
		"launcher operations": {Home: "h", Read: files(nil), Launcher: []loader.Op{
			Remove("egress"), mustMerge(t, "logging", map[string]any{"level": "debug"}),
		}},
	} {
		layers, issues, err := Stack(def, src)
		if err != nil || len(issues) > 0 {
			t.Fatalf("%s: stack: %v %v", name, err, issues)
		}
		r, err := Preview(def, layers, config.CheckOptions{Catalog: cat})
		if err != nil || len(r.Issues) > 0 {
			t.Fatalf("%s: preview: %v %v", name, err, r.Issues)
		}
		top := UserLabel
		if src.Launcher != nil {
			top = LauncherLabel
		}
		var ids []string
		for _, e := range r.Tree {
			ids = append(ids, e.ID)
		}
		admin := []string{"logging", "sharing", "session.store"}
		core := []string{"watch", "session.scope", "session.core", "session.views", "session.workdir", "fs.local", "sandbox.policy", "fs.ops", "fs.observe", "agent.registry", "jobs.registry", "tools.registry", "permission.guard", "tools.prompt", "tools.endpoint", "llm.runtime", "agent.driver", "agent.presets", "preset.standard"}
		base := []string{"session.title", "sandbox.local", "mcp.fleet", "skill.registry", "skill.filesystem", "skill.office", "office.libreoffice", "office.service", "plugins"}
		if want := slices.Concat(admin, core, base); !slices.Equal(ids, want) {
			t.Errorf("%s: tree = %v, want %v (egress removed)", name, ids, want)
		}
		if got := string(r.Tree[0].Config); got != `{"destination":"stderr","level":"debug"}` {
			t.Errorf("%s: logging config = %s, want the map merged key by key", name, got)
		}
		for _, tc := range []struct{ id, field, layer string }{
			{"logging", "", BundleLabel + "admin"},
			{"logging", "config.destination", BundleLabel + "admin"},
			{"logging", "config.level", top},
			{"sharing", "config.off", BundleLabel + "admin"},
			{"watch", "", BundleLabel + "core"},
		} {
			if ex, err := r.Explain(tc.id, tc.field); err != nil || ex.Layer != tc.layer {
				t.Errorf("%s: %s %s supplied by %q (%v), want %q", name, tc.id, tc.field, ex.Layer, err, tc.layer)
			}
		}
		if _, err := r.Explain("egress", ""); err == nil {
			t.Errorf("%s: the removed entry is still explained", name)
		}
		owners := map[string]string{}
		for _, e := range r.Entries() {
			owners[e.ID] = e.Layer
			if e.ID == "logging" && !slices.Contains(e.Fields, config.FieldOwner{Field: "config.level", Layer: top}) {
				t.Errorf("%s: logging fields = %v, want config.level by %s", name, e.Fields, top)
			}
		}
		want := map[string]string{}
		for _, id := range admin {
			want[id] = BundleLabel + "admin"
		}
		for _, id := range core {
			want[id] = BundleLabel + "core"
		}
		for _, id := range base {
			want[id] = BundleLabel + "base"
		}
		// P-25: base mounts plugin.host in the group plugins.
		want["plugins"+loader.Separator+"plugin.host"] = BundleLabel + "base"
		if !maps.Equal(owners, want) {
			t.Errorf("%s: entry owners = %v, want %v", name, owners, want)
		}
	}
}

// The operation constructors compose as their file forms do: an insert into a group,
// a merge of a nested map key by key with null deleting a key, and a remove of an
// entry with its children and their ownership records.
func TestLayerOperationConstructors(t *testing.T) {
	low := loader.Layer{Label: BundleLabel + "low", Ops: []loader.Op{Insert("",
		loader.EntryOptions{ID: "g", Group: true},
		loader.EntryOptions{ID: "a", Name: "x.a", Config: json.RawMessage(`{"m":{"x":1,"y":2,"z":3},"k":"v"}`)},
	)}}
	gone := loader.EntryOptions{ID: "c", Name: "x.c", Children: []loader.EntryOptions{{ID: "d", Name: "x.d"}}}
	high := loader.Layer{Label: UserLabel, Ops: []loader.Op{
		Insert("g", loader.EntryOptions{ID: "b", Name: "x.b"}, gone),
		mustMerge(t, "a", map[string]any{"m": map[string]any{"y": 20, "z": nil, "w": 4}}),
		Remove("g" + loader.Separator + "c"),
	}}
	tree, index, issues := loader.Compose([]loader.Layer{low, high})
	if len(issues) > 0 {
		t.Fatalf("issues: %v", issues)
	}
	if len(tree) != 2 || len(tree[0].Children) != 1 || tree[0].Children[0].ID != "b" {
		t.Fatalf("tree = %+v, want g holding only b, and a", tree)
	}
	if got := string(tree[1].Config); got != `{"m":{"x":1,"y":20,"w":4},"k":"v"}` {
		t.Errorf("merged config = %s", got)
	}
	for _, tc := range []struct{ id, field, layer string }{
		{"a", "config.m.x", BundleLabel + "low"},
		{"a", "config.m.y", UserLabel},
		{"a", "config.m.w", UserLabel},
		{"a", "config.k", BundleLabel + "low"},
		{"g" + loader.Separator + "b", "", UserLabel},
	} {
		if owner, _ := index.Owner(tc.id, tc.field); owner != tc.layer {
			t.Errorf("owner of %s %s = %q, want %q", tc.id, tc.field, owner, tc.layer)
		}
	}
	for _, id := range []string{"g" + loader.Separator + "c", "g" + loader.Separator + "c" + loader.Separator + "d"} {
		if owner, ok := index.Owner(id, ""); ok {
			t.Errorf("removed %s is still owned by %q", id, owner)
		}
	}
	if gone.Children[0].ID != "d" || len(high.Ops[0].Entries[1].Children) != 1 {
		t.Error("Insert or Compose changed the entries it was given")
	}
	if _, err := Merge("a", map[string]any{"bad": func() {}}); err == nil {
		t.Error("Merge encoded a value JSON cannot hold")
	}
}

func mustMerge(t *testing.T, id string, patch map[string]any) loader.Op {
	t.Helper()
	op, err := Merge(id, patch)
	if err != nil {
		t.Fatal(err)
	}
	return op
}

//dsh:test DH-T-BOOT-7
func TestStackErrors(t *testing.T) {
	def, _ := Lookup(Web)
	_, _, err := Stack(def, Sources{Home: "h", Overlays: []string{"missing.yml"}, Read: files(nil)})
	if herr.Kind(err) != ReasonBadLayer || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing overlay: %v", err)
	}
	bad := files(map[string]string{UserLayerPath("h"): "{not: [a layer"})
	if _, _, err := Stack(def, Sources{Home: "h", Read: bad}); herr.Kind(err) != ReasonBadLayer {
		t.Errorf("bad user layer: %v", err)
	}
	if _, _, err := Stack(Definition{Name: "x", Bundles: []string{"nope"}}, Sources{Home: "h", Read: files(nil)}); herr.Kind(err) != ReasonBadBundle {
		t.Errorf("missing bundle: %v", err)
	}
}

// TestStackTestkitBundle: the testhook bundle file is read once; absent it is no
// layer, present it is the layer below the profile layer, and any other read
// failure is ReasonBadLayer rather than a stack without it.
func TestStackTestkitBundle(t *testing.T) {
	saved := testkitBundle
	testkitBundle = "testkit.yml"
	t.Cleanup(func() { testkitBundle = saved })
	def, _ := Lookup(Web)
	bundle := filepath.Join(filepath.Dir(UserLayerPath("h")), testkitBundle)
	reads := 0
	counted := func(next ReadFile) ReadFile {
		return func(p string) ([]byte, error) {
			if p == bundle {
				reads++
			}
			return next(p)
		}
	}
	labels := func(layers []loader.Layer) []string {
		var out []string
		for _, l := range layers {
			out = append(out, l.Label)
		}
		return out
	}

	layers, _, err := Stack(def, Sources{Home: "h", Read: counted(files(nil))})
	if err != nil || slices.Contains(labels(layers), TestkitLabel) || reads != 1 {
		t.Errorf("absent: %v, %q, %d reads", err, labels(layers), reads)
	}
	reads = 0
	layers, _, err = Stack(def, Sources{Home: "h", Read: counted(files(map[string]string{bundle: "- insert:\n    - id: p\n      name: x.y\n"}))})
	got := labels(layers)
	at := slices.Index(got, TestkitLabel)
	if err != nil || at < 0 || got[at+1] != ProfileLabel || reads != 1 {
		t.Errorf("present: %v, %q, %d reads", err, got, reads)
	}
	denied := func(p string) ([]byte, error) {
		if p == bundle {
			return nil, fs.ErrPermission
		}
		return nil, fs.ErrNotExist
	}
	if _, _, err := Stack(def, Sources{Home: "h", Read: denied}); herr.Kind(err) != ReasonBadLayer || !errors.Is(err, fs.ErrPermission) {
		t.Errorf("unreadable: %v, want ReasonBadLayer wrapping the permission error", err)
	}
}

// Every embedded bundle parses, and every component it inserts is in the catalogue
// of this binary (bar the carriers on unregistered). A bundle's other operations
// target entries of the bundles below it, so they are checked in their profiles'
// composition (TestBuiltinProfilesCompose), not alone.
func TestBundlesParseAndResolve(t *testing.T) {
	cat, err := builtin.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	for _, d := range append(Definitions(), Builtins()...) {
		for _, b := range d.Bundles {
			used[b] = true
		}
	}
	for _, name := range BundleNames() {
		optional := strings.HasPrefix(name, OptionalPrefix)
		if !used[name] && !optional {
			t.Errorf("bundle %s is used by no profile", name)
		}
		layer, err := Bundle(name)
		if err != nil {
			t.Fatal(err)
		}
		// An x.*.yml bundle is stacked by no shipped profile (M5-TC-56,
		// M5-OPT-1), so it is held to the optional shape here: one insert of one
		// "x." group, disabled.
		if optional {
			if used[name] {
				t.Errorf("optional bundle %s is stacked by a profile", name)
			}
			if len(layer.Ops) == 0 || len(layer.Ops[0].Entries) == 0 || !strings.HasPrefix(layer.Ops[0].Entries[0].ID, OptionalPrefix) {
				t.Errorf("optional bundle %s inserts no %s group", name, OptionalPrefix)
			}
			for _, p := range bundleProblems(layer) {
				t.Errorf("bundle %s: %s", name, p)
			}
		} else if len(OptionalGroups(layer)) > 0 {
			t.Errorf("bundle %s inserts an optional group but is not an x.*.yml bundle", name)
		}
		tree, _, issues := loader.Compose([]loader.Layer{insertsOf(layer)})
		if len(issues) > 0 {
			t.Errorf("bundle %s: %v", name, issues)
		}
		var walk func([]loader.EntryOptions)
		walk = func(entries []loader.EntryOptions) {
			for _, e := range entries {
				if !e.Group {
					if _, err := cat.Lookup(e.Name); err != nil {
						t.Errorf("bundle %s: entry %s: %v", name, e.ID, err)
					}
				}
				walk(e.Children)
			}
		}
		walk(tree)
	}
	for name := range used {
		if !slices.Contains(BundleNames(), name) {
			t.Errorf("bundle %s is not embedded", name)
		}
	}
}

//dsh:test DH-T-BOOT-7
func TestLookupUnknown(t *testing.T) {
	_, err := Lookup("nope")
	if herr.Kind(err) != ReasonUnknown {
		t.Fatalf("err = %v", err)
	}
	d, err := Lookup(Headless)
	if err != nil || d.Limits != DefaultLimits() {
		t.Fatalf("headless = %+v, %v", d, err)
	}
}

// insertsOf is layer with only its root inserts.
func insertsOf(layer loader.Layer) loader.Layer {
	out := loader.Layer{Label: layer.Label}
	for _, op := range layer.Ops {
		if op.Kind == loader.OpInsert && op.ID == "" {
			out.Ops = append(out.Ops, op)
		}
	}
	return out
}

// Speech is default-off: the shipped web profile mounts no x.* entry, and the
// x.speech bundle stacked over it mounts the registry and the composer's
// microphone control, with both providers inserted disabled until the operator
// configures one.
func TestSpeechBundleOptIn(t *testing.T) {
	def, err := Lookup(Web)
	if err != nil {
		t.Fatal(err)
	}
	layers, err := BundleLayers(def)
	if err != nil {
		t.Fatal(err)
	}
	speechEntries := func(tree []loader.EntryOptions) map[string]bool {
		got := map[string]bool{}
		walkEntries(tree, nil, func(e loader.EntryOptions, _ []loader.EntryOptions) {
			if strings.HasPrefix(e.Name, "x.") {
				got[e.Name] = !e.Disabled
			}
		})
		return got
	}
	shipped, _, err := Compose(def, layers)
	if err != nil && herr.Kind(err) != ReasonMissingRequired {
		t.Fatal(err)
	}
	if got := speechEntries(shipped); len(got) != 0 {
		t.Errorf("the shipped web profile mounts %v", got)
	}
	opt, err := Bundle("x.speech")
	if err != nil {
		t.Fatal(err)
	}
	tree, issues, err := Compose(def, append(slices.Clone(layers), opt))
	if err != nil && herr.Kind(err) != ReasonMissingRequired {
		t.Fatal(err)
	}
	if len(issues) > 0 {
		t.Errorf("issues: %v", issues)
	}
	want := map[string]bool{"x.speech": true, "x.speech.command": false, "x.speech.remote": false, "x.voice-input": true}
	if got := speechEntries(tree); !maps.Equal(got, want) {
		t.Errorf("web + x.speech mounts %v, want %v", got, want)
	}
}
