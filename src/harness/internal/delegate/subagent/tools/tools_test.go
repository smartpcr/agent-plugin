package subagenttools_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/local"
	subagenttools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill"
	spilllocal "github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// fakeRT is a runtime that records what the tools ask of it.
type fakeRT struct {
	subagent.Runtime
	mu         sync.Mutex
	starts     []subagent.Spec
	result     chan subagent.Result
	disposed   int
	tree       []subagent.Member
	sent       []subagent.Message
	sentTo     []session.ID
	interrupts []session.ID
	waits      []event.Seq
	wait       subagent.WaitResult
}

type fakeAct struct {
	subagent.Activation
	rt   *fakeRT
	name string
}

func (a *fakeAct) Name() string { return a.name }

func (a *fakeAct) Result(ctx context.Context) (subagent.Result, error) {
	select {
	case r := <-a.rt.result:
		return r, nil
	case <-ctx.Done():
		return subagent.Result{}, ctx.Err()
	}
}

func (a *fakeAct) Dispose(context.Context) error {
	a.rt.mu.Lock()
	defer a.rt.mu.Unlock()
	a.rt.disposed++
	return nil
}

func (f *fakeRT) Start(_ *cordis.Context, s subagent.Spec) (subagent.Activation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts = append(f.starts, s)
	return &fakeAct{rt: f, name: s.Name}, nil
}

func (f *fakeRT) Tree(context.Context, session.ID) ([]subagent.Member, error) { return f.tree, nil }

func (f *fakeRT) Send(_ *cordis.Context, _ agent.Ref, to session.ID, m subagent.Message) (agent.Receipt, error) {
	f.sent, f.sentTo = append(f.sent, m), append(f.sentTo, to)
	return agent.Receipt{MessageID: m.ID}, nil
}

func (f *fakeRT) Interrupt(_ agent.Ref, target session.ID) error {
	f.interrupts = append(f.interrupts, target)
	return nil
}

func (f *fakeRT) Wait(_ context.Context, _ agent.Ref, after event.Seq) (subagent.WaitResult, error) {
	f.waits = append(f.waits, after)
	return f.wait, nil
}

