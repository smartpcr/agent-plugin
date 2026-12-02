package acpserver

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
)

// CodeMCPFailed is the failure code (error.data.code) of a session/new or
// session/resume whose client MCP servers did not all connect: nothing of the
// session is published.
const CodeMCPFailed herr.Reason = "acp/mcp-failed"

// CodePresetFailed is the failure code of a session/new or session/resume whose
// agent cannot be bound to its preset (unknown or broken): nothing of the
// session is published.
const CodePresetFailed herr.Reason = "acp/preset-failed"

// DefaultMCPWait is how long a session waits for its client MCP servers.
const DefaultMCPWait = 30 * time.Second

// setup is the agent's Setup: mount the client's MCP servers (mount), then bind
// the agent to its preset (bind), the step that appends to the session's log, so
// a failed mount leaves no trace in the store. Either failing fails the Setup,
// and Create or Resume rolls the agent back, the fleet and the preset lease with
// it. ctx is the request's: its end abandons the setup.
func (s *Server) setup(ctx context.Context, preset string, cause agentpreset.Cause, servers []acpwire.MCPServer) agent.SetupFunc {
	mount := s.mount(ctx, servers)
	return func(sc *cordis.Context, a agent.Agent) (func() error, error) {
		if mount != nil {
			if _, err := mount(sc, a); err != nil {
				return nil, err
			}
		}
		return nil, s.bind(ctx, sc, a, preset, cause)
	}
}

// bind binds a to preset before it is published (DH-ADR-BUNDLE-3), as the
// headless carrier does: a resumed agent to the preset its log recorded, else
// the one its header names, else the default. An unknown or broken preset
// fails with CodePresetFailed.
func (s *Server) bind(ctx context.Context, sc *cordis.Context, a agent.Agent, preset string, cause agentpreset.Cause) error {
	sess, live := s.o.Sessions.Get(a.Ref().Session)
	own, ok := a.(interface{ OwnScope() *scope.Scope })
	if !live || !ok {
		return errors.New("acpserver: the agent's scope or session cannot be bound to a preset")
	}
	id := preset
	if cause == agentpreset.CauseResume {
		b, err := agentpreset.BindingOf(ctx, a.Session())
		if err != nil {
			return err
		}
		if id = b.Preset; id == "" {
			id = a.Session().Header().Preset
		}
	}
	if _, err := s.o.Presets.Bind(ctx, agentpreset.Target{Session: sess, Scope: own.OwnScope(), Owner: sc}, id, cause); err != nil {
		return herr.Wrap(CodePresetFailed, err, fmt.Sprintf("acpserver: agent preset %q", id))
	}
	return nil
}

// mount is the agent's Setup for the client's MCP servers (sdk-acp-typert.md
// §6.2, DH-D-CONNECT-2): one mcp.fleet in the agent's own scope, so the servers
// and their tools live exactly as long as the agent and no other session sees
// them. It returns once every server is connected and its tools are declared to
// the agent; a server that fails, or does not connect in time, fails the Setup,
// and Create rolls the agent back, the fleet and its children with it. The
// servers are confined like the operator's (read-only, no network) and, under
// launch --safe, not started at all, which fails the Setup rather than leaving a
// session without the servers it asked for. The wait ends early, disposing the
// fleet, when ctx, the agent or the server's owner ends. nil when there are none.
func (s *Server) mount(ctx context.Context, servers []acpwire.MCPServer) agent.SetupFunc {
	if len(servers) == 0 {
		return nil
	}
	return func(sc *cordis.Context, a agent.Agent) (func() error, error) {
		cfg := mcp.Config{Servers: make(map[string]mcp.ServerConfig, len(servers))}
		for _, m := range servers {
			if !filepath.IsAbs(m.Command) {
				return nil, fmt.Errorf("%w: MCP server %q: command %q is not an absolute path", acpwire.ErrInvalidParams, m.Name, m.Command)
			}
			if _, dup := cfg.Servers[m.Name]; dup {
				return nil, fmt.Errorf("%w: MCP server %q is named twice", acpwire.ErrInvalidParams, m.Name)
			}
			cfg.Servers[m.Name] = mcp.ServerConfig{Command: append([]string{m.Command}, m.Args...), Env: m.Env}
		}
		// The health service stays the fleet's own, apart from the operator's.
		f, err := sc.Isolate(mcp.HealthKey.Name()).Use(mcp.Component, cfg)
		if err != nil {
			return nil, err
		}
		if err := s.connected(ctx, sc, f, a, len(servers)); err != nil {
			f.Dispose()
			return nil, err
		}
		return nil, nil
	}
}

// connected waits until every one of want servers of the fleet f is connected
// with its tools declared to a, or one fails, or the wait ends: at MCPWait, or
// as soon as ctx (the request), sc (the agent) or the server's owner ends.
func (s *Server) connected(ctx context.Context, sc *cordis.Context, f *cordis.Fiber, a agent.Agent, want int) error {
	wait := s.o.MCPWait
	if wait <= 0 {
		wait = DefaultMCPWait
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := f.Err(); err != nil {
			return herr.Newf(CodeMCPFailed, "acpserver: the client MCP servers: %v", err)
		}
		up := 0
		if h, ok := mcp.HealthKey.Lookup(f.Ctx()); ok {
			list := h.Servers()
			if len(list) < want {
				return herr.New(CodeMCPFailed, "acpserver: launch --safe starts no client MCP server")
			}
			for _, x := range list {
				switch {
				case x.Status.State == fleet.Failed:
					return herr.Newf(CodeMCPFailed, "acpserver: MCP server %q failed to start: %s", x.Name, x.Status.Message)
				case !x.Listed && x.Err != nil:
					return herr.Newf(CodeMCPFailed, "acpserver: MCP server %q: %v", x.Name, x.Err)
				case x.Status.State == fleet.Connected && declared(f.Ctx(), a, x.Name) >= x.Status.Tools:
					up++
				}
			}
		}
		if up == want {
			return nil
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			return herr.Newf(CodeMCPFailed, "acpserver: the client MCP servers did not connect within %s", wait)
		case <-ctx.Done():
			return herr.Wrap(CodeMCPFailed, context.Cause(ctx), "acpserver: the client MCP servers: the request ended")
		case <-sc.Lifetime().Done():
			return herr.New(CodeMCPFailed, "acpserver: the client MCP servers: the agent ended")
		case <-s.o.Owner.Lifetime().Done():
			return herr.New(CodeMCPFailed, "acpserver: the client MCP servers: the server's owner ended")
		}
	}
}

// declared counts the tools of the MCP server name declared to a, deferred
// ones included.
func declared(c *cordis.Context, a agent.Agent, name string) int {
	svc, ok := tools.Key.Lookup(c)
	if !ok {
		return 0
	}
	v, err := svc.Resolve(context.Background(), tools.Target{Agent: a.Ref(), Scope: a.ScopeKey()})
	if err != nil {
		return 0
	}
	defer v.Release()
	n := 0
	for _, d := range append(tools.Declared(v), tools.Undisclosed(v)...) {
		if strings.HasPrefix(d.Name(), "mcp__"+name+"__") {
			n++
		}
	}
	return n
}
