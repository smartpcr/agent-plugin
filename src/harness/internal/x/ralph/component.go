package ralph

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	goaltools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

const (
	// Name is the component's catalogue name.
	Name = "x.ralph"
	// SectionName is the prompt section's name.
	SectionName = "ralph-tool"
	// CodeDenied is the guard's refusal.
	CodeDenied tools.Code = "ralph/denied"
)

// SectionText is the guidance a step with the tool gets.
const SectionText = "Use the ralph tool only when the person explicitly asks for a ralph loop, or for a run of fresh agents on one objective." +
	" It blocks until the run ends, which can take hours. For ordinary work, do it yourself or delegate one task."

const description = "Work toward one objective with a sequence of fresh agents, one after another, that share only the workspace and one short report." +
	" Give the objective in full: no round sees this conversation. Returns complete, blocked or budget-limited, the rounds started and the last report." +
	" Only for an explicit request by the person in this turn."

// Component is x.ralph: it registers the tool, the guard that lets only a
// person's request start a run, and the tool's prompt section. The children a
// run starts are this component's, so unloading it stops them.
var Component = cordis.Define(Name, func(ctx *cordis.Context, c Config) error {
	c, err := c.withDefaults()
	if err != nil {
		return err
	}
	rt, err := subagent.Key.Get(ctx)
	if err != nil {
		return err
	}
	tr, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	ps, err := prompt.Key.Get(ctx)
	if err != nil {
		return err
	}
	turns := goaltools.NewTurns()
	if _, err := agent.Created.On(ctx, func(_ *cordis.Context, n agent.CreatedNotice) error {
		if in, ok := agent.InboxOf(n.Agent); ok && in != nil {
			turns.Watch(n.Agent.Ref(), in)
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := agent.Disposed.On(ctx, func(_ *cordis.Context, n agent.DisposedNotice) error {
		turns.Unwatch(n.Ref)
		return nil
	}); err != nil {
		return err
	}
	depth := goaltools.AgentDepth(ctx)
	// The guard is in place before the tool it guards.
	if _, err := tr.Guard(ctx, Name, func(_ context.Context, call tools.Call) *tools.Denial {
		if call.Name() != ToolName {
			return nil
		}
		human := func(ref agent.Ref) bool { return turns.Of(ref).Human }
		if err := allowed(human, depth, call.Agent()); err != nil {
			return &tools.Denial{Code: CodeDenied, Reason: err.Error()}
		}
		return nil
	}); err != nil {
		return err
	}
	l := &Loop{cfg: c, rt: rt, owner: ctx, route: route(ctx), used: used(ctx)}
	if _, err := tr.Register(ctx, tools.Define(tools.Spec[In, Out]{Name: ToolName, Description: description, Run: l.Run,
		When: func(t tools.Target) (bool, error) {
			n, err := depth(t.Agent)
			return n == 0, err
		},
		// The loop ends itself at maxDuration, with a result; this is its backstop.
		Timeout: c.MaxDuration + tools.MaxGrace, Grace: tools.MaxGrace,
		BoundsOwnOutput: true, Effects: []tools.Effect{tools.EffectSession}})); err != nil {
		return err
	}
	_, err = ps.Section(ctx, prompt.Section{Name: SectionName, Order: prompt.OrderTools, Literal: true, Func: section})
	return err
}, cordis.WithInject(subagent.Key.Name(), tools.Key.Name(), prompt.Key.Name()))

// section is SectionText for a step that has the tool.
func section(in prompt.Input) (string, error) {
	if in.View == nil {
		return "", nil
	}
	if _, ok := in.View.Lookup(ToolName); !ok {
		return "", nil
	}
	return SectionText, nil
}

// route finds the provider as of the run: the runner published then, or spawn.
func route(ctx *cordis.Context) func(string, *subagent.Spec) error {
	return func(provider string, s *subagent.Spec) error {
		if provider == DefaultProvider {
			s.Provider = local.Spawn()
			return nil
		}
		r, _ := subagent.RunnerKey(provider).Lookup(ctx)
		if r == nil {
			return &subagent.Error{Code: subagent.CodeUnavailable,
				Msg: fmt.Sprintf("provider %q is not loaded (no layer mounts it, or --safe turned it off)", provider)}
		}
		if r.Capabilities().InheritsContext {
			return &subagent.Error{Code: subagent.CodeUnsupported,
				Msg: fmt.Sprintf("provider %q inherits the caller's conversation, and a ralph round starts without one", provider)}
		}
		s.Runner = r
		return nil
	}
}

// used sums the tokens a local child's log records, as a goal counts them.
func used(ctx *cordis.Context) func(context.Context, session.ID) (int64, error) {
	return func(cctx context.Context, child session.ID) (int64, error) {
		svc, _ := session.Key.Lookup(ctx)
		if svc == nil {
			return 0, errors.New("there is no session service")
		}
		r, done, err := svc.OpenRead(cctx, child)
		if err != nil {
			return 0, err
		}
		defer done()
		evs, err := r.Read(cctx, 0, 0)
		if err != nil {
			return 0, err
		}
		var n int64
		known := false
		for _, ev := range evs {
			if ev.Type() != event.AssistantMessage.Name() {
				continue
			}
			p, err := event.AssistantMessage.As(ev)
			if err != nil {
				return 0, err
			}
			if p.Usage != nil {
				n, known = n+int64(p.Usage.Input+p.Usage.Output), true
			}
		}
		if !known {
			return 0, errors.New("the child's log records no usage")
		}
		return n, nil
	}
}

// Item is the x.ralph catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
