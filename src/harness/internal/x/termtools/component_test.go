package termtools

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs/local"
	jobtools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/userterm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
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

// sendIn is terminal_send as a step at k sees it.
func sendIn(t *testing.T, svc htools.Service, k scope.Key) *htools.Declaration {
	t.Helper()
	v, err := svc.Resolve(context.Background(), htools.Target{Agent: caller.Agent, Scope: k})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Release()
	d, ok := v.Lookup(SendName)
	if !ok {
		t.Fatalf("no %s in %v", SendName, v)
	}
	return d
}

func hasJobForm(d *htools.Declaration) bool {
	return strings.Contains(string(d.Schema().Parameters), "run_in_background") && strings.Contains(d.Description(), "run_in_background")
}

func backgroundForm(t *testing.T, svc htools.Service) bool {
	t.Helper()
	return hasJobForm(sendIn(t, svc, scope.Key{}))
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

// The step view decides: an agent that is denied one of the job tools keeps
// terminal_send, without the form it could not follow up.
func TestBackgroundFormNeedsTheJobToolsInTheStepView(t *testing.T) {
	root, svc := host(t)
	reg := local.New(noAgents{})
	t.Cleanup(reg.Close)
	if _, err := jobs.Key.Provide(root, jobs.Registry(reg)); err != nil {
		t.Fatal(err)
	}
	use(t, root, jobtools.Component, jobtools.Config{})
	use(t, root, Component, bundled(t))
	tab, ok := scope.TableKey.Lookup(root)
	if !ok {
		t.Fatal("no scope table")
	}
	for _, denied := range []string{"", jobtools.OutputName, jobtools.ListName, jobtools.KillName} {
		sc, err := tab.New(root, "agent without "+denied)
		if err != nil {
			t.Fatal(err)
		}
		if denied != "" {
			if err := second(svc.Restrict(sc.Ctx(), htools.Filter{Deny: []string{denied}})); err != nil {
				t.Fatal(err)
			}
		}
		if got, want := hasJobForm(sendIn(t, svc, sc.Key())), denied == ""; got != want {
			t.Errorf("denied %q: run_in_background offered = %v, want %v", denied, got, want)
		}
	}
	if !backgroundForm(t, svc) {
		t.Error("the restrictions reached an agent they do not name")
	}
}

// memLog is a session log that keeps nothing.
type memLog struct{ seq atomic.Uint64 }

func (l *memLog) Append(context.Context, event.Draft) (event.Receipt, error) {
	return event.Receipt{Seq: event.Seq(l.seq.Add(1))}, nil
}
func (l *memLog) Flush(context.Context) (event.Offset, error) { return event.Offset(l.seq.Load()), nil }

// The model's call reaches the form its step advertised: run_in_background
// starts a job, and without it, or without the job tools, the send waits.
func TestTheModelsSendRunsInTheFormItsStepOffers(t *testing.T) {
	root, svc := host(t)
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
	tl, _, _ := echoTools(t, Config{}, nil)
	for _, err := range []error{
		second(jobs.Key.Provide(root, jobs.Registry(reg))),
		second(reg.RegisterKind(root, JobKind)),
		second(reg.AttachController(sc.Ctx(), "test")),
		second(svc.RegisterSet(root, tl.Declarations(reg))),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	call := func(name string, args map[string]any) htools.Result {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		v, err := svc.Resolve(ctx, htools.Target{Agent: caller.Agent, Scope: sc.Key()})
		if err != nil {
			t.Fatal(err)
		}
		defer v.Release()
		res, err := svc.ExecuteBatch(ctx, htools.Batch{View: v, Log: &memLog{}, Calls: []htools.CallRequest{{ID: "c1", Name: name, Arguments: string(raw)}}})
		if err != nil {
			t.Fatal(err)
		}
		return res.Results[0]
	}
	r := call(OpenName, map[string]any{})
	opened, ok := r.Value.(OpenOut)
	if !ok {
		t.Fatalf("terminal_open = %+v", r)
	}
	id := opened.Terminal.SessionID
	background := map[string]any{"sessionId": id, "text": "one \x1b]133;D\x07$ ", "run_in_background": true}
	if r := call(SendName, background); r.Code != htools.CodeInvalidArguments {
		t.Fatalf("a background send without the job tools = %+v; want its arguments refused", r)
	}
	jt := use(t, root, jobtools.Component, jobtools.Config{})
	r = call(SendName, background)
	out, ok := r.Value.(SendOut)
	if !ok || out.JobID == "" {
		t.Fatalf("a background send = %+v; want a job", r)
	}
	if v, err := reg.Wait(ctx, jobs.ID(out.JobID), jobs.AgentCaller(caller.Agent)); err != nil || v.Status != jobs.StatusCompleted {
		t.Fatalf("the job = %+v, %v", v, err)
	}
	for _, form := range []string{"with the job tools", "without them"} {
		r := call(SendName, map[string]any{"sessionId": id, "text": "two"})
		if out, ok := r.Value.(SendOut); !ok || out.JobID != "" || !strings.Contains(out.Output, "two") {
			t.Fatalf("a send %s = %+v; want its output", form, r)
		}
		jt.Dispose()
	}
	if r := call(ReadName, map[string]any{"sessionId": id}); r.IsError || !strings.Contains(r.Text, "two") {
		t.Fatalf("terminal_read = %+v", r)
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

	// A program that asks for input where that is not detected: the job goes on
	// until it is stopped, keeps the question and frees the terminal.
	out, err = tl.sendJob(ctx, reg, SendIn{SessionID: id, Text: "Password: "}, caller)
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if r, err := tl.Read(ctx, ReadIn{SessionID: id}, caller); err != nil || time.Now().After(deadline) {
			t.Fatalf("the question never showed: %+v, %v", r, err)
		} else if strings.Contains(r.Text, "Password:") {
			break
		}
	}
	if _, err := reg.Kill(jobs.ID(out.JobID), as, ""); err != nil {
		t.Fatal(err)
	}
	if v, err := reg.Wait(ctx, jobs.ID(out.JobID), as); err != nil || v.Status != jobs.StatusKilled {
		t.Fatalf("the stopped job = %+v, %v", v, err)
	}
	if r, err := reg.ReadAt(jobs.ID(out.JobID), 0, as); err != nil || !strings.Contains(string(r.Text), "Password:") {
		t.Fatalf("the stopped job's output = %+v, %v; want what the terminal showed", r, err)
	}
	if _, err := tl.Send(ctx, SendIn{SessionID: id, Text: "answer \x1b]133;D\x07$ "}, caller); err != nil {
		t.Fatalf("the answer after the stop: %v", err)
	}

	if err := terms.TakeOver("user:s1", id); err != nil {
		t.Fatal(err)
	}
	_, err = tl.sendJob(ctx, reg, SendIn{SessionID: id, Text: "x"}, caller)
	wantCode(t, "a background send under a person's control", err, terminal.ReasonPersonControl)
}

type depthSession struct {
	session.ReadSession
	depth int
}

func (s depthSession) Header() session.Header { return session.Header{DelegationDepth: s.depth} }

type depthAgent struct {
	agent.Agent
	depth int
}

func (a depthAgent) Session() session.ReadSession { return depthSession{depth: a.depth} }

type depthAgents struct {
	agent.Registry
	depth *int
}

func (r depthAgents) Resolve(agent.Ref) (agent.Agent, error) { return depthAgent{depth: *r.depth}, nil }

// Turned on, the person's terminals are the main agent's to read, not a
// delegated one's, and nobody's while the host has none.
func TestOnlyTheMainAgentSeesThePersonsTerminals(t *testing.T) {
	root, svc := host(t)
	cfg := bundled(t)
	cfg.ReadUserTerminals = true
	use(t, root, Component, cfg)
	depth := 0
	if err := second(agent.Agents.Provide(root, agent.Registry(depthAgents{depth: &depth}))); err != nil {
		t.Fatal(err)
	}
	sees := func(want bool, when string) {
		t.Helper()
		v, err := svc.Resolve(context.Background(), htools.Target{Agent: caller.Agent})
		if err != nil {
			t.Fatal(err)
		}
		defer v.Release()
		for _, name := range []string{UserListName, UserReadName} {
			if _, ok := v.Lookup(name); ok != want {
				t.Errorf("%s: %s offered = %v, want %v", when, name, ok, want)
			}
		}
	}
	sees(false, "no terminals service")
	if err := second(userterm.Key.Provide(root, &userterm.Service{})); err != nil {
		t.Fatal(err)
	}
	sees(true, "the main agent")
	depth = 1
	sees(false, "a delegated agent")
}
