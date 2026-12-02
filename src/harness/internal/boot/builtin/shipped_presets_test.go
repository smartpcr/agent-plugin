package builtin_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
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
	// standard's and minimal's shell children are built with testhook only
	// (DSH-M2-GAPS R-10), so the release check is that script and minimal add no
	// other issue of their own.
	for _, is := range agentpreset.Validate(agentpreset.Config{Default: agentpreset.Standard}, decls, cat) {
		if strings.HasPrefix(is.String(), "preset script") {
			t.Errorf("script.yml: %v", is)
		}
		if s := is.String(); strings.HasPrefix(s, "preset minimal") && !strings.HasPrefix(s, "preset minimal.children.shell:") {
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
