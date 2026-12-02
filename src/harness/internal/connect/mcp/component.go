package mcp

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/resources"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/discover"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// ComponentName is the catalogue name of Component.
const ComponentName = "mcp.fleet"

// clientVersion is the version the fleet announces to servers.
const clientVersion = "dsh"

// stopTimeout bounds the fleet's stop when the component unloads.
const stopTimeout = 10 * time.Second

// Config is mcp.fleet's configuration: the servers the operator configured.
type Config struct {
	// Servers is keyed by the server's name, its part of its tools' names,
	// mcp__<name>__<tool>.
	Servers map[string]ServerConfig `json:"servers,omitempty"`
	// DeferAbove: 0 is DefaultDeferAbove; negative never defers.
	DeferAbove int `json:"deferAbove,omitempty"`
	// MaxInstructionBytes: 0 is DefaultMaxInstructionBytes.
	MaxInstructionBytes int `json:"maxInstructionBytes,omitempty"`
}

// ServerConfig is one configured server: a stdio Command or an HTTP URL.
type ServerConfig struct {
	// Command is the absolute program path and its arguments.
	Command []string `json:"command,omitempty"`
	Dir     string   `json:"dir,omitempty"`
	Env     []string `json:"env,omitempty"`
	// URL names a streamable-HTTP server. It is reached only through an egress
	// client under the sharing gate's mcp data kind, whose endpoint must name the
	// URL's origin; with the kind off the component refuses to load.
	URL         string `json:"url,omitempty"`
	MaxRestarts int    `json:"maxRestarts,omitempty"`
	// Disabled leaves the server stopped; unset, it is launch.safe, so --safe
	// starts no server unless its entry says disabled: false (DH-D-CONNECT-2).
	Disabled *bool `json:"disabled,omitempty"`
	// The server is confined by default (DH-ADR-CONNECT-2): read-only, plus
	// WriteRoots and the network when asked. Unconfined asks the policy resolver
	// for an unconfined helper plan, which it grants only to a kind it lists.
	Network    bool     `json:"network,omitempty"`
	WriteRoots []string `json:"writeRoots,omitempty"`
	Unconfined bool     `json:"unconfined,omitempty"`
	// ParallelTools names the server's tools whose calls may overlap with
	// others; every other tool of the server runs exclusive.
	ParallelTools []string `json:"parallelTools,omitempty"`
}

// HelperKind is the sandbox helper kind of an MCP server (Resolver.ForHelper).
const HelperKind = "mcp"

var serverName = regexp.MustCompile(`^[A-Za-z0-9-]+(_[A-Za-z0-9-]+)*$`)

// entries validates the configuration into fleet entries; a configuration
// error refuses the whole load. confine plans a stdio server's starts; reach
// gives an enabled HTTP server its endpoint, and a server it cannot reach (the
// sharing kind off, another origin) is left out and returned in refused, so its
// siblings still start.
func (c Config) entries(safe bool, confine func(ServerConfig) func(context.Context) (sandbox.Launch, error), reach func(name, url string) (*conn.HTTP, error)) (out []fleet.Entry, refused map[string]error, err error) {
	refused = map[string]error{}
	for _, name := range slices.Sorted(maps.Keys(c.Servers)) {
		s := c.Servers[name]
		if !serverName.MatchString(name) {
			return nil, nil, fmt.Errorf("%s: server name %q is not letters, digits, - and single _", ComponentName, name)
		}
		if s.URL != "" && len(s.Command) > 0 {
			return nil, nil, fmt.Errorf("%s: server %q has both a command and a url", ComponentName, name)
		}
		if s.URL != "" {
			if u, err := url.Parse(s.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
				return nil, nil, fmt.Errorf("%s: server %q: url %q is not an http(s) URL", ComponentName, name, s.URL)
			}
		}
		if s.URL == "" && (len(s.Command) == 0 || strings.TrimSpace(s.Command[0]) == "") {
			return nil, nil, fmt.Errorf("%s: server %q has no command", ComponentName, name)
		}
		if s.MaxRestarts < 0 {
			return nil, nil, fmt.Errorf("%s: server %q: maxRestarts %d is negative", ComponentName, name, s.MaxRestarts)
		}
		if s.Disabled == nil && safe || s.Disabled != nil && *s.Disabled {
			continue
		}
		e := fleet.Entry{Name: name, Restart: fleet.Budget{MaxRestarts: s.MaxRestarts}}
		if s.URL != "" {
			h, err := reach(name, s.URL)
			if err != nil {
				refused[name] = fmt.Errorf("%s: server %q: %w", ComponentName, name, err)
				continue
			}
			e.HTTP = h
		} else {
			e.Argv, e.Dir, e.Env, e.Prepare = s.Command, s.Dir, s.Env, confine(s)
		}
		out = append(out, e)
	}
	return out, refused, nil
}

