package boot

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/featureguide"
)

// Scenario "Feature guide cannot enable" (DH-D-XMISC-5, C233): a headless
// launch, which has no reload and so no running plugins configuration, stacks
// both optional bundles, as the build embeds them (profile.Bundle; no committed
// file is read), with x.feature-guide switched on, and starts one standing
// agent on the default preset, given the shipped standard preset's children. The
// tool view of that agent and every registered tool are listed: none is named
// for enabling or offers an enable action, and plugin_manager, the tool over the
// plugins listing, is not in the view. The
// model loads optional-features from the composed tree; its text names
// `dsh plugin enable` and the guide on and the translation bundle off.
func TestFeatureGuideCannotEnable(t *testing.T) {
	def, err := profile.Lookup(profile.Headless)
	if err != nil {
		t.Fatal(err)
	}
	var tree []loader.EntryOptions
	opts, homeDir := launchOptions(t, def, &tree)
	workdir := filepath.Join(filepath.Dir(homeDir), "work")
	temphome.Write(t, filepath.Join(workdir, ".keep"), "")
	owners := make(chan *cordis.Context, 1)
	probe := catalog.Item{Name: "x.owner", Component: cordis.Define("x.owner", func(ctx *cordis.Context, _ cordis.None) error {
		owners <- ctx
		return nil
	}, cordis.WithInject(agent.Agents.Name(), tools.Key.Name(), skill.Key.Name()))}
	if opts.Catalog, err = catalog.Build(opts.Catalog.Items(), []catalog.Item{probe}); err != nil {
		t.Fatal(err)
	}
	var ops []loader.Op
	for _, name := range []string{"x.reasoning-translation", "x.feature-guide"} {
		b, err := profile.Bundle(name)
		if err != nil {
			t.Fatal(err)
		}
		ops = append(ops, b.Ops...)
	}
	bundles, err := config.YAML.EncodeLayer(nil, ops)
	if err != nil {
		t.Fatal(err)
	}
	var layer strings.Builder
	layer.Write(bundles)
	// The kernel's standard declaration holds no tool; the shipped standard
	// preset's children (presets/standard.yml) that this build's catalogue holds
	// are merged in, so the agent has the default agent's tools.
	standard, err := agentpreset.Shipped(agentpreset.Standard)
	if err != nil {
		t.Fatal(err)
	}
	for key, c := range standard.Children {
		name, _, _ := strings.Cut(key, "@")
		if c != nil && c.Component != "" {
			name = c.Component
		}
		if _, err := opts.Catalog.Lookup(name); err != nil {
			delete(standard.Children, key)
		}
	}
	children, err := json.Marshal(standard.Children)
	if err != nil {
		t.Fatal(err)
	}
	layer.WriteString(`- id: x.feature-guide
  disabled: false
- id: preset.standard
  merge:
    children: ` + string(children) + `
- insert:
    - id: owner
      name: x.owner
- id: agent.driver
  merge:
    agents:
      - label: guided
        start: fresh
        dir: ` + quote(t, workdir) + `
        model: {route: ` + string(fakeRoute) + `}
`)
	overlay := homeDir + "-guide.yml"
	temphome.Write(t, overlay, layer.String())
	opts.Request.Overlays = append(opts.Request.Overlays, overlay)

	app := launch.NewApp()
	var stderr testkit.Buffer
	opts.App, opts.Stderr = app, &stderr
	in, w := io.Pipe()
	t.Cleanup(func() { w.Close() })
	opts.Stdio = &launch.Stdio{In: in, Out: io.Discard}
	done := runJoined(t, app, func() int { return Process(context.Background(), opts) })
	defer func() {
		app.Stop(launch.Completed, output.OK)
		select {
		case <-done:
		case <-time.After(60 * time.Second):
			t.Errorf("headless did not stop:\n%s", stderr.String())
		}
	}()
	var owner *cordis.Context
	select {
	case owner = <-owners:
	case status := <-done:
		t.Fatalf("headless ended with %d before the probe mounted:\n%s", status, stderr.String())
	case <-time.After(60 * time.Second):
		t.Fatalf("the probe never mounted:\n%s", stderr.String())
	}
	reg, err := agent.Agents.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = procwait.Poll(ctx, func() bool { return len(reg.List()) >= 1 })
	agents := reg.List()
	if len(agents) != 1 {
		t.Fatalf("%d agents, want the standing one:\n%s", len(agents), stderr.String())
	}
	ts, err := tools.Key.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	a := agents[0]
	// The preset's tool children mount after the agent is listed.
	var view tools.StepView
	_ = procwait.Poll(ctx, func() bool {
		if view != nil {
			view.Release()
		}
		if view, err = ts.Resolve(ctx, tools.Target{Agent: a.Ref(), Scope: scope.Of(a.Scope())}); err != nil {
			t.Fatal(err)
		}
		return len(view.Tools()) > 0
	})
	defer view.Release()
	var names []string
	for _, d := range view.Tools() {
		names = append(names, d.Name())
		if strings.Contains(strings.ToLower(d.Name()), "enable") || strings.Contains(string(d.Schema().Parameters), `"enable"`) {
			t.Errorf("tool %s offers enabling: %s", d.Name(), d.Schema().Parameters)
		}
		if d.Name() == "plugin_manager" {
			t.Error("plugin_manager is in the default agent's view")
		}
	}
	if !slices.Contains(names, "skill") {
		t.Fatalf("the default agent's view %v lacks skill, the tool the model loads optional-features with", names)
	}
	for _, e := range ts.Catalogue() {
		if strings.Contains(strings.ToLower(e.Name), "enable") || strings.Contains(string(e.Parameters), `"enable"`) {
			t.Errorf("registered tool %s offers enabling: %s", e.Name, e.Parameters)
		}
	}
	skills, err := skill.Key.Get(owner)
	if err != nil {
		t.Fatal(err)
	}
	d, err := skills.Load(ctx, skill.View{}, featureguide.SkillName, skill.ByModel)
	if err != nil {
		t.Fatalf("the model cannot load %s on a launch without reload: %v", featureguide.SkillName, err)
	}
	for _, want := range []string{"dsh plugin enable", "x.feature-guide (on)", "x.reasoning-translation (off)"} {
		if !strings.Contains(d.Body.Text, want) {
			t.Errorf("the body does not hold %q:\n%s", want, d.Body.Text)
		}
	}
	// The text in each language, rendered in memory: every enable command names
	// a shipped profile right after `enable`.
	for _, lang := range []string{"en", "zh"} {
		text := featureguide.Body(featureguide.Rows(featureguide.Tree(tree), lang))
		commands := strings.Split(text, "dsh plugin enable")[1:]
		if len(commands) == 0 {
			t.Errorf("%s: the text names no enable command", lang)
		}
		for _, after := range commands {
			rest, ok := strings.CutPrefix(after, " --profile ")
			if name, _, _ := strings.Cut(rest, " "); !ok || !slices.Contains(profile.Names(), name) {
				t.Errorf("%s: `dsh plugin enable%.40s` names no profile", lang, after)
			}
		}
		for _, name := range []string{profile.Web, profile.Headless} {
			if want := "dsh plugin enable --profile " + name + " x.reasoning-translation"; !strings.Contains(text, want) {
				t.Errorf("%s: the text does not hold %q", lang, want)
			}
		}
	}
	t.Logf("the default agent's tools: %v", names)
}
