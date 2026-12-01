package boot

import (
	"context"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// c3Members are the members K14 of DSH-M2-GAPS mounts in every profile: the fold
// registry and cycle C-3 (DH-S-12).
var c3Members = []string{builtin.ViewsName, "session.workdir", "fs.local", "fs.ops", "sandbox.policy"}

// K14, G6 of DSH-M2-GAPS: the release catalogue (no build tags) plus the keyless
// fake route boots the headless profile through boot.Process; the composed tree
// mounts session.views and the C-3 members, none disabled, a probe item reads
// session.views, and the run stops with status 0.
func TestReleaseHeadlessBootMountsC3Members(t *testing.T) {
	def, err := profile.Lookup(profile.Headless)
	if err != nil {
		t.Fatal(err)
	}
	var tree []loader.EntryOptions
	opts, homeDir := launchOptions(t, def, &tree)
	probed := make(chan error, 1)
	probe := catalog.Item{Name: "x.probe", Component: cordis.Define("x.probe", func(ctx *cordis.Context, _ cordis.None) error {
		reg, err := views.Key.Get(ctx)
		if err == nil && reg == nil {
			err = context.Canceled
		}
		probed <- err
		return nil
	}, cordis.WithInject(views.Key.Name()))}
	if opts.Catalog, err = catalog.Build(opts.Catalog.Items(), []catalog.Item{probe}); err != nil {
		t.Fatal(err)
	}
	overlay := homeDir + "-probe.yml"
	temphome.Write(t, overlay, "- insert:\n    - id: probe\n      name: x.probe\n")
	opts.Request.Overlays = append(opts.Request.Overlays, overlay)

	app := launch.NewApp()
	var stderr testkit.Buffer
	opts.App, opts.Stderr = app, &stderr
	in, w := io.Pipe()
	t.Cleanup(func() { w.Close() })
	opts.Stdio = &launch.Stdio{In: in, Out: io.Discard}
	done := runJoined(t, app, func() int { return Process(context.Background(), opts) })
	select {
	case <-app.Ready():
	case status := <-done:
		t.Fatalf("headless ended with %d before ready:\n%s", status, stderr.String())
	case <-time.After(60 * time.Second):
		t.Fatalf("headless never reached ready:\n%s", stderr.String())
	}
	select {
	case err := <-probed:
		if err != nil {
			t.Errorf("the probe could not read %s: %v", views.Key.Name(), err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the probe never mounted")
	}
	mounted := map[string]bool{}
	var walk func([]loader.EntryOptions)
	walk = func(es []loader.EntryOptions) {
		for _, e := range es {
			if !e.Disabled && e.DisabledExpr == "" {
				mounted[e.Name] = true
			}
			walk(e.Children)
		}
	}
	walk(tree)
	for _, name := range c3Members {
		if !mounted[name] {
			t.Errorf("the headless tree does not mount %s", name)
		}
	}
	app.Stop(launch.Completed, output.OK)
	select {
	case status := <-done:
		if status != output.OK {
			t.Fatalf("headless stopped with %d, want %d:\n%s", status, output.OK, stderr.String())
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("headless did not stop:\n%s", stderr.String())
	}
}

// K13, K14: the core composition (not launchable through profile.Lookup) carries
// the C-3 members and the standard preset's instruction files child, statically,
// and every profile still passes the coverage check over the release catalogue.
func TestReleaseCoreCompositionCarriesC3Members(t *testing.T) {
	defs := profile.Definitions()
	i := slices.IndexFunc(defs, func(d profile.Definition) bool { return d.Name == profile.Core })
	if i < 0 {
		t.Fatal("no core definition")
	}
	mounted, err := profile.Mounted(defs[i : i+1])
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range append(slices.Clone(c3Members), builtin.InstructionsName) {
		if len(mounted[name]) == 0 {
			t.Errorf("core does not mount %s (mounted: %v)", name, mounted)
		}
	}
	cat, err := builtin.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, it := range cat.Items() {
		names = append(names, it.Name)
	}
	if err := profile.Coverage(names); err != nil {
		t.Fatal(err)
	}
}

// INV-G1: no shipped profile mounts a model route; a layer inserts one.
func TestReleaseProfilesMountNoModelRoute(t *testing.T) {
	mounted, err := profile.Mounted(profile.Definitions())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"llm.replay", builtin.ClaudeCodeName, builtin.DeepSeekName,
		builtin.OpenAIChatName, builtin.OpenAIResponsesName, builtin.GeminiName} {
		if where := mounted[name]; len(where) > 0 {
			t.Errorf("%s is mounted by %v", name, where)
		}
	}
}