// Component is mcp.fleet: it runs the configured servers in a fleet, bridges
// each connected server's tools and instructions into its scope's tool registry
// and prompt (DH-D-CONNECT-3), and registers the resource tools and, with any
// server configured, tool_search for the deferred sets (DH-D-TOOLS-6). Servers
// start in the background, so a slow server does not hold up the launch; each
// is published once connected. Unloading closes the bridge and stops the fleet.
var Component = cordis.Define(ComponentName, func(ctx *cordis.Context, cfg Config) error {
	svc, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	ld, _ := launch.DataKey.Lookup(ctx)
	entries, refused, err := cfg.entries(ld.Safe, func(s ServerConfig) func(context.Context) (sandbox.Launch, error) {
		return func(c context.Context) (sandbox.Launch, error) { return plan(c, ctx, s) }
	}, func(name, url string) (*conn.HTTP, error) { return reach(ctx, name, url) })
	if err != nil {
		return err
	}
	ps, _ := prompt.Key.Lookup(ctx)
	cmds, _ := command.Key.Lookup(ctx)
	f := fleet.New(fleet.Options{Version: clientVersion})
	parallel := map[string][]string{}
	for name, s := range cfg.Servers {
		parallel[name] = s.ParallelTools
	}
	b, err := New(Options{Fleet: f, Tools: svc, Scope: ctx, Prompt: ps, Commands: cmds,
		DeferAbove: cfg.DeferAbove, MaxInstructionBytes: cfg.MaxInstructionBytes, ParallelTools: parallel})
	if err != nil {
		return err
	}
	names := slices.Collect(maps.Keys(refused))
	for _, e := range entries {
		names = append(names, e.Name)
	}
	slices.Sort(names)
	health := newHealth(f, b, names)
	for n, err := range refused {
		health.setAdded(n, err)
	}
	if _, err := HealthKey.Provide(ctx, health); err != nil {
		b.Close()
		return err
	}
	ds := resources.Tools(f)
	if len(entries) > 0 {
		ds = append(ds, discover.Tool())
	}
	if _, err := svc.RegisterSet(ctx, ds); err != nil {
		b.Close()
		return err
	}
	// The prompt service and the command registry may be provided after this
	// component loads, or withdrawn and provided again: each binding follows
	// its provider for as long as the component is loaded.
	if err := follow(ctx, prompt.Key, b.SetPrompt); err != nil {
		b.Close()
		return err
	}
	if err := follow(ctx, command.Key, b.SetCommands); err != nil {
		b.Close()
		return err
	}
	_, err = ctx.Effect(ComponentName+".servers", func() (cordis.Disposer, error) {
		start, cancel := context.WithCancel(context.Background())
		started := make(chan struct{})
		go func() {
			defer close(started)
			if len(entries) > 0 {
				awaitSandbox(start, ctx)
			}
			for _, e := range entries {
				// A start failure leaves the entry Failed in its status cell;
				// a refused add is kept for Health.
				health.setAdded(e.Name, f.Add(start, e))
			}
		}()
		return func() error {
			cancel()
			<-started
			b.Close()
			sctx, stop := context.WithTimeout(context.Background(), stopTimeout)
			defer stop()
			return f.Close(sctx)
		}, nil
	})
	if err != nil {
		b.Close()
	}
	return err
}, cordis.WithInject(tools.Key.Name()))

