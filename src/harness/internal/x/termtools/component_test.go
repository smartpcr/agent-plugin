package termtools

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs/local"
	jobtools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir/workdirtest"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

func use(t *testing.T, ctx *cordis.Context, c *cordis.Component, cfg any) *cordis.Fiber {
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

// host is a root with every service the component injects.
func host(t *testing.T) (*cordis.Context, htools.Service) {
	t.Helper()
	root := cordis.New()
	t.Cleanup(root.Dispose)
	terms := service(t)
	use(t, root, scope.Component, cordis.None{})
	use(t, root, core.Component, cordis.None{})
	use(t, root, prompt.Component, prompt.Config{})
	for _, err := range []error{
		second(terminal.Key.Provide(root, terms)),
		second(sandbox.ResolverKey.Provide(root, sandbox.Resolver(&sandboxtest.Resolver{}))),
		second(sandbox.ServiceKey.Provide(root, sandbox.Service(trustedSeam{}))),
		second(workdir.Key.Provide(root, workdir.Lookup(workdirtest.New()))),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	svc, ok := htools.Key.Lookup(root)
	if !ok {
		t.Fatal("no tools service")
	}
	return root, svc
}

func second[T any](_ T, err error) error { return err }

func names(svc htools.Service) []string {
	var out []string
	for _, e := range svc.Catalogue() {
		out = append(out, e.Name)
	}
	return out
}

func backgroundForm(t *testing.T, svc htools.Service) bool {
	t.Helper()
	for _, e := range svc.Catalogue() {
		if e.Name == SendName {
			return strings.Contains(string(e.Parameters), "run_in_background")
		}
	}
	t.Fatalf("no %s in %v", SendName, names(svc))
	return false
}

// bundled is the config the shipped bundle gives the component.
func bundled(t *testing.T) Config {
	t.Helper()
	layer, err := profile.Bundle("x.termtools")
	if err != nil {
		t.Fatal(err)
	}
	group := layer.Ops[0].Entries[0]
	if !group.Disabled || group.Children[0].Name != Name {
		t.Fatalf("the bundle's group is %+v; want %s disabled", group, Name)
	}
	raw, err := json.Marshal(group.Children[0].Config)
	if err != nil {
		t.Fatal(err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// Stage 8.5, "User terminals hidden by default".
func TestUserTerminalsHiddenByDefault(t *testing.T) {
	root, svc := host(t)
	f := use(t, root, Component, bundled(t))
	six := []string{CloseName, ListName, OpenName, ReadName, SendName, SignalName}
	if got := names(svc); !slices.Equal(got, six) {
		t.Fatalf("the default bundle offers %v; want %v", got, six)
	}
	view, err := svc.Resolve(context.Background(), htools.Target{Agent: caller.Agent})
	if err != nil {
		t.Fatal(err)
	}
	if text, err := section(prompt.Input{View: view}); err != nil || text != SectionText {
		t.Fatalf("section = %q, %v", text, err)
	}
	view.Release()
	if text, err := section(prompt.Input{View: view}); err != nil || text != "" {
		t.Fatalf("section without the tools = %q, %v", text, err)
	}
	f.Dispose()
	if got := names(svc); len(got) != 0 {
		t.Fatalf("after the unload: %v", got)
	}
	cfg := bundled(t)
	cfg.ReadUserTerminals = true
	use(t, root, Component, cfg)
	if got := names(svc); !slices.Contains(got, UserListName) || !slices.Contains(got, UserReadName) {
		t.Fatalf("turned on, the catalogue is %v", got)
	}
}

func TestANegativeBoundFailsTheLoad(t *testing.T) {
	root, _ := host(t)
	f, err := root.Use(Component, Config{MaxResultBytes: -1})
	if err == nil {
		err = f.Wait()
	}
	if err == nil || !strings.Contains(err.Error(), "maxResultBytes") {
		t.Fatalf("load = %v", err)
	}
}

// The job form comes and goes with the job tools.
func TestBackgroundFormFollowsTheJobTools(t *testing.T) {
	root, svc := host(t)
	use(t, root, Component, bundled(t))
	if backgroundForm(t, svc) {
		t.Fatal("run_in_background is offered with no job tools")
	}
	reg := local.New(noAgents{})
	t.Cleanup(reg.Close)
	if _, err := jobs.Key.Provide(root, jobs.Registry(reg)); err != nil {
		t.Fatal(err)
	}
	jt := use(t, root, jobtools.Component, jobtools.Config{})
	if !backgroundForm(t, svc) {
		t.Fatal("run_in_background is absent beside the job tools")
	}
	jt.Dispose()
	if backgroundForm(t, svc) {
		t.Fatal("run_in_background outlived the job tools")
	}

	off := false
	root, svc = host(t)
	if _, err := jobs.Key.Provide(root, jobs.Registry(reg)); err != nil {
		t.Fatal(err)
	}
	use(t, root, jobtools.Component, jobtools.Config{})
	use(t, root, Component, Config{EnableBackground: &off})
	if backgroundForm(t, svc) {
		t.Fatal("run_in_background is offered with enableBackground false")
	}
}

type noAgents struct{}

func (noAgents) Resolve(agent.Ref) (agent.Agent, error) { return nil, errors.New("no such agent") }

type liveAgent struct{ sc *scope.Scope }

func (a liveAgent) Ref() agent.Ref               { return caller.Agent }
func (a liveAgent) Session() session.ReadSession { return nil }
func (a liveAgent) Scope() *cordis.Context       { return a.sc.Ctx() }
func (a liveAgent) ScopeKey() scope.Key          { return a.sc.Key() }
func (a liveAgent) Status() agent.Status         { return agent.StatusIdle }
func (a liveAgent) State() agent.State           { return agent.StateLive }

type oneAgent struct{ a agent.Agent }

func (o oneAgent) Resolve(agent.Ref) (agent.Agent, error) { return o.a, nil }

func TestABackgroundSendIsAJobThatEndsAtThePrompt(t *testing.T) {
	root, _ := host(t)
	tab, ok := scope.TableKey.Lookup(root)
	if !ok {
		t.Fatal("no scope table")
	}
	sc, err := tab.New(root, "agent s1")
	if err != nil {
		t.Fatal(err)
	}
	reg := local.New(oneAgent{liveAgent{sc}})
	t.Cleanup(reg.Close)
	if err := second(reg.RegisterKind(root, JobKind)); err != nil {
		t.Fatal(err)
	}
	if err := second(reg.AttachController(sc.Ctx(), "test")); err != nil {
		t.Fatal(err)
	}
	tl, terms, _ := echoTools(t, Config{}, nil)
	ctx := context.Background()
	id := open(t, tl, OpenIn{}).Terminal.SessionID
	out, err := tl.sendJob(ctx, reg, SendIn{SessionID: id, Text: "built \x1b]133;D\x07$ "}, caller)
	if err != nil || out.JobID == "" {
		t.Fatalf("sendJob = %+v, %v", out, err)
	}
	as := jobs.AgentCaller(caller.Agent)
	v, err := reg.Wait(ctx, jobs.ID(out.JobID), as)
	if err != nil || v.Status != jobs.StatusCompleted || v.Settled == nil || v.Settled.Detail != string(terminal.Prompt) {
		t.Fatalf("the job = %+v, %v; want completed at the prompt", v, err)
	}
	if r, err := reg.ReadAt(jobs.ID(out.JobID), 0, as); err != nil || !strings.Contains(string(r.Text), "built") {
		t.Fatalf("the job's output = %+v, %v", r, err)
	}

	if err := terms.TakeOver("user:s1", id); err != nil {
		t.Fatal(err)
	}
	_, err = tl.sendJob(ctx, reg, SendIn{SessionID: id, Text: "x"}, caller)
	wantCode(t, "a background send under a person's control", err, terminal.ReasonPersonControl)
}
