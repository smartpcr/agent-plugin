package builtin_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
)

// DH-D-BUNDLE-9: the script preset checks clean over the release catalogue, and
// it is standard plus the script-calling mode.
func TestShippedPresetsLoadOverTheCatalogue(t *testing.T) {
	cat, err := builtin.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	decls, err := agentpreset.ShippedAll()
	if err != nil {
		t.Fatal(err)
	}
	// standard's shell children are built with testhook only (DSH-M2-GAPS R-10),
	// so the release check is that script adds no issue of its own; minimal's
	// persistent shell is in the release catalogue, so minimal has none at all.
	for _, is := range agentpreset.Validate(agentpreset.Config{Default: agentpreset.Standard}, decls, cat) {
		if strings.HasPrefix(is.String(), "preset script") {
			t.Errorf("script.yml: %v", is)
		}
		if strings.HasPrefix(is.String(), "preset minimal") {
			t.Errorf("minimal.yml: %v", is)
		}
	}
	script, err := agentpreset.Shipped("script")
	if err != nil {
		t.Fatal(err)
	}
	var children []string
	for name := range script.Children {
		children = append(children, name)
	}
	if script.Extends != agentpreset.Standard || !slices.Equal(children, []string{"program.mode"}) {
		t.Fatalf("script = extends %q, children %v; want standard plus program.mode", script.Extends, children)
	}
}

// M5-TC-19, DH-D-BUNDLE-10 (C198): creator.yml composes to testdata/creator.golden:
// standard's children, its persona extended by one sentence, plus
// boot.plugins.tool and the embedded harness-docs skill. It checks clean over the
// release catalogue, and everything else equals standard's composition.
func TestCreatorPresetComposition(t *testing.T) {
	cat, err := builtin.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	decls, err := agentpreset.ShippedAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, is := range agentpreset.Validate(agentpreset.Config{Default: agentpreset.Standard}, decls, cat) {
		if strings.HasPrefix(is.String(), "preset creator") {
			t.Errorf("creator.yml: %v", is)
		}
	}
	creator, err := agentpreset.Compose(decls, "creator")
	if err != nil {
		t.Fatal(err)
	}
	std, err := agentpreset.Compose(decls, agentpreset.Standard)
	if err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	for _, key := range slices.Sorted(maps.Keys(creator)) {
		c := creator[key]
		fmt.Fprintf(&sb, "%s component=%s", key, c.Component)
		if c.Disabled {
			sb.WriteString(" disabled")
		}
		if len(c.Config) > 0 {
			fmt.Fprintf(&sb, " config=%s", c.Config)
		}
		sb.WriteByte('\n')
	}
	golden.Assert(t, "creator", sb.String())

	added := map[string]string{"boot.plugins.tool": "boot.plugins.tool", "harness-docs": builtin.SkillHarnessDocsName}
	for key, component := range added {
		if _, inStd := std[key]; inStd {
			t.Errorf("standard already has %s", key)
		}
		if got := creator[key].Component; got != component {
			t.Errorf("creator %s component = %q, want %q", key, got, component)
		}
	}
	for key, c := range std {
		got, ok := creator[key]
		switch {
		case !ok:
			t.Errorf("creator drops standard's %s", key)
		case key == "persona":
			var sp, cp struct{ Prefix string }
			if json.Unmarshal(c.Config, &sp) != nil || json.Unmarshal(got.Config, &cp) != nil ||
				!strings.HasPrefix(cp.Prefix, sp.Prefix+" ") || len(cp.Prefix) == len(sp.Prefix)+1 {
				t.Errorf("creator persona %q does not extend standard's %q by a sentence", cp.Prefix, sp.Prefix)
			}
		case !reflect.DeepEqual(got, c):
			t.Errorf("creator %s = %+v, want standard's %+v", key, got, c)
		}
	}
	if len(creator) != len(std)+len(added) {
		t.Errorf("creator has %d children, want standard's %d plus %d", len(creator), len(std), len(added))
	}
}
