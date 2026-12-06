package catalogs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// Live gathers the Sources from the registries of this build: the build
// catalogue's items, the event registry, the persisted-type inventory, the
// command tree, and the tool registry of a headless launch in a scratch home
// with one agent per shipped preset, so every tool those presets mount is
// declared.
func Live(ctx context.Context) (Sources, error) {
	var s Sources
	for _, set := range builtin.Sets() {
		s.Items = append(s.Items, set...)
	}
	s.Events = event.Default().Types()
	inv, err := store.Inventory(event.Default())
	if err != nil {
		return s, fmt.Errorf("catalogs: inventory: %w", err)
	}
	s.Persisted = store.RenderInventory(inv)
	s.Commands = cli.Reference()
	if s.Tools, err = liveTools(ctx); err != nil {
		return s, err
	}
	return s, nil
}

// probeName is the catalogue item that reads the tool registry once every
// standing agent has started.
const probeName = "x.catalogue-probe"

// liveTools launches the headless profile in-process over a keyless replay
// route, starts one standing agent per shipped preset and returns the tool
// registry's catalogue.
func liveTools(ctx context.Context) ([]tools.Entry, error) {
	root, err := os.MkdirTemp("", "dshcat")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(root)
	homeDir, work, scenario, requests := filepath.Join(root, "h"), filepath.Join(root, "work"), filepath.Join(root, "scenario"), filepath.Join(root, "requests")
	for _, d := range []string{work, scenario, requests} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	if err := writeScenario(scenario); err != nil {
		return nil, err
	}
	owners := make(chan *cordis.Context, 1)
	probe := catalog.Item{Name: probeName, Component: cordis.Define(probeName, func(c *cordis.Context, _ cordis.None) error {
		owners <- c
		return nil
	}, cordis.WithInject(agent.Agents.Name(), tools.Key.Name()))}
	// Each shipped preset is declared again in the overlay under its own id: the
	// headless profile binds its default preset to no tools.
	presets, err := agentpreset.ShippedAll()
	if err != nil {
		return nil, err
	}
	cat, err := catalog.Build(append(builtin.Sets(), []catalog.Item{probe})...)
	if err != nil {
		return nil, err
	}
	text, err := overlayYAML(scenario, requests, work, built(presets, cat))
	if err != nil {
		return nil, err
	}
	overlay := filepath.Join(root, "catalogue.yml")
	if err := os.WriteFile(overlay, []byte(text), 0o600); err != nil {
		return nil, err
	}

	def, err := profile.Lookup(profile.Headless)
	if err != nil {
		return nil, err
	}
	app := launch.NewApp()
	var stderr lockedBuffer
	in, w := io.Pipe()
	defer w.Close()
	opts := boot.Options{
		Request: launch.Request{Args: []string{"dsh", def.Name}, Cwd: work, Home: homeDir, Profile: def.Name, Overlays: []string{overlay}},
		Profile: def,
		Catalog: cat,
		App:     app,
		Stderr:  &stderr,
		Stdio:   &launch.Stdio{In: in, Out: io.Discard},
		// The scratch launch asks no user service manager for a scope.
		UserManager: refuseScopes{},
	}
	done := make(chan int, 1)
	go func() { done <- boot.Process(context.Background(), opts) }()
	defer func() {
		app.Stop(launch.Completed, output.OK)
		select {
		case <-done:
		case <-time.After(60 * time.Second):
		}
	}()

	wait := func(what string, ch <-chan struct{}) error {
		select {
		case <-ch:
			return nil
		case status := <-done:
			return fmt.Errorf("catalogs: the headless launch ended with %d before %s:\n%s", status, what, stderr.String())
		case <-ctx.Done():
			return fmt.Errorf("catalogs: %s: %w:\n%s", what, ctx.Err(), stderr.String())
		}
	}
	var owner *cordis.Context
	mounted := make(chan struct{})
	go func() {
		select {
		case owner = <-owners:
			close(mounted)
		case <-ctx.Done():
		}
	}()
	if err := wait("the probe mounted", mounted); err != nil {
		return nil, err
	}
	if err := wait("ready", app.Ready()); err != nil {
		return nil, err
	}
	reg, err := agent.Agents.Get(owner)
	if err != nil {
		return nil, err
	}
	svc, err := tools.Key.Get(owner)
	if err != nil {
		return nil, err
	}
	// The standing agents start once the launch is ready; each mounts its
	// preset's tools as it starts, and resolving its view waits for them.
	// A preset whose children need a service headless does not mount (the
	// minimal preset's persistent shell needs world.terminal) does not start;
	// the catalogue covers the agents that do, once none has started for 5s.
	stalled, have := time.Now(), -1
	for len(reg.List()) < len(presets) && (have != len(reg.List()) || time.Since(stalled) < 5*time.Second) {
		if n := len(reg.List()); n != have {
			stalled, have = time.Now(), n
		}
		select {
		case status := <-done:
			return nil, fmt.Errorf("catalogs: the headless launch ended with %d before its agents started:\n%s", status, stderr.String())
		case <-ctx.Done():
			return nil, fmt.Errorf("catalogs: %d of %d agents started: %w:\n%s", len(reg.List()), len(presets), ctx.Err(), stderr.String())
		case <-time.After(20 * time.Millisecond):
		}
	}
	if len(reg.List()) == 0 {
		return nil, fmt.Errorf("catalogs: no preset agent started:\n%s", stderr.String())
	}
	return settled(ctx, func() ([]tools.Entry, error) { return collect(ctx, svc, reg.List()) })
}

