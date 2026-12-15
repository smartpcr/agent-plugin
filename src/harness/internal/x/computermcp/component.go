package computermcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Name is the component's catalogue name.
const Name = "x.computer.mcp"

// helperKind is the sandbox helper kind the driver is planned as: an MCP server.
const helperKind = "mcp"

// Config configures x.computer.mcp (x-cua-browser-voice.md §6.2); zero fields
// take the recipe's and A15's defaults.
type Config struct {
	// Recipe names the recipe; "" is cua-driver.
	Recipe string `json:"recipe,omitempty"`
	// Command is the driver program, a name on PATH or an absolute path; "" is
	// the recipe's. Args replace the recipe's arguments when set.
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
	// CallTimeout bounds one driver call; zero is the fleet's default.
	CallTimeout time.Duration `json:"callTimeout,omitempty"`
	// MaxRestarts is the driver's restart budget after a crash.
	MaxRestarts int `json:"maxRestarts,omitempty"`
	// The driver is confined by default; Unconfined asks the policy resolver for
	// an unconfined helper plan, which Status then reports.
	Network    bool `json:"network,omitempty"`
	Unconfined bool `json:"unconfined,omitempty"`
	// SnapshotMaxNodes and SnapshotMaxDepth bound a snapshot (2,000 and 25).
	SnapshotMaxNodes int `json:"snapshotMaxNodes,omitempty"`
	SnapshotMaxDepth int `json:"snapshotMaxDepth,omitempty"`
}

// stopTimeout bounds the driver's stop when the component unloads.
const stopTimeout = 10 * time.Second

// fleetDriver is the Driver of one fleet entry; with gen set, of one connection
// of it only.
type fleetDriver struct {
	f    *fleet.Fleet
	name string
	gen  int
}

// FleetDriver is the Driver of the fleet entry name, whichever connection is current.
func FleetDriver(f *fleet.Fleet, name string) Driver { return fleetDriver{f: f, name: name} }

// FleetDriverAt is the Driver of the connection of entry name whose status
// Generation is gen: once the entry reconnects or its tool listing changes it
// lists no tools and refuses every call as conn.ServerUnavailable, nothing sent,
// so a replacement is reached only through the Driver its check was run on.
func FleetDriverAt(f *fleet.Fleet, name string, gen int) Driver {
	return fleetDriver{f: f, name: name, gen: gen}
}

// current reports whether the bound connection is still the entry's connection.
func (d fleetDriver) current() (fleet.Status, bool) {
	st, ok := d.f.Status(d.name)
	return st, ok && (d.gen == 0 || st.State == fleet.Connected && st.Generation == d.gen)
}

// Replaced reports that the bound connection is no longer the entry's: it
// reconnected, its listing changed, or it ended. An unbound Driver never is.
func (d fleetDriver) Replaced() bool {
	if d.gen == 0 {
		return false
	}
	_, ok := d.current()
	return !ok || d.f.Session(d.name) == nil
}

func (d fleetDriver) Tools() []conn.Tool {
	if _, ok := d.current(); !ok {
		return nil
	}
	return d.f.Tools(d.name)
}

func (d fleetDriver) Server() conn.ServerInfo {
	if s := d.f.Session(d.name); s != nil {
		return s.Server()
	}
	return conn.ServerInfo{}
}

// Call checks the bound generation and takes its connection atomically
// (fleet.CallAt), so a replacement never receives a call before its check.
func (d fleetDriver) Call(ctx context.Context, tool string, args json.RawMessage) (conn.Result, error) {
	if d.gen == 0 {
		return d.f.Call(ctx, d.name, tool, args)
	}
	return d.f.CallAt(ctx, d.name, d.gen, tool, args)
}

// Component is x.computer.mcp: it registers the adapter in the computer slot
// first, then starts the driver as the one entry of a private fleet, so the
// driver's own tools are never bridged to the model (expose: none). A driver
// program that is not there leaves the adapter unavailable naming it, and no
// process is started. Unloading ends the start, then releases the slot: the
// seam closes the adapter, which stops the driver and confirms it ended before
// the slot is freed; an unconfirmed stop keeps the slot and fails the unload.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	seam, err := computer.Key.Get(ctx)
	if err != nil {
		return err
	}
	r, err := cfg.recipe()
	if err != nil {
		return err
	}
	_, err = ctx.Effect(Name, func() (cordis.Disposer, error) {
		f := fleet.New(fleet.Options{Version: "dsh"})
		var stopErr error
		a := New(r, Options{SnapshotMaxNodes: cfg.SnapshotMaxNodes, SnapshotMaxDepth: cfg.SnapshotMaxDepth,
			Stop: func(c context.Context) error {
				sctx, stop := context.WithTimeout(c, stopTimeout)
				defer stop()
				stopErr = f.Close(sctx)
				return stopErr
			}})
		release, err := seam.Register(a)
		if err != nil {
			return nil, err
		}
		start, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			done, err := connect(start, ctx, f, a, r, cfg)
			if err != nil {
				if start.Err() == nil {
					ctx.Logger().Warnf("%s: %v", Name, err)
				}
				return
			}
			for _, w := range a.Warnings() {
				ctx.Logger().Warnf("%s: %s", Name, w)
			}
			<-done
		}()
		return func() error {
			cancel()
			wg.Wait()
			release()
			return stopErr
		}, nil
	})
	return err
}, cordis.WithInject(computer.Key.Name()))

