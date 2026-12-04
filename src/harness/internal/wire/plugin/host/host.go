// Package host supervises one installed plugin's process (DH-D-EXT-4, C134;
// extensions.md §6.3): it starts the approved copy through world/subprocess
// under the plan the sandbox gives, runs the protocol session (wire/plugin/proto)
// on the child's standard streams, watches the process and the session, restarts
// a dead process within a budget with a doubling delay, and reports every change
// of status as a plugin.Descriptor (Notifier turns that into plugin.StateChanged).
//
// A replacement never starts before the previous tree is confirmed gone: a stop
// whose tree survives leaves the plugin stopping-unconfirmed and starts nothing.
package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/proto"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// Budget bounds the automatic restarts after a process dies: at most
// MaxRestarts in a row, the first after InitialDelay, each next one after twice
// the last delay up to MaxDelay. A start that reaches running keeps counting: the
// budget is fresh only on Start and on an operator Restart.
type Budget struct {
	MaxRestarts  int
	InitialDelay time.Duration
	MaxDelay     time.Duration
}

// DefaultBudget is the specified restart budget (extensions.md §6.3).
var DefaultBudget = Budget{MaxRestarts: 10, InitialDelay: 500 * time.Millisecond, MaxDelay: 30 * time.Second}

// Defaults of the supervision bounds (extensions.md §6.3).
const (
	// DefaultCloseTimeout bounds the shutdown request and each rung of the stop.
	DefaultCloseTimeout = 5 * time.Second
	// DefaultPingInterval and DefaultPingTimeout pace the liveness check:
	// PingMisses unanswered pings in a row mean the process is hung.
	DefaultPingInterval = 15 * time.Second
	DefaultPingTimeout  = 5 * time.Second
	PingMisses          = 2
)

// StopTree stops a process tree and confirms it gone; (*subprocess.Process).StopTree
// is the one production value.
type StopTree func(ctx context.Context, p *subprocess.Process, grace time.Duration) error

// Spec is one plugin to supervise.
type Spec struct {
	Manifest *plugin.Manifest
	// Entry is the grant record; its Digest, when set, is verified against Code
	// before every start.
	Entry plugin.Entry
	// Code is the approved copy, absolute: the process's working directory and
	// the root of a "./" command.
	Code     string
	StateDir string
	Trust    string
	// Env are extra "NAME=value" entries beside the manifest's run.env.
	Env []string
	// Acquire, when set, gives each start its mapped credentials, acquired
	// afresh for that start and held until its tree is confirmed gone. When
	// they are revoked (rotated or unset) the process is stopped and a new one
	// starts on a new acquisition, spending no restart budget; one that
	// fails leaves the plugin waiting-credentials until an operator restart.
	Acquire func(ctx context.Context) (Credentials, error)
	// Mask redacts secret values (the secret store's MaskString) from the
	// diagnostics a descriptor carries: stderr, exit and status messages.
	Mask func(string) string
	// Secrets names the host variables BuildEnv scrubs from the child's
	// environment (the secret store); nil scrubs only DSH_* and credential names.
	Secrets subprocess.SecretNames
	// Launch is the plan every start runs under, unless Prepare is set: then
	// Prepare makes the plan of each start for its argv.
	Launch  sandbox.Launch
	Prepare func(ctx context.Context, argv []string) (sandbox.Launch, error)

	Budget         Budget // zero takes DefaultBudget
	CloseTimeout   time.Duration
	StartupTimeout time.Duration
	// PingInterval and PingTimeout pace the liveness check; zero takes the
	// defaults.
	PingInterval time.Duration
	PingTimeout  time.Duration
	HostVersion  string
	Handlers     map[string]jsonrpc.Handler
	OnNotify     func(method string, params json.RawMessage)
	Log          *slog.Logger
	// OnChange receives every new descriptor, in order, one call at a time.
	OnChange func(plugin.Descriptor)
}

// Credentials are one start's mapped credentials: Env entries for the child
// alone, Revoked closing when any of their values is rotated or unset, and
// Release ending their hold.
type Credentials struct {
	Env     []string
	Revoked <-chan struct{}
	Release func()
}

// Plugin is one supervised plugin.
type Plugin struct {
	s       Spec
	argv    []string
	entries []string // run.env, then Spec.Env; each start adds its credentials
	env     subprocess.Env
	restart chan struct{}
	cancel  context.CancelFunc
	done    chan struct{}

	stopTree StopTree

	mu   sync.Mutex
	d    plugin.Descriptor
	sess *proto.Session
	// orphan is a stopped instance whose tree was not confirmed gone: while it
	// is held no replacement starts; Restart and Close retry its stop.
	orphan *instance
}

// Notifier is an OnChange that notifies plugin.StateChanged on ctx.
func Notifier(ctx *cordis.Context) func(plugin.Descriptor) {
	return func(d plugin.Descriptor) { plugin.StateChanged.Notify(ctx, d) }
}

