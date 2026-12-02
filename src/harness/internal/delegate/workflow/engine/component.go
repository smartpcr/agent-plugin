package engine

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Component is workflow.engine (ptc-workflow.md sec. 6): the one provider of
// workflow.Service under workflow.Key. Runs start through world/subprocess
// under the plan of the sandbox seam. The workflow.runs fold is registered in
// the fold registry when one is mounted. Each agent created closes the runs
// its session's log leaves open (an earlier host ended during them); each
// narration line goes out live as workflow.Narrated through the owner's
// scope; a committed sandbox/mode that narrows a session's mode cancels its
// runs with policy-changed. When it unloads, every run is stopped and the
// engine refuses new ones.
var Component = cordis.Define(workflow.Name, func(ctx *cordis.Context, c Config) error {
	sessions, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	sb, err := sandbox.ServiceKey.Get(ctx)
	if err != nil {
		return err
	}
	if v, ok := views.Key.Lookup(ctx); ok {
		if _, err := views.Ensure(v, workflow.RunsView()); err != nil {
			return err
		}
	}
	// One private run root per process: New clears its root, so two hosts on
	// one home must never share one.
	root, err := os.MkdirTemp("", "dsh-workflow-")
	if err != nil {
		return err
	}
	cfg := c.WithDefaults()
	var e *Engine
	e, err = New(c, Options{
		Supervisor:   &Processes{Sandbox: sb, Grace: cfg.Grace, Settle: cfg.SettleTimeout},
		RunRoot:      root,
		Interpreters: HostInterpreters(subprocess.Env(os.Environ())),
		OnNarrate: func(id workflow.RunID, line string) {
			info, ok := e.Lookup(id)
			if !ok {
				return
			}
			if s, ok := sessions.Get(info.Owner.Session); ok {
				workflow.Narrated.Notify(ctx, s.Scope(), workflow.NarratedArgs{Run: id, Owner: info.Owner, Line: line})
			}
		},
	})
	if err != nil {
		_ = os.RemoveAll(root)
		return err
	}
	if _, err := ctx.Effect(workflow.Name, func() (cordis.Disposer, error) {
		return func() error {
			stop, cancel := context.WithTimeout(context.Background(), 2*cfg.SettleTimeout+cfg.Grace)
			defer cancel()
			err := e.Close(stop)
			_ = os.RemoveAll(root)
			return err
		}, nil
	}); err != nil {
		return err
	}
	if _, err := agent.Created.On(ctx, func(_ *cordis.Context, n agent.CreatedNotice) error {
		s, ok := sessions.Get(n.Agent.Ref().Session)
		if !ok {
			return nil
		}
		closed, err := e.CloseOnResume(context.Background(), s)
		if len(closed) > 0 {
			slog.Info("workflow: closed runs left open by an earlier host", "session", s.ID(), "runs", len(closed))
		}
		return err
	}); err != nil {
		return err
	}
	if _, err := session.Committed.On(ctx, func(_ *cordis.Context, a session.CommittedArgs) error {
		if to, ok := narrowedMode(a.Event.Type(), a.Event.Raw()); ok {
			e.PolicyNarrowed(string(a.Session.ID()), to)
		}
		return nil
	}); err != nil {
		return err
	}
	_, err = workflow.Key.Provide(ctx, e)
	return err
}, cordis.WithInject(session.Key.Name(), sandbox.ServiceKey.Name()))

// narrowedMode is the mode a committed sandbox/mode event set; false for any
// other event. Only the mode is read, so the payload's other fields stay the
// resolver's.
func narrowedMode(typ, raw string) (sandbox.Mode, bool) {
	if typ != sandbox.ModeEventType {
		return "", false
	}
	var p struct {
		Mode sandbox.Mode `json:"mode"`
	}
	if json.Unmarshal([]byte(raw), &p) != nil || !p.Mode.Valid() {
		return "", false
	}
	return p.Mode, true
}

// HostInterpreters is bash and pwsh, those of the two that resolve on the
// child environment's PATH, bash first.
func HostInterpreters(env subprocess.Env) []Interpreter {
	var out []Interpreter
	if p, err := subprocess.Lookup("bash", env); err == nil {
		out = append(out, Interpreter{Name: "bash", Argv: []string{p}, Ext: ".sh"})
	}
	if p, err := subprocess.Lookup("pwsh", env); err == nil {
		out = append(out, Interpreter{Name: "pwsh", Argv: []string{p, "-NoLogo", "-NoProfile", "-NonInteractive", "-File"}, Ext: ".ps1"})
	}
	return out
}

// Item is the workflow.engine catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: workflow.Name, Component: Component, Config: reflect.TypeFor[Config](),
		Provides: []string{workflow.Key.Name()}}
}
