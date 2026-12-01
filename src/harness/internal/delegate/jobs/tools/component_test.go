package jobtools_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs/local"
	jobtools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
)

type boundAgent struct {
	ref agent.Ref
	sc  *scope.Scope
}

func (a *boundAgent) Ref() agent.Ref               { return a.ref }
func (a *boundAgent) Session() session.ReadSession { return nil }
func (a *boundAgent) Scope() *cordis.Context       { return a.sc.Ctx() }
func (a *boundAgent) ScopeKey() scope.Key          { return a.sc.Key() }
func (a *boundAgent) Status() agent.Status         { return agent.StatusIdle }
func (a *boundAgent) State() agent.State           { return agent.StateLive }

type agentsOf map[agent.Ref]agent.Agent

func (m agentsOf) Resolve(r agent.Ref) (agent.Agent, error) {
	if a, ok := m[r]; ok {
		return a, nil
	}
	return nil, errors.New("no such agent")
}

func mount(t *testing.T, ctx *cordis.Context, c *cordis.Component, cfg any) *cordis.Fiber {
	t.Helper()
	f, err := ctx.Use(c, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatalf("%s: %v", c.Name(), err)
	}
	return f
}

// The shipped tool.jobs, mounted as a preset child, is the jobs controller of
// the agents bound to that preset: a real registry admits their jobs while it
// is mounted and refuses them with jobs/no-controller once it unloads. Its
// tools then work against that registry, including its refusals.
func TestComponentControlsBoundAgents(t *testing.T) {
	ctx := context.Background()
	root := cordis.New()
	t.Cleanup(root.Dispose)
	mount(t, root, scope.Component, cordis.None{})
	mount(t, root, core.Component, cordis.None{})
	agents := agentsOf{}
	reg := local.New(agents)
	t.Cleanup(reg.Close)
	provider, err := root.Apply("jobs.test", func(c *cordis.Context) error {
		_, err := jobs.Key.Provide(c, reg)
		return err
	})
	if err != nil || provider.Wait() != nil {
		t.Fatalf("provide jobs: %v", err)
	}
	if _, err := reg.RegisterKind(root, "shell"); err != nil {
		t.Fatal(err)
	}
	var tab scope.Table
	var svc tools.Service
	g, err := root.Inject([]string{scope.TableKey.Name(), tools.Key.Name()}, func(c *cordis.Context) error {
		var err error
		if tab, err = scope.TableKey.Get(c); err != nil {
			return err
		}
		svc, err = tools.Key.Get(c)
		return err
	})
	if err != nil || g.Wait() != nil {
		t.Fatalf("inject: %v", err)
	}
	preset, err := tab.New(root, "preset:standard#1")
	if err != nil {
		t.Fatal(err)
	}
	asc, err := tab.New(root, "agent s-bound", preset.Key())
	if err != nil {
		t.Fatal(err)
	}
	a := &boundAgent{ref: agent.Ref{Session: "s-bound"}, sc: asc}
	agents[a.ref] = a
	run := tools.Run{CallID: "c1", Agent: a.ref}
	spec := jobs.Spec{Kind: "shell", Owner: a.ref, Run: func(ctx context.Context, h jobs.Handle) jobs.Outcome {
		h.Append(jobs.Stdout, []byte("hello\n"))
		<-ctx.Done()
		code := 3
		return jobs.Outcome{Status: jobs.StatusFailed, ExitCode: &code, Detail: "interrupted"}
	}}
	if _, err := reg.Start(ctx, spec); !errors.Is(err, jobs.ErrNoController) {
		t.Fatalf("before tool.jobs mounts: %v", err)
	}

	item := jobtools.Item()
	f := mount(t, preset.Ctx(), item.Component, jobtools.Config{})
	view, err := svc.Resolve(ctx, tools.Target{Agent: a.ref, Scope: asc.Key()})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{jobtools.OutputName, jobtools.ListName, jobtools.KillName} {
		if _, ok := view.Lookup(name); !ok {
			t.Fatalf("the bound agent does not see %s", name)
		}
	}
	view.Release()
	id, err := reg.Start(ctx, spec)
	if err != nil {
		t.Fatalf("with tool.jobs mounted: %v", err)
	}
	set := jobtools.New(reg, jobtools.Config{}, nil, nil)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := set.Output(cctx, jobtools.OutputIn{JobID: string(id), Wait: true}, run); !errors.Is(err, context.Canceled) {
		t.Fatalf("a wait whose call was cancelled: %v", err)
	}
	if l, err := set.List(ctx, struct{}{}, run); err != nil || !strings.HasPrefix(l.Jobs, string(id)+" shell running") {
		t.Fatalf("list %q %v", l.Jobs, err)
	}
	if l, _ := set.List(ctx, struct{}{}, tools.Run{Agent: agent.Ref{Session: "s-other"}}); l.Jobs != "(no jobs)" {
		t.Fatalf("another session's list %q", l.Jobs)
	}
	if _, err := set.Output(ctx, jobtools.OutputIn{JobID: string(id)}, tools.Run{Agent: agent.Ref{Session: "s-other"}}); !errors.Is(err, jobs.ErrForeign) {
		t.Fatalf("a foreign read: %v", err)
	}
	if _, err := set.Kill(ctx, jobtools.KillIn{JobID: "shell-missing"}, run); !errors.Is(err, jobs.ErrNotFound) {
		t.Fatalf("killing a missing job: %v", err)
	}
	if k, err := set.Kill(ctx, jobtools.KillIn{JobID: string(id), Reason: "enough"}, run); err != nil || k.AlreadySettled {
		t.Fatalf("kill %+v %v", k, err)
	}
	out, err := set.Output(ctx, jobtools.OutputIn{JobID: string(id), Wait: true}, run)
	if err != nil || !strings.HasPrefix(out.Output, "hello\n") || !strings.Contains(out.Result, "exit code 3") ||
		!strings.Contains(out.Result, "cause killed") || !strings.Contains(out.Result, "interrupted") {
		t.Fatalf("output after a kill %+v %v", out, err)
	}

	f.Dispose()
	if _, err := reg.Start(ctx, spec); !errors.Is(err, jobs.ErrNoController) {
		t.Fatalf("after tool.jobs unloads: %v", err)
	}
}