// markStarting marks a plugin's start on a registry that holds step views for
// starting sources (tools.Starter); the returned func ends it, once.
func markStarting(svc any) func() {
	if s, ok := svc.(tools.Starter); ok {
		return s.Starting()
	}
	return func() {}
}

// Start begins supervising s and returns at once; the first status is starting.
// The plugin runs until life ends or Close.
func Start(life context.Context, s Spec) (*Plugin, error) {
	return start(life, s, func(ctx context.Context, p *subprocess.Process, grace time.Duration) error {
		return p.StopTree(ctx, grace)
	})
}

func start(life context.Context, s Spec, stop StopTree) (*Plugin, error) {
	if s.Manifest == nil {
		return nil, errors.New("host: no manifest")
	}
	if !filepath.IsAbs(s.Code) {
		return nil, fmt.Errorf("host: %s: the approved copy %q is not absolute", s.Manifest.Name, s.Code)
	}
	if s.Prepare == nil && !s.Launch.Valid() {
		return nil, fmt.Errorf("host: %s: no launch plan", s.Manifest.Name)
	}
	if s.Budget == (Budget{}) {
		s.Budget = DefaultBudget
	}
	if s.CloseTimeout <= 0 {
		s.CloseTimeout = DefaultCloseTimeout
	}
	if s.PingInterval <= 0 {
		s.PingInterval = DefaultPingInterval
	}
	if s.PingTimeout <= 0 {
		s.PingTimeout = DefaultPingTimeout
	}
	if s.Log == nil {
		s.Log = slog.New(slog.DiscardHandler)
	}
	var entries []string
	for k, v := range s.Manifest.Run.Env {
		entries = append(entries, k+"="+v)
	}
	slices.Sort(entries)
	// The mapped credentials come last: a manifest's run.env cannot shadow one.
	entries = append(entries, s.Env...)
	env := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Entries: entries, Secrets: s.Secrets})
	if s.Mask == nil {
		s.Mask = func(s string) string { return s }
	}
	argv, err := Argv(s.Manifest, s.Code, env)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(life)
	p := &Plugin{s: s, argv: argv, entries: entries, env: env, restart: make(chan struct{}, 1), cancel: cancel, done: make(chan struct{}), stopTree: stop}
	p.d = plugin.Descriptor{
		ID: s.Manifest.Name, Title: s.Manifest.Title, Version: s.Manifest.Version, Protocol: s.Manifest.Protocol,
		Dir: s.Entry.Dir, Code: s.Code, Digest: s.Entry.Digest, Trust: s.Trust,
		Granted: plugin.CloneGrants(s.Entry.Grants),
	}
	go p.run(ctx)
	return p, nil
}

// Argv is the process's argument list: run.command, a "./" path resolved
// inside code (with ".exe" tried on Windows) or a name looked up on env's PATH,
// then run.args.
func Argv(m *plugin.Manifest, code string, env subprocess.Env) ([]string, error) {
	cmd := m.Run.Command
	var prog string
	if rel, ok := strings.CutPrefix(cmd, "./"); ok {
		prog = filepath.Join(code, filepath.FromSlash(rel))
		if r, err := filepath.Rel(code, prog); err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			return nil, plugin.Errorf(plugin.ReasonManifestInvalid, fmt.Sprintf("run.command %q leaves the plugin directory", cmd))
		}
		if _, err := os.Stat(prog); err != nil && runtime.GOOS == "windows" && filepath.Ext(prog) == "" {
			if _, e := os.Stat(prog + ".exe"); e == nil {
				prog += ".exe"
			}
		}
	} else {
		p, err := subprocess.Lookup(cmd, env)
		if err != nil {
			return nil, plugin.Errorf(plugin.ReasonUnavailable, fmt.Sprintf("run.command %q: %v", cmd, err))
		}
		prog = p
	}
	return append([]string{prog}, m.Run.Args...), nil
}

// Descriptor is the plugin's current descriptor.
func (p *Plugin) Descriptor() plugin.Descriptor {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.d.Clone()
}

// Session is the running process's protocol session; nil when none runs.
func (p *Plugin) Session() *proto.Session {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sess
}

// Restart is the operator's restart: the running process, if any, is stopped and
// a new one starts with a fresh budget, also after the plugin failed. While a
// stop is unconfirmed it retries that stop first and starts only once the tree
// is confirmed gone.
func (p *Plugin) Restart() {
	select {
	case p.restart <- struct{}{}:
	default:
	}
}

// Close stops the plugin and waits for its tree; the status ends closed, or
// stopping-unconfirmed with the error naming what survived. Each Close retries
// an unconfirmed stop, so a later Close can still end it closed.
func (p *Plugin) Close(ctx context.Context) error {
	p.cancel()
	select {
	case <-p.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	held, err := p.release(ctx)
	if err != nil {
		return err
	}
	if held {
		p.set(func(d *plugin.Descriptor) { d.Status = plugin.Status{State: plugin.StateClosed} })
	}
	return nil
}

// Done is closed once supervision has ended.
func (p *Plugin) Done() <-chan struct{} { return p.done }
