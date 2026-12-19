package builtin_test

import (
	"context"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/harnessdocs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
)

// DH-D-BUNDLE-10: agentpreset builds a changed preset's new revision before it
// retires the old one, so two revisions mounting the real skill.harness-docs
// overlap over one skill registry. The replacement must not be broken by the
// registry refusing a second provider of one name, harness-docs stays listed
// through the reload, and the provider leaves once no revision holds it.
func TestHarnessDocsSurvivesAPresetRevision(t *testing.T) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	reg := skill.New(skill.Default(), nil)
	if _, err := skill.Key.Provide(root, skill.Registry(reg)); err != nil {
		t.Fatal(err)
	}
	full, err := builtin.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	item, err := full.Lookup(builtin.SkillHarnessDocsName)
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Build([]catalog.Item{item})
	if err != nil {
		t.Fatal(err)
	}
	presets, err := agentpreset.New(root, agentpreset.Options{Catalogue: cat, Scopes: scope.NewTable(root), Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	listed := func() bool {
		c, err := reg.Snapshot(context.Background(), skill.View{Dir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(c.Providers, func(p skill.ProviderStatus) bool { return p.Name == harnessdocs.Name })
	}
	load := func(key string) agentpreset.Info {
		t.Helper()
		if err := presets.Load(agentpreset.Config{Default: "creator"}, []agentpreset.Declaration{{ID: "creator",
			Children: map[string]*agentpreset.Child{key: {Component: builtin.SkillHarnessDocsName}}}}); err != nil {
			t.Fatal(err)
		}
		in, err := presets.Resolve("")
		if err != nil {
			t.Fatal(err)
		}
		if in.Broken != "" {
			t.Fatalf("revision %d is broken: %s", in.Revision, in.Broken)
		}
		if !listed() {
			t.Fatalf("revision %d: %s is not registered", in.Revision, harnessdocs.Name)
		}
		return in
	}

	// A lease keeps revision 1 mounted while revision 2 is built and goes live.
	load("harness-docs")
	lease, err := presets.Acquire(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if in := load("harness-docs@two"); in.Revision != 2 {
		t.Fatalf("reload kept revision %d", in.Revision)
	}
	lease.Release()
	if !listed() {
		t.Fatal("retiring revision 1 took harness-docs from revision 2")
	}
	if in := load("harness-docs@three"); in.Revision != 3 {
		t.Fatalf("reload kept revision %d", in.Revision)
	}
	root.Dispose()
	if listed() {
		t.Fatal("harness-docs outlived every revision")
	}
}
