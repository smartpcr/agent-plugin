package hooks_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks"
)

// A local child's first request has the context its SubagentStart hook gave,
// however slow the hook, and the child's end fires SubagentStop once. A child
// that is run again gets its new run's context.
func TestSubagentStartContextReachesTheFirstStep(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		must(0, must(root.Use(c, cordis.None{})).Wait())
	}
	var svc tools.Service
	must(0, must(root.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
		svc, err = tools.Key.Get(c)
		return err
	})).Wait())
	reg := agent.NewRegistry(root)
	sessions := session.NewService(root, memstore.New(), session.Config{})
	r := &rig{t: t}
	models := llm.New()
	fakemodel.Register(t, models, "r/a", fakemodel.NewTransport(t, fakemodel.Reply("first"), fakemodel.Reply("second")))
	must(reg.SetFactory(root, must(driver.NewFactory(driver.FactoryOptions{Context: root, Scopes: scope.NewTable(root),
		Models: spy{models, r}, Tools: svc, Prompt: prompter{}, Sessions: sessions}))))
	slow := func(_ context.Context, ev hooks.Event) []hooks.Hook {
		r.mu.Lock()
		defer r.mu.Unlock()
		switch ev.Point {
		case hooks.SubagentStart, hooks.SubagentStop:
			r.seen = append(r.seen, ev)
		}
		if ev.Point != hooks.SubagentStart {
			return nil
		}
		return hook(hooks.Command{Unconfined: true, Line: `sleep 1; echo '{"hookSpecificOutput":{"hookEventName":"SubagentStart","additionalContext":"context of ` + ev.Started.Run + `"}}'`})
	}
	must(0, hooks.Mount(root, hooks.Options{Runner: &hooks.Runner{Shell: gitBash(t)}, Select: slow, Tools: svc, Sessions: sessions, Agents: reg}))

	model := agent.ModelSelection{Route: "r/a"}
	lead := must(reg.Create(root, agent.CreateOptions{Session: "lead", Model: model})).Agent().Ref()
	m := subagent.New(reg, subagent.WithSessions(sessions), subagent.WithInteractions(human.New()),
		subagent.WithSandbox(&sandboxtest.Resolver{Default: sandbox.WorkspaceWrite}))
	for i, resume := range []bool{false, true} {
		act := must(m.Start(root, subagent.Spec{Session: "child", Creator: lead, Prompt: "do it", Model: &model, Resume: resume}))
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		if res := must(act.Result(ctx)); res.Stop != subagent.StopCompleted {
			t.Fatalf("the child ended %+v", res)
		}
		cancel()
		procwait.Until(t.Context(), t, func() bool { return len(r.points()) == 2*(i+1) })
		r.mu.Lock()
		start, stop := r.seen[2*i], r.seen[2*i+1]
		r.mu.Unlock()
		if start.Session != "lead" || stop.Point != hooks.SubagentStop || stop.Started.Run != start.Started.Run {
			t.Errorf("run %d: start %+v, stop %+v", i, start, stop)
		}
		if want := "context of " + start.Started.Run; !strings.Contains(r.sent(i), want) {
			t.Errorf("run %d: %q is not in the child's first request %s", i, want, r.sent(i))
		}
	}
}