func catalogue(t *testing.T) *llm.Catalogue {
	t.Helper()
	entry := func(id, model string) llm.Entry {
		return llm.Entry{ID: vocab.RouteID(id), Route: "vendor", Model: model, Wire: llm.WireOpenAIChat, DisplayName: model, ContextWindow: 1000}
	}
	c, err := llm.NewCatalogue("vendor/model-a", entry("vendor/model-a", "model-a"), entry("vendor/model-b", "model-b"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

var lead = tools.Run{CallID: "call-1", Agent: agent.Ref{Session: "lead", Incarnation: 1}}

// DH-D-SUBAGENT-6: the target reviewer's tool checks a route against the C87
// catalogue before it starts anything: vendor/none is llm/unknown-route and
// creates no child, a catalogued route the target does not authorise is
// refused, and an authorised one starts a child whose creator is the caller.
func TestDelegationToolRefusesAnUnknownRoute(t *testing.T) {
	rt := &fakeRT{}
	cat := catalogue(t)
	tg := subagenttools.NewTarget(rt, nil, subagenttools.Config{Instance: "reviewer", Routes: []vocab.RouteID{"vendor/model-a"}},
		func() *llm.Catalogue { return cat }, local.Spawn())
	d, err := tg.Declaration()
	if err != nil || d.Name() != "subagent_reviewer" {
		t.Fatalf("declaration %v, %v", d, err)
	}
	ask := func(in subagenttools.DelegateIn) error {
		in.Description, in.Prompt, in.Name = "review", "review the diff", "rev"
		_, err := tg.Delegate(context.Background(), in, lead)
		return err
	}
	if err := ask(subagenttools.DelegateIn{Provider: "vendor/none"}); !errors.Is(err, llm.ErrUnknownRoute) {
		t.Fatalf("vendor/none = %v, want llm/unknown-route", err)
	}
	if err := ask(subagenttools.DelegateIn{Provider: "vendor/model-a", Model: "model-b"}); !errors.Is(err, llm.ErrUnknownRoute) {
		t.Fatalf("a model that is not the entry's = %v, want llm/unknown-route", err)
	}
	if err := ask(subagenttools.DelegateIn{Provider: "vendor/model-b"}); !errors.Is(err, &subagent.Error{Code: subagenttools.CodeRouteRefused}) {
		t.Fatalf("an unauthorised route = %v", err)
	}
	if err := ask(subagenttools.DelegateIn{AgentPreset: "other"}); !errors.Is(err, subagent.ErrInvalid) {
		t.Fatalf("an agent_preset the target does not list = %v", err)
	}
	if n := len(rt.starts); n != 0 {
		t.Fatalf("refused calls started %d children", n)
	}

	nocat := subagenttools.NewTarget(rt, nil, subagenttools.Config{Routes: []vocab.RouteID{"vendor/model-a"}}, nil, nil)
	if _, err := nocat.Delegate(context.Background(), subagenttools.DelegateIn{Prompt: "x", Provider: "vendor/model-a"}, lead); !errors.Is(err, llm.ErrUnknownRoute) {
		t.Fatalf("a route with no catalogue mounted = %v", err)
	}

	if err := ask(subagenttools.DelegateIn{Provider: "vendor/model-a", ReasoningEffort: "high"}); err != nil {
		t.Fatal(err)
	}
	s := rt.starts[0]
	if s.Creator != lead.Agent || s.ToolCall != "call-1" || !s.Notify || s.Name != "rev" ||
		s.Model == nil || s.Model.Route != "vendor" || s.Model.Model != "model-a" || s.Model.Controls.Effort != "high" {
		t.Fatalf("the started spec = %+v (model %+v)", s, s.Model)
	}
}

// DH-D-SUBAGENT-8, architecture F6: a target whose runner names an external
// provider starts its children through the runner published as of the call;
// with none published (no layer mounts it, or --safe) the call is refused
// subagent/unavailable and starts nothing.
type namedRunner struct{ subagent.Runner }

func (namedRunner) Provider() string { return "codex" }

func TestDelegationToolRunsTheNamedProvider(t *testing.T) {
	rt := &fakeRT{}
	var published subagent.Runner
	tg := subagenttools.NewTarget(rt, nil, subagenttools.Config{Instance: "codex", Runner: "codex"}, nil, local.Spawn()).
		WithRunners(func(p string) subagent.Runner {
			if p != "codex" {
				t.Errorf("looked up %q", p)
			}
			return published
		})
	in := subagenttools.DelegateIn{Description: "fix", Prompt: "fix the test"}
	if _, err := tg.Delegate(context.Background(), in, lead); !errors.Is(err, subagent.ErrUnavailable) || len(rt.starts) != 0 {
		t.Fatalf("no runner published = %v, %d starts", err, len(rt.starts))
	}
	published = namedRunner{}
	if _, err := tg.Delegate(context.Background(), in, lead); err != nil {
		t.Fatal(err)
	}
	if s := rt.starts[0]; s.Runner != published || s.Provider != nil || s.Creator != lead.Agent || s.Prompt != in.Prompt {
		t.Fatalf("the started spec = %+v", s)
	}
}

// DH-D-SUBAGENT-8, limits claude-code.8 and codex.8: a foreign product takes
// no harness preset and no per-call model choice, so a target whose published
// runner lacks those capabilities is refused when it loads, as is any runner
// target with a fork; a runner that declares them (dsh-sdk) takes them.
type capableRunner struct {
	subagent.Runner
	caps subagent.Capabilities
}

func (r capableRunner) Capabilities() subagent.Capabilities { return r.caps }

func TestRunnerTargetRefusesWhatItsRunnerLacks(t *testing.T) {
	load := func(c subagenttools.Config, caps subagent.Capabilities) error {
		c.Runner = "codex"
		_, err := subagenttools.NewTarget(&fakeRT{}, nil, c, nil, local.Spawn()).
			WithRunners(func(string) subagent.Runner { return capableRunner{caps: caps} }).Declaration()
		return err
	}
	all := subagent.Capabilities{Continuable: true, Preset: true, ModelOptions: true, CanAsk: true}
	for name, c := range map[string]subagenttools.Config{
		"preset":  {Preset: "reviewer"},
		"presets": {Presets: []string{"reviewer"}},
		"routes":  {Routes: []vocab.RouteID{"vendor/model-a"}},
	} {
		if err := load(c, subagent.Capabilities{}); err == nil {
			t.Errorf("a runner target with %s loaded although its runner lacks it", name)
		}
		if err := load(c, all); err != nil {
			t.Errorf("a runner target with %s whose runner declares it = %v", name, err)
		}
	}
	if err := load(subagenttools.Config{Fork: true}, all); err == nil {
		t.Error("a runner target with fork loaded")
	}
}

// DH-D-SUBAGENT-10: isolation is the target's configuration, not the model's
// choice: its children are started isolated, the tool's schema has no such
// argument, and a value there is none of is refused as the target loads.
//
//dsh:test DH-T-SUBAGENT-32
func TestTargetIsolatesItsChildren(t *testing.T) {
	rt := &fakeRT{}
	tg := subagenttools.NewTarget(rt, nil, subagenttools.Config{Isolation: subagent.IsolationWorktree}, nil, local.Spawn())
	d, err := tg.Declaration()
	if err != nil {
		t.Fatal(err)
	}
	if offered := must(json.Marshal(d.Schema())); strings.Contains(string(offered), "isolation") {
		t.Fatalf("the model is offered the isolation: %s", offered)
	}
	if _, err := tg.Delegate(context.Background(), subagenttools.DelegateIn{Description: "fix", Prompt: "fix it"}, lead); err != nil {
		t.Fatal(err)
	}
	if got := rt.starts[0].Isolation; got != subagent.IsolationWorktree {
		t.Fatalf("started with isolation %q", got)
	}
	if err := (subagenttools.Config{Isolation: "container"}).Validate(nil); !errors.Is(err, subagent.ErrInvalid) {
		t.Fatalf("isolation container = %v", err)
	}
}

// With wait the tool returns the settled run with its answer cut to the
// notice bound, and a cancelled call disposes the child.
func TestDelegationToolWait(t *testing.T) {
	rt := &fakeRT{result: make(chan subagent.Result, 1)}
	tg := subagenttools.NewTarget(rt, nil, subagenttools.Config{NoticeMaxBytes: 4}, nil, nil)
	rt.result <- subagent.Result{Stop: subagent.StopCompleted, Output: "hééllo", Confined: subagent.ConfinedByProduct}
	out, err := tg.Delegate(context.Background(), subagenttools.DelegateIn{Prompt: "go", Name: "c", Wait: true}, lead)
	if err != nil || out.Kind != "settled" || out.Stop != "completed" || out.Answer != "hé" || !out.Truncated || out.Confined != "by-product" || rt.starts[0].Notify {
		t.Fatalf("wait = %+v, %v", out, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := tg.Delegate(ctx, subagenttools.DelegateIn{Prompt: "go", Wait: true}, lead); !errors.Is(err, context.DeadlineExceeded) || rt.disposed != 1 {
		t.Fatalf("a cancelled wait = %v, disposed %d", err, rt.disposed)
	}
	if out.Spill != nil || out.SpillError == "" {
		t.Fatalf("a cut answer with no spill store = %+v", out)
	}
}

// DH-ADR-SUBAGENT-9: a cut answer carries a locator for the rest, which the
// calling session reads back whole; an answer that fits carries none.
func TestDelegationToolSpillsTheRestOfACutAnswer(t *testing.T) {
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	sp, err := spilllocal.New(l, spilllocal.DefaultConfig)
	if err != nil {
		t.Fatal(err)
	}
	rt := &fakeRT{result: make(chan subagent.Result, 2)}
	tg := subagenttools.NewTarget(rt, nil, subagenttools.Config{NoticeMaxBytes: 4}, nil, nil).
		WithSpill(func() spill.Store { return sp })
	whole := "hééllo, the rest"
	rt.result <- subagent.Result{Stop: subagent.StopCompleted, Output: whole}
	out, err := tg.Delegate(context.Background(), subagenttools.DelegateIn{Prompt: "go", Name: "c", Wait: true}, lead)
	if err != nil || out.Answer != "hé" || out.Spill == nil || out.SpillError != "" || out.Spill.Bytes != int64(len(whole)) {
		t.Fatalf("a cut answer = %+v, %v", out, err)
	}
	// The tool/result cites the save, so retention keeps it while cited.
	if c, ok := any(out).(tools.SpillCiter); !ok || c.CitedSpill() != out.Spill {
		t.Fatal("the delegation tool's output does not cite its spill")
	}
	r, err := sp.Open(context.Background(), string(lead.Agent.Session), out.Spill.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if b, _ := io.ReadAll(r); string(b) != whole {
		t.Fatalf("the spilled answer = %q", b)
	}
	rt.result <- subagent.Result{Stop: subagent.StopCompleted, Output: "ok"}
	if out, err := tg.Delegate(context.Background(), subagenttools.DelegateIn{Prompt: "go", Wait: true}, lead); err != nil || out.Truncated || out.Spill != nil || out.SpillError != "" {
		t.Fatalf("an answer that fits = %+v, %v", out, err)
	}
}

// The identity context names a nested agent by its path and its creator by
// the creator's path; a session outside the tree gets none.
func TestIdentityNamesTheAgentByPath(t *testing.T) {
	rt := &fakeRT{tree: []subagent.Member{
		{Session: "lead"},
		{Session: "s-r", Name: "reviewer", Creator: "lead", Depth: 1},
		{Session: "s-c", Name: "checker", Creator: "s-r", Depth: 2},
	}}
	c := subagenttools.NewControl(rt, nil, 0)
	text, ok, err := c.Identity(context.Background(), "s-c")
	if err != nil || !ok || !strings.HasPrefix(text, `You are a subagent delegated by agent "reviewer". Your name is "reviewer/checker".`) ||
		!strings.Contains(text, "Your tree has 3 agent(s).") {
		t.Fatalf("identity %q, %v, %v", text, ok, err)
	}
	if _, ok, err := c.Identity(context.Background(), "stranger"); ok || err != nil {
		t.Fatalf("a stranger got an identity: %v, %v", ok, err)
	}
}

// The control tools resolve lead, a name or a session id in the caller's
// tree; send_message uses the sender's session and the call id as the message
// id; interrupt_agent
// accepts an absent target; list_agents pages; wait_agent clamps its
// timeout and resumes from the position it last reported.
func TestControlTools(t *testing.T) {
	rt := &fakeRT{tree: []subagent.Member{
		{Session: "lead", Status: subagent.MemberRunning},
		{Session: "s-a", Name: "a", Creator: "lead", Depth: 1, Status: subagent.MemberInactive},
		{Session: "s-b", Name: "b", Creator: "lead", Depth: 1, Status: subagent.MemberSettled},
	}}
	c := subagenttools.NewControl(rt, nil, 8)
	bg := context.Background()
	if r, err := c.Send(bg, subagenttools.SendIn{Agent: "a", Message: "hi"}, lead); err != nil || r.MessageID != "am_lead_call-1" || rt.sentTo[0] != "s-a" {
		t.Fatalf("send to a = %+v, %v, %v", r, err, rt.sentTo)
	}
	if _, err := c.Send(bg, subagenttools.SendIn{Agent: "lead", Message: "hi"}, lead); err != nil || rt.sentTo[1] != "lead" {
		t.Fatalf("send to lead = %v, %v", err, rt.sentTo)
	}
	if _, err := c.Send(bg, subagenttools.SendIn{Agent: "zed", Message: "hi"}, lead); !errors.Is(err, subagent.ErrNotInTree) {
		t.Fatalf("send outside the tree = %v", err)
	}
	if _, err := c.Send(bg, subagenttools.SendIn{Agent: "a", Message: strings.Repeat("x", 9)}, lead); !errors.Is(err, subagent.ErrInvalid) {
		t.Fatalf("an oversized message = %v", err)
	}
	if r, err := c.Interrupt(bg, subagenttools.InterruptIn{Agent: "gone"}, lead); err != nil || len(rt.interrupts) != 0 || !strings.Contains(r.Result, "nothing") {
		t.Fatalf("interrupting an absent target = %+v, %v", r, err)
	}
	if _, err := c.Interrupt(bg, subagenttools.InterruptIn{Agent: "s-b"}, lead); err != nil || rt.interrupts[0] != "s-b" {
		t.Fatalf("interrupt by session id = %v, %v", err, rt.interrupts)
	}
	p1, err := c.List(bg, subagenttools.ListIn{Limit: 2}, lead)
	if err != nil || len(p1.Agents) != 2 || p1.Agents[0].Name != "lead" || p1.Cursor == "" {
		t.Fatalf("page 1 = %+v, %v", p1, err)
	}
	p2, err := c.List(bg, subagenttools.ListIn{Limit: 2, Cursor: p1.Cursor}, lead)
	if err != nil || len(p2.Agents) != 1 || p2.Agents[0].Name != "b" || p2.Agents[0].Status != "settled" || p2.Cursor != "" {
		t.Fatalf("page 2 = %+v, %v", p2, err)
	}

	for in, want := range map[int]time.Duration{0: 30 * time.Second, 1: 10 * time.Second, 1e7: time.Hour, 20000: 20 * time.Second} {
		if got := subagenttools.WaitFor(subagenttools.WaitIn{TimeoutMs: in}); got != want {
			t.Errorf("WaitFor(%d) = %v, want %v", in, got, want)
		}
	}
	rt.wait = subagent.WaitResult{At: 7}
	if r, err := c.Wait(bg, subagenttools.WaitIn{}, lead); err != nil || r.TimedOut {
		t.Fatalf("wait = %+v, %v", r, err)
	}
	rt.wait = subagent.WaitResult{TimedOut: true}
	must2(c.Wait(bg, subagenttools.WaitIn{}, lead))
	must2(c.Wait(bg, subagenttools.WaitIn{}, lead))
	if got := rt.waits; len(got) != 3 || got[0] != 0 || got[1] != 7 || got[2] != 7 {
		t.Fatalf("wait positions = %v, want [0 7 7]", got)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func must2[T any](_ T, err error) {
	if err != nil {
		panic(err)
	}
}

// Agents are addressed by path from the root: two branches each have a
// "checker", and reviewer/checker selects the reviewer's one whichever comes
// first in the tree; a bare "checker" names no root child, and list_agents
// shows the paths.
func TestControlToolsResolvePaths(t *testing.T) {
	rt := &fakeRT{tree: []subagent.Member{
		{Session: "lead", Status: subagent.MemberRunning},
		{Session: "s-w", Name: "writer", Creator: "lead", Depth: 1},
		{Session: "s-r", Name: "reviewer", Creator: "lead", Depth: 1},
		{Session: "s-wc", Name: "checker", Creator: "s-w", Depth: 2},
		{Session: "s-rc", Name: "checker", Creator: "s-r", Depth: 2},
	}}
	c := subagenttools.NewControl(rt, nil, 64)
	bg := context.Background()
	for _, p := range []string{"reviewer/checker", "lead/reviewer/checker"} {
		must2(c.Send(bg, subagenttools.SendIn{Agent: p, Message: "hi"}, lead))
	}
	must2(c.Send(bg, subagenttools.SendIn{Agent: "writer/checker", Message: "hi"}, lead))
	if want := []session.ID{"s-rc", "s-rc", "s-wc"}; !slices.Equal(rt.sentTo, want) {
		t.Fatalf("sent to %v, want %v", rt.sentTo, want)
	}
	if _, err := c.Send(bg, subagenttools.SendIn{Agent: "checker", Message: "hi"}, lead); !errors.Is(err, subagent.ErrNotInTree) {
		t.Fatalf("a bare grandchild name = %v, want not-in-tree", err)
	}
	l := must(c.List(bg, subagenttools.ListIn{}, lead))
	var names []string
	for _, r := range l.Agents {
		names = append(names, r.Name)
	}
	if want := []string{"lead", "writer", "reviewer", "writer/checker", "reviewer/checker"}; !slices.Equal(names, want) {
		t.Fatalf("listed %v, want %v", names, want)
	}
}
