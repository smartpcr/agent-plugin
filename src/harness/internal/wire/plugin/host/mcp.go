package host

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// mcpEntry is a tool-only plugin (protocol mcp, DH-D-EXT-6) run as one entry
// of the MCP fleet: named by the plugin id, confined like any plugin (the state
// directory its only writable root, network from net.outbound), its mapped
// credentials in the environment. The fleet starts, supervises and bridges it
// (tools mcp__<id>__<raw>); this keeps the plugin's descriptor and its leases.
type mcpEntry struct {
	m       *Manager
	r       *running
	svc     fleet.Service
	base    fleet.Entry
	acquire func(context.Context) (Credentials, error)
	mask    func(string) string
	notify  func(plugin.Descriptor)
	life    context.Context
	end     context.CancelFunc
	kick    chan struct{}
	started func() // ends the start mark (tools.Starter) at the first settled status
	// listed reports whether the tool registry catalogues every name; nil
	// treats every name as listed (no registry in the scope).
	listed func(names []string) bool

	mu     sync.Mutex // serialises up and down
	gen    int
	remove func(context.Context) error
	creds  Credentials
	held   *plugin.Status // the status while no entry is registered
}

// mcpEntryFor builds the fleet entry of a protocol-mcp plugin (not yet added).
func mcpEntryFor(owner *cordis.Context, s Spec) (fleet.Entry, error) {
	var entries []string
	for k, v := range s.Manifest.Run.Env {
		entries = append(entries, k+"="+v)
	}
	slices.Sort(entries)
	argv, err := Argv(s.Manifest, s.Code, subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Entries: entries, Secrets: s.Secrets}))
	if err != nil {
		return fleet.Entry{}, err
	}
	prep := Confined(owner, s.StateDir, s.Entry)
	// Every launch the fleet makes (the first, its own restarts, an operator's)
	// runs from the approved copy, checked against the recorded digest first;
	// the state directory stays the only writable root.
	return fleet.Entry{Name: string(s.Manifest.Name), Argv: argv, Dir: s.Code, Env: entries, Secrets: s.Secrets,
		Prepare: func(ctx context.Context) (sandbox.Launch, error) {
			if s.Entry.Digest != "" {
				if err := manifest.Verify(s.Code, s.Entry.Digest); err != nil {
					return sandbox.Launch{}, err
				}
			}
			return prep(ctx, argv)
		},
		Restart: fleet.Budget{MaxRestarts: DefaultBudget.MaxRestarts, InitialDelay: DefaultBudget.InitialDelay, MaxDelay: DefaultBudget.MaxDelay}}, nil
}

// up acquires the credentials and registers the entry. Unavailable credentials
// leave it waiting-credentials until an operator restart; a failed first start
// stays listed by the fleet (failed, stage start) and returns its error with
// the entry registered (removable); a refused one (the name taken in the
// fleet) registers nothing.
func (x *mcpEntry) up(ctx context.Context) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.upLocked(ctx)
}

// upLocked is up with x.mu held. Nothing registers once the plugin's lifetime
// ended (its entry unloading): a restart racing the unload cannot outlive it.
func (x *mcpEntry) upLocked(ctx context.Context) error {
	defer x.poke()
	if x.life.Err() != nil {
		return fmt.Errorf("plugin %s: unloaded", x.base.Name)
	}
	x.gen++
	e := x.base
	var creds Credentials
	if x.acquire != nil {
		c, err := x.acquire(ctx)
		if err != nil {
			x.held = &plugin.Status{State: plugin.StateWaitingCredentials, Reason: plugin.ReasonUnavailable, Message: x.mask(err.Error())}
			return nil
		}
		creds = c
		e.Env = append(slices.Clone(e.Env), c.Env...)
	}
	remove, err := x.svc.Register(ctx, e)
	if remove == nil {
		if creds.Release != nil {
			creds.Release()
		}
		x.held = &plugin.Status{State: plugin.StateFailed, Stage: plugin.StageStart, Message: x.mask(err.Error())}
		return err
	}
	x.held, x.remove, x.creds = nil, remove, creds
	if creds.Revoked != nil {
		go x.revoked(x.gen, creds.Revoked)
	}
	return err
}

