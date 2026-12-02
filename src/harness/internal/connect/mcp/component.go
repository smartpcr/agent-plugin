package mcp

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/resources"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/discover"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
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

// ServerConfig is one configured stdio server.
type ServerConfig struct {
	// Command is the absolute program path and its arguments.
	Command []string `json:"command"`
	Dir     string   `json:"dir,omitempty"`
	Env     []string `json:"env,omitempty"`
	// URL would name a streamable-HTTP server; it is refused until MCP egress has
	// a sharing data kind (see the open question of Stage 6.1).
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
}

// HelperKind is the sandbox helper kind of an MCP server (Resolver.ForHelper).
const HelperKind = "mcp"

var serverName = regexp.MustCompile(`^[A-Za-z0-9-]+(_[A-Za-z0-9-]+)*$`)

// entries validates the configuration into fleet entries.
func (c Config) entries(safe bool, confine func(ServerConfig) func(context.Context) (sandbox.Launch, error)) ([]fleet.Entry, error) {
	var out []fleet.Entry
	for _, name := range slices.Sorted(maps.Keys(c.Servers)) {
		s := c.Servers[name]
		if !serverName.MatchString(name) {
			return nil, fmt.Errorf("%s: server name %q is not letters, digits, - and single _", ComponentName, name)
		}
		if s.URL != "" {
			return nil, fmt.Errorf("%s: server %q: HTTP servers are not supported yet; configure a stdio command", ComponentName, name)
		}
		if len(s.Command) == 0 || strings.TrimSpace(s.Command[0]) == "" {
			return nil, fmt.Errorf("%s: server %q has no command", ComponentName, name)
		}
		if s.MaxRestarts < 0 {
			return nil, fmt.Errorf("%s: server %q: maxRestarts %d is negative", ComponentName, name, s.MaxRestarts)
		}
		if s.Disabled == nil && safe || s.Disabled != nil && *s.Disabled {
			continue
		}
		out = append(out, fleet.Entry{
			Name: name, Argv: s.Command, Dir: s.Dir, Env: s.Env,
			Prepare: confine(s),
			Restart: fleet.Budget{MaxRestarts: s.MaxRestarts},
		})
	}
	return out, nil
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
	entries, err := cfg.entries(ld.Safe, func(s ServerConfig) func(context.Context) (sandbox.Launch, error) {
		return func(c context.Context) (sandbox.Launch, error) { return plan(c, ctx, s) }
	})
	if err != nil {
		return err
	}
	ps, _ := prompt.Key.Lookup(ctx)
	f := fleet.New(fleet.Options{Version: clientVersion})
	b, err := New(Options{Fleet: f, Tools: svc, Scope: ctx, Prompt: ps,
		DeferAbove: cfg.DeferAbove, MaxInstructionBytes: cfg.MaxInstructionBytes})
	if err != nil {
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
	_, err = ctx.Effect(ComponentName+".servers", func() (cordis.Disposer, error) {
		start, cancel := context.WithCancel(context.Background())
		started := make(chan struct{})
		go func() {
			defer close(started)
			for _, e := range entries {
				// A start failure leaves the entry Failed in its status cell.
				_ = f.Add(start, e)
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
	return catalog.Item{Name: ComponentName, Component: Component, Config: reflect.TypeFor[Config]()}
}