// connect finds the program, starts it under its sandbox plan and attaches the
// adapter to it until ctx ends (Attach).
func connect(ctx context.Context, scope *cordis.Context, f *fleet.Fleet, a *Adapter, r Recipe, cfg Config) (<-chan struct{}, error) {
	prog, err := Program(cfg.Command, r)
	if err != nil {
		a.Fail(err.Error())
		return nil, err
	}
	args := r.Args
	if cfg.Args != nil {
		args = cfg.Args
	}
	argv := append([]string{prog}, args...)
	e := fleet.Entry{Name: r.Name, Argv: argv, CallTimeout: cfg.CallTimeout,
		Restart: fleet.Budget{MaxRestarts: cfg.MaxRestarts},
		Prepare: func(c context.Context) (sandbox.Launch, error) { return plan(c, scope, argv, cfg) }}
	awaitSandbox(ctx, scope)
	return Attach(ctx, f, a, r, e)
}

// Program resolves the driver program against the host's PATH, or checks that
// an absolute one exists: either way nothing is started when it is missing.
func Program(command string, r Recipe) (string, error) {
	if command == "" {
		command = r.Command
	}
	env := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{})
	p, err := subprocess.LookupProgram(command, env)
	if err == nil {
		_, err = os.Stat(p.Path)
	}
	if err != nil {
		return "", fmt.Errorf("%s is not installed where the configuration says: %s (%v); install it or set command on the %s entry",
			r.Driver, command, err, Name)
	}
	return p.Path, nil
}

// plan is the driver's sandbox plan: the helper policy the resolver issues,
// then the seam's confining plan. A missing resolver or seam refuses the start;
// nothing falls back to an unconfined plan.
func plan(ctx context.Context, scope *cordis.Context, argv []string, cfg Config) (sandbox.Launch, error) {
	r, ok := sandbox.ResolverKey.Lookup(scope)
	if !ok {
		return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no sandbox policy resolver is mounted")
	}
	p, err := r.ForHelper(ctx, sandbox.HelperRequest{Kind: helperKind, Unconfined: cfg.Unconfined, Network: cfg.Network})
	if err != nil {
		return sandbox.Launch{}, err
	}
	if cfg.Unconfined {
		return sandbox.Helper(p, helperKind)
	}
	seam, ok := sandbox.ServiceKey.Lookup(scope)
	if !ok {
		return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no sandbox seam is mounted, so a confined driver cannot start")
	}
	return seam.Prepare(ctx, p, argv)
}

// seamWait bounds how long the driver's start waits for the sandbox services,
// which sandbox.policy and the seam provide as they load.
const seamWait = 30 * time.Second

// awaitSandbox returns once the policy resolver and the sandbox seam are
// provided, or after seamWait or ctx's end; plan then refuses a start whose
// service is missing.
func awaitSandbox(ctx context.Context, scope *cordis.Context) {
	ready := make(chan struct{})
	var once sync.Once
	h, err := scope.Inject([]string{sandbox.ResolverKey.Name(), sandbox.ServiceKey.Name()}, func(*cordis.Context) error {
		once.Do(func() { close(ready) })
		return nil
	})
	if err != nil {
		return
	}
	defer h.Dispose()
	t := time.NewTimer(seamWait)
	defer t.Stop()
	select {
	case <-ready:
	case <-t.C:
	case <-ctx.Done():
	}
}

// recipe is the configured recipe.
func (c Config) recipe() (Recipe, error) {
	name := c.Recipe
	if name == "" {
		name = CuaDriver.Name
	}
	r, ok := Recipes[name]
	if !ok {
		return Recipe{}, fmt.Errorf("%s: unknown recipe %q (known: %s)", Name, name, CuaDriver.Name)
	}
	if c.SnapshotMaxNodes < 0 || c.SnapshotMaxDepth < 0 || c.MaxRestarts < 0 || c.CallTimeout < 0 {
		return Recipe{}, fmt.Errorf("%s: a limit is negative", Name)
	}
	return r, nil
}

// Item is the x.computer.mcp catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
