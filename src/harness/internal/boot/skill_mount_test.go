package boot

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// DH-D-CONTEXT-8 (C106): the shipped web tree mounts skill.registry,
// skill.filesystem and skill.office top-level (base.yml), so a top-level probe
// -- the realm host.routes answers completions/skill in -- finds one registry
// that lists the project's skill over the launch home's skill of the same
// name, the home's other skill, and the empty Office and plugin seams.
//
//dsh:test DH-T-CONTEXT-19
func TestShippedTreeMountsTheSkillCatalogue(t *testing.T) {
	var def profile.Definition
	for _, d := range profile.Definitions() {
		if d.Name == profile.Web {
			def = d
		}
	}
	found := make(chan skill.Registry, 1)
	probe := catalog.Item{Name: "x.skill-probe", Component: cordis.Define("x.skill-probe", func(ctx *cordis.Context, _ cordis.None) error {
		reg, err := skill.Key.Get(ctx)
		if err == nil {
			found <- reg
		}
		return err
	}, cordis.WithInject(skill.Key.Name()))}

	homeDir := shortHome(t)
	project := t.TempDir()
	temphome.Write(t, filepath.Join(project, ".git", "HEAD"), "ref: refs/heads/main\n")
	temphome.Write(t, filepath.Join(project, ".dsh", "skills", "review", "SKILL.md"), "---\ndescription: project review\n---\nproject\n")
	wd := filepath.Join(project, "src")
	if err := os.MkdirAll(wd, 0o755); err != nil {
		t.Fatal(err)
	}

	overlay := filepath.Join(filepath.Dir(homeDir), "route.yml")
	// The ~/.agents root is a temporary directory, so no skill of the
	// operator's own reaches the assertions below.
	agents := t.TempDir()
	temphome.Write(t, filepath.Join(agents, "skills", "fmt.md"), "---\ndescription: agents fmt\n---\nfmt\n")
	temphome.Write(t, overlay, routeOverlay(def.Name)+"- insert:\n    - id: probe\n      name: x.skill-probe\n"+
		"- id: skill.filesystem\n  name: skill.filesystem\n  merge:\n    agentsHome: '"+agents+"'\n")
	cat, err := catalog.Build(append(builtin.Sets(), []catalog.Item{fakeRouteItem(t), probe})...)
	if err != nil {
		t.Fatal(err)
	}
	var tree []loader.EntryOptions
	app := launch.NewApp()
	var stderr testkit.Buffer
	opts := Options{
		Request: launch.Request{Args: []string{"dsh", def.Name}, Cwd: filepath.Dir(homeDir), Home: homeDir, Profile: def.Name, Overlays: []string{overlay}},
		Profile: def, Catalog: cat, Steps: composedSteps{tree: &tree}, App: app, Stderr: &stderr,
	}
	done := runJoined(t, app, func() int { return Process(context.Background(), opts) })
	select {
	case <-app.Ready():
	case status := <-done:
		t.Fatalf("web ended with %d before ready:\n%s", status, stderr.String())
	case <-time.After(60 * time.Second):
		t.Fatalf("web never reached ready:\n%s", stderr.String())
	}
	defer func() {
		app.Stop(launch.Completed, output.OK)
		if status := <-done; status != output.OK {
			t.Errorf("web stopped with %d:\n%s", status, stderr.String())
		}
	}()

	var reg skill.Registry
	select {
	case reg = <-found:
	case <-time.After(10 * time.Second):
		t.Fatalf("the host realm holds no skill registry; entries %v:\n%s", entryIDs(tree), stderr.String())
	}
	// Written once the host is up: the home must be private at launch, and the
	// catalogue lists a directory afresh at each snapshot past its MaxAge.
	temphome.Write(t, filepath.Join(homeDir, "skills", "review.md"), "---\ndescription: user review\n---\nuser\n")
	temphome.Write(t, filepath.Join(homeDir, "skills", "lint.md"), "---\ndescription: user lint\n---\nlint\n")
	got, err := reg.Snapshot(t.Context(), skill.View{Dir: wd})
	if err != nil {
		t.Fatal(err)
	}
	classes := map[string]skill.Class{}
	for _, e := range got.Entries {
		classes[e.Name] = e.Class
	}
	// The four embedded Office skills ship in the binary (H-11).
	for _, n := range []string{"office", "office-docx", "office-xlsx", "office-pptx"} {
		if classes[n] != skill.ClassEmbedded {
			t.Fatalf("entries %v, want the Office skill %s embedded", classes, n)
		}
	}
	if classes["review"] != skill.ClassProject || classes["lint"] != skill.ClassUser || classes["fmt"] != skill.ClassUser || len(classes) != 7 {
		t.Fatalf("entries %v, want review from the project, lint and fmt from the user, and the Office skills", classes)
	}
	if len(got.Shadowed) != 1 || got.Shadowed[0].Class != skill.ClassUser || got.Shadowed[0].ShadowedBy != skill.ClassProject {
		t.Fatalf("shadowed %+v, want the user's review under the project's", got.Shadowed)
	}
	names := map[string]bool{}
	for _, p := range got.Providers {
		names[p.Name] = p.State == skill.StateOK
	}
	for _, n := range []string{"skill.filesystem/project", "skill.filesystem/user", "skill.embedded", "skill.office"} {
		if !names[n] {
			t.Errorf("provider %s is not registered and ok: %+v", n, got.Providers)
		}
	}
}