// collect is the registry's catalogue joined with every agent's tool view: a
// preset's children register their tools in the agent's own scope.
func collect(ctx context.Context, svc tools.Service, agents []agent.Agent) ([]tools.Entry, error) {
	out := svc.Catalogue()
	for _, a := range agents {
		view, err := svc.Resolve(ctx, tools.Target{Agent: a.Ref(), Scope: scope.Of(a.Scope())})
		if err != nil {
			return nil, fmt.Errorf("catalogs: the tool view of %s: %w", a.Ref().Session, err)
		}
		for _, d := range view.Tools() {
			out = append(out, tools.Entry{
				Name: d.Name(), Description: d.Description(), Origin: d.Origin(),
				Reach: d.Reach(), Disclosure: d.Disclosure(), Effects: d.Effects(),
				Fingerprint: d.Input().Fingerprint(), Parameters: d.Schema().Parameters,
			})
		}
		view.Release()
	}
	slices.SortStableFunc(out, func(a, b tools.Entry) int { return strings.Compare(a.Name, b.Name) })
	return slices.CompactFunc(out, func(a, b tools.Entry) bool { return a.Name == b.Name }), nil
}

// settled is read's catalogue once it has not changed for a second: an agent's
// children mount their tools after the agent is listed.
func settled(ctx context.Context, read func() ([]tools.Entry, error)) ([]tools.Entry, error) {
	cat, err := read()
	if err != nil {
		return nil, err
	}
	prev, since := names(cat), time.Now()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		if cat, err = read(); err != nil {
			return nil, err
		}
		if now := names(cat); now != prev {
			prev, since = now, time.Now()
		} else if time.Since(since) >= time.Second {
			return cat, nil
		}
	}
}

func names(es []tools.Entry) string {
	var b strings.Builder
	for _, e := range es {
		b.WriteString(e.Name + "\n")
	}
	return b.String()
}

// writeScenario writes an authored replay scenario with no answers: the
// agents are started, never asked.
func writeScenario(dir string) error {
	head := `{"profile":"headless","input":"catalogue","recording":"authored","route":"replay","model":"replay"}` + "\n"
	log := `{"dsh_export":1,"session":{"id":"<session:1>","created_at":"<time>","cwd":"<workspace>","preset":"standard"},"inherited":0}` + "\n"
	return errors.Join(os.WriteFile(filepath.Join(dir, "scenario.json"), []byte(head), 0o600),
		os.WriteFile(filepath.Join(dir, "session.jsonl"), []byte(log), 0o600))
}

// overlayYAML inserts the replay route, the probe and the presets, each under
// the id "catalogue-<id>", and declares one fresh standing agent per preset.
func overlayYAML(scenario, requests, work string, presets []agentpreset.Declaration) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, `- insert:
    - id: replay
      name: llm.replay
      config:
        scenario: %s
        requests: %s
        route: replay
        model: replay
    - id: catalogue-probe
      name: %s
`, quote(scenario), quote(requests), probeName)
	for _, p := range presets {
		p.ID, p.Extends = presetID(p.ID), ""
		cfg, err := json.Marshal(p)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "    - id: %s\n      name: agent.preset\n      config: %s\n", quote("preset."+p.ID), cfg)
	}
	b.WriteString("- id: agent.driver\n  merge:\n    agents:\n")
	for _, p := range presets {
		fmt.Fprintf(&b, `      - label: %s
        start: fresh
        preset: %s
        dir: %s
        model: {route: replay, model: replay}
`, quote(presetID(p.ID)), quote(presetID(p.ID)), quote(work))
	}
	return b.String(), nil
}

func presetID(id string) string { return "catalogue-" + id }

// built are presets without the children whose component this build does not
// contain (the release build has no shellexec.tools; R-10 of DSH-M2-GAPS).
func built(presets []agentpreset.Declaration, cat *catalog.Catalog) []agentpreset.Declaration {
	out := make([]agentpreset.Declaration, 0, len(presets))
	for _, p := range presets {
		children := map[string]*agentpreset.Child{}
		for key, ch := range p.Children {
			name := key
			if ch != nil && ch.Component != "" {
				name = ch.Component
			}
			name, _, _ = strings.Cut(name, "@")
			if _, err := cat.Lookup(name); err == nil {
				children[key] = ch
			}
		}
		p.Children = children
		out = append(out, p)
	}
	return out
}

// quote is s as a JSON string, which is also a YAML scalar.
func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// refuseScopes refuses every delegated scope, so the process provider of the
// scratch launch keeps its own tracking.
type refuseScopes struct{}

func (refuseScopes) DelegateScope(context.Context, string, int) error {
	return errors.New("catalogs: no user service manager for a catalogue launch")
}

// lockedBuffer is the launch's diagnostic stream, written by its fibers.
type lockedBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
