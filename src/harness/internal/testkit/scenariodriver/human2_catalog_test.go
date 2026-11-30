//go:build testhook

package scenariodriver

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
)

// Against the testhook catalogue the guarded gate's dsh is built with, every
// entry the HUMAN-2 layers insert resolves to a component and its config
// decodes, in each profile the scenario launches.
func TestHuman2LayersResolveInTheTesthookCatalogue(t *testing.T) {
	cat, err := builtin.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	home, empty := t.TempDir(), t.TempDir()
	if err := WriteHuman2Layers(home, "claude-sonnet-4-5", filepath.Join(t.TempDir(), "marks")); err != nil {
		t.Fatal(err)
	}
	issues := func(def profile.Definition, home string) []string {
		layers, _, err := profile.Stack(def, profile.Sources{Home: home})
		if err != nil {
			t.Fatal(err)
		}
		r, _ := profile.Preview(def, layers, config.CheckOptions{Catalog: cat})
		out := []string{}
		for _, i := range r.Issues {
			out = append(out, i.Error())
		}
		return out
	}
	for _, name := range []string{profile.SDK, profile.Web, profile.Headless} {
		def, err := profile.Lookup(name)
		if err != nil {
			t.Fatal(err)
		}
		before := issues(def, empty)
		for _, s := range issues(def, home) {
			if !slices.Contains(before, s) {
				t.Errorf("%s: the HUMAN-2 layers add an issue: %s", name, s)
			}
		}
	}
}