// follow hands set the service under key whenever it is provided, and nil when
// it is withdrawn.
func follow[T any](ctx *cordis.Context, key cordis.ServiceKey[T], set func(T)) error {
	_, err := ctx.Inject([]string{key.Name()}, func(c *cordis.Context) error {
		v, err := key.Get(c)
		if err != nil {
			return err
		}
		_, err = c.Effect(ComponentName+".follow."+key.Name(), func() (cordis.Disposer, error) {
			set(v)
			return func() error {
				var zero T
				set(zero)
				return nil
			}, nil
		})
		return err
	})
	return err
}

// seamWait bounds how long the servers wait for the sandbox services, which
// sandbox.policy and the seam provide as they load.
const seamWait = 30 * time.Second

// awaitSandbox returns once the policy resolver and the sandbox seam are
// provided, or after seamWait or ctx's end: a start then finds what is there,
// and plan refuses one whose service is missing.
func awaitSandbox(ctx context.Context, scope *cordis.Context) {
	ready := make(chan struct{})
	var once sync.Once
	f, err := scope.Inject([]string{sandbox.ResolverKey.Name(), sandbox.ServiceKey.Name()}, func(*cordis.Context) error {
		once.Do(func() { close(ready) })
		return nil
	})
	if err != nil {
		return
	}
	defer f.Dispose()
	t := time.NewTimer(seamWait)
	defer t.Stop()
	select {
	case <-ready:
	case <-t.C:
	case <-ctx.Done():
	}
}

// reach returns the endpoint of the HTTP server name at rawURL: a client from
// the egress service under a permit for the mcp data kind, both released when
// the entry unloads. The permit's endpoint must name the URL's origin, so a
// server is reached only where the user turned sharing on for it.
func reach(ctx *cordis.Context, name, rawURL string) (*conn.HTTP, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("url %q is not an http(s) URL", rawURL)
	}
	gate, ok := sharing.Key.Lookup(ctx)
	if !ok {
		return nil, herr.New(egress.ReasonNotPermitted, "no sharing gate is mounted")
	}
	svc, ok := egress.Key.Lookup(ctx)
	if !ok {
		return nil, herr.New(egress.ReasonNotPermitted, "no egress service is mounted")
	}
	p, err := gate.PermitFor(ctx.Lifetime(), sharing.MCP)
	if err != nil {
		return nil, err
	}
	if !egress.Allows(p.Destination(), u) {
		p.Release()
		return nil, herr.Newf(egress.ReasonNotPermitted, "the %s sharing endpoint %q does not name %s", sharing.MCP, p.Destination(), u.Scheme+"://"+u.Host)
	}
	c, err := svc.Client(string(sharing.MCP), p, egress.Options{Label: ComponentName + "." + name, Owner: ctx.Lifetime()})
	if err != nil {
		p.Release()
		return nil, err
	}
	return &conn.HTTP{URL: rawURL, Client: c}, nil
}

// plan is the sandbox plan of one start of s: the helper policy the resolver
// issues, then the seam's confining plan. A missing resolver or seam refuses the
// start with sandbox/unavailable; nothing falls back to an unconfined plan.
func plan(ctx context.Context, scope *cordis.Context, s ServerConfig) (sandbox.Launch, error) {
	r, ok := sandbox.ResolverKey.Lookup(scope)
	if !ok {
		return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no sandbox policy resolver is mounted")
	}
	p, err := r.ForHelper(ctx, sandbox.HelperRequest{Kind: HelperKind, Unconfined: s.Unconfined, Network: s.Network, WriteRoots: s.WriteRoots})
	if err != nil {
		return sandbox.Launch{}, err
	}
	if s.Unconfined {
		return sandbox.Helper(p, HelperKind)
	}
	seam, ok := sandbox.ServiceKey.Lookup(scope)
	if !ok {
		return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no sandbox seam is mounted, so a confined MCP server cannot start")
	}
	return seam.Prepare(ctx, p, s.Command)
}

// Item is the mcp.fleet catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: ComponentName, Component: Component, Config: reflect.TypeFor[Config](),
		Provides: []string{HealthKey.Name()}}
}