// revoked replaces the entry on a fresh lease when a lease of generation g is
// revoked (rotation); releasing the leases also closes the channel, which the
// generation check ignores.
func (x *mcpEntry) revoked(g int, ch <-chan struct{}) {
	select {
	case <-ch:
	case <-x.life.Done():
		return
	}
	x.mu.Lock()
	current := x.gen == g && x.remove != nil
	x.mu.Unlock()
	if current && x.life.Err() == nil {
		_ = x.cycle(x.life)
	}
}

// down removes the entry; its leases are released once the fleet confirms the
// child gone. An unconfirmed stop keeps both for a retry.
func (x *mcpEntry) down(ctx context.Context) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.downLocked(ctx)
}

func (x *mcpEntry) downLocked(ctx context.Context) error {
	defer x.poke()
	if x.remove == nil {
		return nil
	}
	if err := x.remove(ctx); err != nil {
		return err
	}
	x.gen++
	x.remove = nil
	if x.creds.Release != nil {
		x.creds.Release()
	}
	x.creds = Credentials{}
	return nil
}

// cycle is the operator's restart: a fresh entry on fresh leases.
// The whole transition holds x.mu, so an unload's down waits for it and then
// removes whatever it registered.
func (x *mcpEntry) cycle(ctx context.Context) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if err := x.downLocked(ctx); err != nil {
		return err
	}
	return x.upLocked(ctx)
}

func (x *mcpEntry) registered() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.remove != nil
}

func (x *mcpEntry) poke() {
	select {
	case x.kick <- struct{}{}:
	default:
	}
}

// publish keeps the descriptor in step with the entry, outside the fleet's
// lock: the watch only pokes, this reads the status and tools and notifies.
func (x *mcpEntry) publish(template plugin.Descriptor) {
	for {
		select {
		case <-x.life.Done():
			return
		case <-x.kick:
		}
		x.mu.Lock()
		held := x.held
		x.mu.Unlock()
		d := template.Clone()
		if held != nil {
			d.Status = *held
		} else {
			x.status(&d)
		}
		x.m.mu.Lock()
		x.r.d = d.Clone()
		x.m.mu.Unlock()
		x.notify(d)
		if x.settled(d) && x.started != nil {
			x.started()
		}
	}
}

// settled reports whether d ends the start mark: a status other than starting
// or closed and, when running, every tool the fleet reports registered. The
// fleet reports an entry connected before the MCP bridge registers its tools
// (its own goroutine), so a step view fixed in between would miss them; a
// tools/changed notification pokes publish again.
func (x *mcpEntry) settled(d plugin.Descriptor) bool {
	switch d.Status.State {
	case plugin.StateStarting, plugin.StateClosed:
		return false
	case plugin.StateRunning:
		return x.listed == nil || x.listed(d.Tools)
	}
	return true
}

// catalogued is a listed func over svc's catalogue.
func catalogued(svc tools.Service) func([]string) bool {
	return func(names []string) bool {
		if len(names) == 0 {
			return true
		}
		have := map[string]bool{}
		for _, e := range svc.Catalogue() {
			have[e.Name] = true
		}
		for _, n := range names {
			if !have[n] {
				return false
			}
		}
		return true
	}
}

func (x *mcpEntry) status(d *plugin.Descriptor) {
	id := x.base.Name
	st, ok := x.svc.Status(id)
	if !ok {
		d.Status = plugin.Status{State: plugin.StateClosed}
		return
	}
	switch st.State {
	case fleet.Connecting:
		d.Status = plugin.Status{State: plugin.StateStarting}
	case fleet.Connected:
		d.Status = plugin.Status{State: plugin.StateRunning}
		d.Tools, d.Confinement = x.svc.ToolNames(id), st.Confinement
	case fleet.Reconnecting:
		d.Status = plugin.Status{State: plugin.StateRestarting, Attempt: st.Attempt, Next: max(time.Until(st.Next), 0)}
		d.Restarts = st.Attempt
	case fleet.Failed:
		d.Status = plugin.Status{State: plugin.StateFailed, Stage: st.Stage, Message: x.mask(st.Message)}
	case fleet.StoppingUnconfirmed:
		d.Status = plugin.Status{State: plugin.StateStoppingUnconfirmed, Message: x.mask(st.Message)}
	default:
		d.Status = plugin.Status{State: plugin.StateClosed}
	}
}
