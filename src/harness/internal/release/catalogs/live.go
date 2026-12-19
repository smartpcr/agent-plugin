package catalogs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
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
	shtools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal/shellpty"
)

// Live gathers the Sources from the registries of this build: the build
// catalogue's items, the event registry, the persisted-type inventory, the
// command tree, and the tool registry of a headless launch in a scratch home
// with one agent per shipped preset, so every tool those presets mount is
// declared. Each extra item is mounted as one more top-level entry of that
// launch (a fixture composition's tool, in the gate test, or an optional item
// of the build catalogue, mounted by its name); it is not listed among the
// configuration items.
func Live(ctx context.Context, extra ...catalog.Item) (Sources, error) {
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
	if s.Tools, err = liveTools(ctx, extra); err != nil {
		return s, err
	}
	return s, nil
}

// probeName is the catalogue item that reads the tool registry once every
// standing agent has started.
const probeName = "x.catalogue-probe"

// liveTools launches the headless profile in-process over a keyless replay
// route, starts one standing agent per shipped preset and returns the tool
// registry's catalogue. Every preset's agent must start: a preset that does
// not is an error naming its health, never a shorter catalogue.
func liveTools(ctx context.Context, extra []catalog.Item) (out []tools.Entry, err error) {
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
	}, cordis.WithInject(agent.Agents.Name(), tools.Key.Name(), agentpreset.Key.Name()))}
	// Each shipped preset is declared again in the overlay under its own id: the
	// headless profile binds its default preset to no tools.
	presets, err := agentpreset.ShippedAll()
	if err != nil {
		return nil, err
	}
	// An extra item the build catalogue already declares (an optional family's
	// item) is mounted by name, not declared again.
	inBuild := map[string]bool{}
	for _, set := range builtin.Sets() {
		for _, it := range set {
			inBuild[it.Name] = true
		}
	}
	added := []catalog.Item{probe}
	for _, it := range extra {
		if !inBuild[it.Name] {
			added = append(added, it)
		}
	}
	cat, err := catalog.Build(append(builtin.Sets(), added)...)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(extra))
	for i, it := range extra {
		names[i] = it.Name
	}
	if presets, err = perBackend(built(presets, cat)); err != nil {
		return nil, err
	}
	text, err := overlayYAML(scenario, requests, work, presets, names)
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
	l := start(func() int { return boot.Process(context.Background(), opts) },
		func() { app.Stop(launch.Completed, output.OK) }, stderr.String, shutdownTimeout)
	defer func() { err = errors.Join(err, l.end()) }()

	var owner *cordis.Context
	mounted := make(chan struct{})
	go func() {
		select {
		case owner = <-owners:
			close(mounted)
		case <-ctx.Done():
		}
	}()
	if err := l.wait(ctx, "the probe mounted", mounted); err != nil {
		return nil, err
	}
	if err := l.wait(ctx, "ready", app.Ready()); err != nil {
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
	declared, err := agentpreset.Key.Get(owner)
	if err != nil {
		return nil, err
	}
	// The standing agents start once the launch is ready; each mounts its
	// preset's tools as it starts, and resolving its view waits for them.
	started := make(chan struct{})
	go func() {
		defer close(started)
		for len(reg.List()) < len(presets) {
			select {
			case <-ctx.Done():
				return
			case <-l.finished:
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}()
	agents, cancel := context.WithTimeout(ctx, agentsTimeout)
	defer cancel()
	err = l.wait(agents, "every preset's agent started", started)
	if err == nil && len(reg.List()) < len(presets) {
		err = errors.New("catalogs: the headless launch ended before every preset's agent started")
	}
	if err != nil {
		return nil, fmt.Errorf("%w\n%d of %d preset agents started; preset health: %s", err, len(reg.List()), len(presets), health(declared.List()))
	}
	return settled(ctx, func() ([]tools.Entry, error) { return collect(ctx, svc, reg.List()) })
}

// agentsTimeout bounds the wait for the standing agents; shutdownTimeout the
// wait for the launch to end once stopped.
var agentsTimeout, shutdownTimeout = 90 * time.Second, 60 * time.Second

// health names each catalogue preset that is broken, with its reason.
func health(infos []agentpreset.Info) string {
	var b []string
	for _, i := range infos {
		if strings.HasPrefix(i.ID, presetID("")) && i.Broken != "" {
			b = append(b, i.ID+": "+i.Broken)
		}
	}
	if len(b) == 0 {
		return "none broken"
	}
	return strings.Join(b, "; ")
}

// launched is one in-process launch: its exit status is kept once it ends, so
// every waiter and the shutdown see it.
type launched struct {
	finished chan struct{}
	status   int
	reported bool
	stop     func()
	diag     func() string
	timeout  time.Duration
}

// start runs process on its own goroutine; stop asks it to end and diag reads
// its diagnostics for an error.
func start(process func() int, stop func(), diag func() string, timeout time.Duration) *launched {
	l := &launched{finished: make(chan struct{}), stop: stop, diag: diag, timeout: timeout}
	go func() {
		l.status = process()
		close(l.finished)
	}()
	return l
}

// wait is nil once ch closes, or an error when the launch ends first or ctx
// ends.
func (l *launched) wait(ctx context.Context, what string, ch <-chan struct{}) error {
	select {
	case <-ch:
		return nil
	case <-l.finished:
		l.reported = true
		return fmt.Errorf("catalogs: the headless launch ended with %d before %s:\n%s", l.status, what, l.diag())
	case <-ctx.Done():
		return fmt.Errorf("catalogs: %s: %w:\n%s", what, ctx.Err(), l.diag())
	}
}

// end stops the launch and waits for it: an error when it does not end within
// the timeout or ends with a status other than OK not already reported.
func (l *launched) end() error {
	l.stop()
	select {
	case <-l.finished:
	case <-time.After(l.timeout):
		return fmt.Errorf("catalogs: the headless launch did not stop within %s:\n%s", l.timeout, l.diag())
	}
	if l.status != output.OK && !l.reported {
		return fmt.Errorf("catalogs: the headless launch stopped with %d:\n%s", l.status, l.diag())
	}
	return nil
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
				Fingerprint: d.Input().Fingerprint(), Parameters: d.Schema().Parameters, Hosts: d.HostsScripts(),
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

// overlayYAML inserts the replay route, the probe, the extra items and the
// presets, each under the id "catalogue-<id>" with its extends remapped the
// same way, and declares one fresh standing agent per preset. It also mounts
// the services the minimal bundle mounts for its preset's children (the
// attachment store of read_image and the terminal host of the persistent shell;
// base already mounts sandbox.local), so the minimal composition's tools are
// registered too.
func overlayYAML(scenario, requests, work string, presets []agentpreset.Declaration, extra []string) (string, error) {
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
    - id: storage.attachments
      name: storage.attachments
    - id: terminal.service
      name: terminal.service
`, quote(scenario), quote(requests), probeName)
	for _, name := range extra {
		fmt.Fprintf(&b, "    - id: %s\n      name: %s\n", quote(name), quote(name))
	}
	for _, p := range presets {
		p.ID = presetID(p.ID)
		if p.Extends != "" {
			p.Extends = presetID(p.Extends)
		}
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

// perBackend declares each preset whose persistent shell picks its backend by
// the operating system once per backend, under "<id>-<backend>" with the
// backend fixed, so the tools catalogue names the shell tool of every system
// the preset ships for (pwsh on Windows, bash elsewhere) whichever system
// generates it. A backend's shell program is looked up only when a shell
// starts, which the catalogue launch never does.
func perBackend(presets []agentpreset.Declaration) ([]agentpreset.Declaration, error) {
	var out []agentpreset.Declaration
	for _, p := range presets {
		key, cfg := "", map[string]any{}
		for _, k := range slices.Sorted(maps.Keys(p.Children)) {
			ch := p.Children[k]
			if ch == nil || ch.Component != shtools.PersistentName {
				continue
			}
			if err := json.Unmarshal(ch.Config, &cfg); err != nil {
				return nil, fmt.Errorf("catalogs: preset %s child %s: %w", p.ID, k, err)
			}
			if b, _ := cfg["backend"].(string); strings.Contains(b, "${{") {
				key = k
				break
			}
		}
		if key == "" {
			out = append(out, p)
			continue
		}
		for _, d := range []shellpty.Dialect{shellpty.Bash, shellpty.Pwsh} {
			cfg["backend"] = string(d)
			raw, err := json.Marshal(cfg)
			if err != nil {
				return nil, err
			}
			ch := *p.Children[key]
			ch.Config = raw
			v := p
			v.ID, v.Children = p.ID+"-"+string(d), maps.Clone(p.Children)
			v.Children[key] = &ch
			out = append(out, v)
		}
	}
	return out, nil
}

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
