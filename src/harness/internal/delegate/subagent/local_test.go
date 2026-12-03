package subagent_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// with replaces the env's runtime by one with the tree bounds cfg and opts,
// which override the env's boundary services.
func (e *env) with(cfg subagent.Config, opts ...subagent.Option) {
	base := append(e.boundary(), subagent.WithSessions(e.sess), subagent.WithConfig(cfg))
	e.rt = subagent.New(e.reg, append(base, opts...)...)
}

// childOf is a spec of id created by creator.
func (e *env) childOf(id string, creator agent.Ref) subagent.Spec {
	s := e.spec(id)
	s.Creator = creator
	return s
}

// logOf is the stored log of id, its events' payloads in seq order.
func (e *env) logOf(id session.ID) string {
	e.t.Helper()
	r, done := must2(e.sess.OpenRead(bg, id))
	defer done()
	var b strings.Builder
	for _, ev := range must(r.Read(bg, 0, 0)) {
		b.WriteString(ev.Raw() + "\n")
	}
	return b.String()
}

// DH-D-SUBAGENT-4, 23.6: a child forked by local.Fork begins with its
// creator's conversation through the creator's last completed turn, and its
// own task follows it; the ledger records the run as a fork.
//
//dsh:test DH-T-SUBAGENT-13
func TestForkedChildInheritsTheCompletedPrefix(t *testing.T) {
	e := newEnv(t, fakemodel.Reply("noted"), fakemodel.Reply("forked"))
	lead := e.rootAgent("lead")
	la, _ := e.reg.Get("lead")
	must(agent.Send(bg, la, agent.ListNextTurn, agent.InboxMessage{Source: "test", Text: "remember the lighthouse"}))
	waitRequests(t, e.tr, 1)
	must(0, agent.WaitIdle(bg, la))
	ls, _ := e.sess.Get("lead")
	must(ls.Flush(bg))

	_, c := e.component("C")
	s := e.childOf("k1", lead)
	s.Provider = local.Fork(e.sess)
	if r := settled(t, must(e.rt.Start(c, s))); r.Stop != subagent.StopCompleted || r.Output != "forked" {
		t.Fatalf("forked child: %+v", r)
	}
	b := e.logOf("k1")
	inherited, task := strings.Index(b, "remember the lighthouse"), strings.LastIndex(b, "do it")
	if inherited < 0 || task < inherited || len(e.tr.Requests()) != 2 {
		t.Fatalf("the child's log does not carry the inherited turn before its task: %s", b)
	}
	rd, done := must2(e.sess.OpenRead(bg, "k1"))
	h := rd.Header()
	done()
	if h.ForkSource != "lead" || h.Creator != "lead" || h.Origin != "subagent" || h.DelegationDepth != 1 {
		t.Fatalf("forked child header %+v", h)
	}
	if l := e.ledgerOf("lead"); len(l.Runs) != 1 || l.Runs[0].Kind != subagent.KindFork {
		t.Fatalf("ledger %+v", l.Runs)
	}

	// A creator with no completed turn has no prefix to fork.
	bare := e.rootAgent("bare")
	s = e.childOf("k2", bare)
	s.Provider = local.Fork(e.sess)
	if _, err := e.rt.Start(c, s); !errors.Is(err, subagent.ErrPrepare) {
		t.Fatalf("forking a creator with no turn: %v, want %s", err, subagent.CodePrepare)
	}
}

// answerer answers every question it is shown with "yes".
type answerer struct {
	reg  human.Registry
	seen chan human.Item
}

func (a *answerer) Deliver(_ context.Context, it human.Item) error {
	a.seen <- it
	go func() {
		_ = a.reg.Answer(bg, human.Actor{Channel: "ui", Name: "op"}, it.ID, human.Answer{Outcome: human.OutcomeAnswered, Text: "yes"})
	}()
	return nil
}

func (a *answerer) Withdraw(human.ID, human.Reason) {}

// DH-D-SUBAGENT-4: a local child is bound Via its creator before it runs, so
// its interactions reach the answerer of its tree's root; the binding goes
// with the child.
func TestChildInteractionRoutesToTheRootsAnswerer(t *testing.T) {
	e := newEnv(t, hang)
	hr := human.New()
	e.with(subagent.Config{}, subagent.WithInteractions(hr))
	lead := e.rootAgent("lead")
	ans := &answerer{reg: hr, seen: make(chan human.Item, 1)}
	must(hr.RegisterAnswerer(e.root, "ui", ans))
	must(hr.Bind(e.root, lead, human.Binding{Channel: "ui"}))

	_, c := e.component("C")
	act := must(e.rt.Start(c, e.childOf("k1", lead)))
	waitRequests(t, e.tr, 1)
	k1 := act.Agent().Ref()
	a, by, err := hr.Ask(bg, human.Item{ID: "q1", Kind: human.KindQuestion, To: human.Audience{Agent: k1}, Session: "k1"})
	if err != nil || a.Outcome != human.OutcomeAnswered || a.Text != "yes" || by.Channel != "ui" {
		t.Fatalf("the child's question: %+v by %+v, %v", a, by, err)
	}
	if it := <-ans.seen; it.To.Agent != k1 {
		t.Fatalf("the root's answerer was shown %+v", it)
	}
	must(0, act.Dispose(bg))
	if a, _, err := hr.Ask(bg, human.Item{ID: "q2", Kind: human.KindQuestion, To: human.Audience{Agent: k1}, Session: "k1"}); err != nil || a.Outcome != human.OutcomeUnavailable {
		t.Fatalf("a question of the released child: %+v, %v; want unavailable", a, err)
	}
}

// Scenario "Child sandbox capped by parent", DH-D-SUBAGENT-4: under a
// read-only parent a child that asks for workspace-write runs read-only. The
// cap holds where policies are issued: an explicit wider Request.Mode, an
// approved escalation and a wider SetMode are all refused, and the approver
// is never asked. The cap goes with the child.
func TestChildSandboxCappedByParent(t *testing.T) {
	e := newEnv(t, hang)
	var asked atomic.Int32
	sb := &sandboxtest.Resolver{Default: sandbox.ReadOnly,
		Approve: func(sandbox.EscalationRequest) (sandbox.Mode, []string, error) {
			asked.Add(1)
			return sandbox.WorkspaceWrite, nil, nil
		}}
	e.with(subagent.Config{}, subagent.WithSandbox(sb))
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	s := e.childOf("k1", lead)
	s.Sandbox = sandbox.WorkspaceWrite
	act := must(e.rt.Start(c, s))
	waitRequests(t, e.tr, 1)

	if p := must(sb.Resolve(bg, sandbox.Request{Session: "k1"})); p.Mode() != sandbox.ReadOnly {
		t.Fatalf("the child runs %s, want the parent's read-only", p.Mode())
	}
	if ch := sb.Changes(); len(ch) != 1 || ch[0].Session != "k1" || ch[0].To != sandbox.ReadOnly {
		t.Fatalf("mode changes %+v", ch)
	}
	if _, err := sb.Resolve(bg, sandbox.Request{Session: "k1", Mode: sandbox.WorkspaceWrite}); herr.Kind(err) != sandbox.CodeCeiling {
		t.Fatalf("an explicit wider mode for the child: %v, want %s", err, sandbox.CodeCeiling)
	}
	if _, err := sb.Escalate(bg, sandbox.EscalationRequest{Session: "k1", Mode: sandbox.WorkspaceWrite}); herr.Kind(err) != sandbox.CodeCeiling || asked.Load() != 0 {
		t.Fatalf("an escalation of the child: %v (approver asked %d times), want %s", err, asked.Load(), sandbox.CodeCeiling)
	}
	if err := sb.SetMode(bg, "k1", sandbox.WorkspaceWrite); herr.Kind(err) != sandbox.CodeCeiling {
		t.Fatalf("widening the child past its ceiling: %v, want %s", err, sandbox.CodeCeiling)
	}
	if p := must(sb.Resolve(bg, sandbox.Request{Session: "k1"})); p.Mode() != sandbox.ReadOnly {
		t.Fatalf("after the refused change the child runs %s", p.Mode())
	}
	if p := must(sb.Resolve(bg, sandbox.Request{Session: "lead", Mode: sandbox.WorkspaceWrite})); p.Mode() != sandbox.WorkspaceWrite {
		t.Fatalf("the parent is not capped: %s", p.Mode())
	}

	must(0, act.Dispose(bg))
	if p := must(sb.Resolve(bg, sandbox.Request{Session: "k1", Mode: sandbox.WorkspaceWrite})); p.Mode() != sandbox.WorkspaceWrite {
		t.Fatalf("the released child's cap outlived it: %s", p.Mode())
	}
}

// DH-D-SUBAGENT-2: a fresh child whose start fails before it is published is
// deleted with its run, so its id can be used again; a failed resume keeps
// the stored child.
//
//dsh:test DH-T-SUBAGENT-6
func TestUnpublishedChildIsDeleted(t *testing.T) {
	e := newEnv(t, fakemodel.Reply("ok"))
	rec := record(e.rt)
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	boom := errors.New("boom")
	fail := func(*cordis.Context, agent.Agent) (func() error, error) { return nil, boom }

	s := e.childOf("k1", lead)
	s.Setup = fail
	if _, err := e.rt.Start(c, s); !errors.Is(err, boom) {
		t.Fatalf("the failing start: %v", err)
	}
	if _, _, err := e.sess.OpenRead(bg, "k1"); err == nil {
		t.Fatal("the unpublished child's session is still stored")
	}
	if !slices.Contains(rec.of("k1"), "A4 discard") {
		t.Fatalf("k1 points %v", rec.of("k1"))
	}
	if r := settled(t, must(e.rt.Start(c, e.childOf("k1", lead)))); r.Stop != subagent.StopCompleted {
		t.Fatalf("the reused id: %+v", r)
	}
	if l := e.ledgerOf("lead"); len(l.Runs) != 2 || l.Runs[0].Stop != subagent.StopStartFailed || l.Runs[1].Stop != subagent.StopCompleted {
		t.Fatalf("ledger %+v", l.Runs)
	}

	s = e.childOf("k1", lead)
	s.Resume, s.Setup = true, fail
	if _, err := e.rt.Start(c, s); !errors.Is(err, boom) {
		t.Fatalf("the failing resume: %v", err)
	}
	_, done, err := e.sess.OpenRead(bg, "k1")
	if err != nil {
		t.Fatalf("a failed resume deleted the stored child: %v", err)
	}
	done()
}

// DH-D-SUBAGENT-2, S5: while subagent/settled cannot be made durable the run
// keeps its slot and its result stays unreleased; once the append succeeds
// the result is released after it.
//
//dsh:test DH-T-SUBAGENT-3
func TestSettledNotDurableHoldsTheResult(t *testing.T) {
	e := newEnv(t, fakemodel.Reply("done"))
	e.with(subagent.Config{MaxActive: 1})
	var failing atomic.Bool
	failing.Store(true)
	subagent.SetFault(e.rt, func(typ string) error {
		if typ == subagent.SettledType.Name() && failing.Load() {
			return errors.New("disk full")
		}
		return nil
	})
	subagent.SetRetry(e.rt, time.Millisecond)
	rec := record(e.rt)
	reached, proceed := rec.hold(t, "k1", "S5")
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	act := must(e.rt.Start(c, e.childOf("k1", lead)))
	within(t, reached, "k1's failed S5")

	ctx, cancel := context.WithTimeout(bg, 50*time.Millisecond)
	defer cancel()
	if r, err := act.Result(ctx); err == nil {
		t.Fatalf("the result was released before it was durable: %+v", r)
	}
	if _, err := e.rt.Start(c, e.childOf("k2", lead)); !errors.Is(err, subagent.ErrLimitFanOut) {
		t.Fatalf("a start while k1's settlement is not durable: %v, want %s", err, subagent.CodeLimitFanOut)
	}
	if got := childrenOf(e.ledgerOf("lead").Running()); !slices.Equal(got, []session.ID{"k1"}) {
		t.Fatalf("ledger running %v", got)
	}

	failing.Store(false)
	proceed()
	if r := settled(t, act); r.Stop != subagent.StopCompleted {
		t.Fatalf("result %+v", r)
	}
	pts := rec.of("k1")
	failed, durable, free := slices.Index(pts, "S5 record failed"), slices.Index(pts, "S5 record completed"), slices.Index(pts, "S6 free")
	if failed < 0 || durable < failed || free < durable {
		t.Fatalf("k1 points %v", pts)
	}
	if l := e.ledgerOf("lead"); len(l.Running()) != 0 || l.Runs[0].Stop != subagent.StopCompleted {
		t.Fatalf("ledger %+v", l.Runs)
	}
}

// DH-D-SUBAGENT-1, DH-D-SUBAGENT-3: with a depth limit of 2 a child may
// delegate; a creator stays resident while a run it created with parent
// delivery is open, and that run's settlement wakes it with the notice.
//
//dsh:test DH-T-SUBAGENT-4
func TestCreatorWaitsForItsGrandchild(t *testing.T) {
	e := newEnv(t, fakemodel.Reply("one"), fakemodel.Reply("one"), fakemodel.Reply("woke"))
	e.with(subagent.Config{MaxDepth: 2})
	rec := record(e.rt)
	kWait, kGo := rec.hold(t, "k1", "S1")
	gHeld, gGo := rec.hold(t, "g1", "S5")
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	var g1 subagent.Activation
	s := e.childOf("k1", lead)
	s.Setup = func(_ *cordis.Context, ag agent.Agent) (func() error, error) {
		g := e.childOf("g1", ag.Ref())
		g.Notify = true
		var err error
		g1, err = e.rt.Start(c, g)
		return nil, err
	}
	k1 := must(e.rt.Start(c, s))
	within(t, kWait, "k1 waiting on g1")
	within(t, gHeld, "g1 settling")
	owed, next := e.rt.Unsettled("k1")
	if owed != 1 {
		t.Fatalf("k1 is owed %d unsettled runs before g1 settles, want 1", owed)
	}
	kGo()
	gGo()

	if r := settled(t, g1); r.Stop != subagent.StopCompleted {
		t.Fatalf("g1 %+v", r)
	}
	if r := settled(t, k1); r.Stop != subagent.StopCompleted || r.Output != "woke" {
		t.Fatalf("k1 %+v", r)
	}
	select {
	case <-next:
	default:
		t.Fatal("g1's settlement did not signal Unsettled")
	}
	if owed, _ := e.rt.Unsettled("k1"); owed != 0 {
		t.Fatalf("k1 is owed %d unsettled runs after g1 settled", owed)
	}
	b := e.logOf("k1")
	notice, woke := strings.Index(b, "settled: completed"), strings.Index(b, "woke")
	if notice < 0 || !strings.Contains(b, "subagent-settled") || woke < notice || len(e.tr.Requests()) != 3 {
		t.Fatalf("k1 was not woken by g1's notice: %s", b)
	}
	pts := rec.of("k1")
	wait, closed := slices.Index(pts, "S1 wait 1"), slices.Index(pts, "S1 close")
	if wait < 0 || closed < wait {
		t.Fatalf("k1 points %v", pts)
	}
	if h := g1.Agent().Session().Header(); h.DelegationDepth != 2 || h.Creator != "k1" {
		t.Fatalf("g1 header %+v", h)
	}
	if l := e.ledgerOf("lead"); len(l.Runs) != 2 || len(l.Running()) != 0 {
		t.Fatalf("the root's ledger %+v", l.Runs)
	}
}

// DH-T-SUBAGENT-7: a root resumed after a restart closes the runs its ledger
// left open as interrupted before it takes input, though it never delegates
// again.
//
//dsh:test DH-T-SUBAGENT-7
func TestResumedRootClosesItsOpenRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	st1 := must(sqlite.Open(bg, path))
	e1 := newEnvOn(t, st1, subagent.Config{})
	e1.rootAgent("lead")
	d := must(subagent.StartedType.Draft(subagent.Started{Run: "run_lost", Child: "lost", Creator: "lead",
		Name: "lost", Provider: subagent.ProviderLocal, Kind: subagent.KindSpawn, Depth: 1}))
	must(e1.sess.RecordLogOnly(bg, "lead", []event.Draft{d}, session.LogOnlyOptions{}))
	e1.root.Dispose()
	must(0, st1.Close(bg))

	st2 := must(sqlite.Open(bg, path))
	t.Cleanup(func() { _ = st2.Close(bg) })
	e2 := newEnvOn(t, st2, subagent.Config{})
	must(0, subagent.WatchRoots(e2.root, e2.rt))
	must(e2.reg.Resume(e2.root, agent.CreateOptions{Session: "lead", Model: agent.ModelSelection{Route: route}}))
	s, _ := e2.sess.Get("lead")
	l := must(subagent.ReadLedger(bg, s))
	if len(l.Runs) != 1 || l.Runs[0].Stop != subagent.StopInterrupted || len(l.Running()) != 0 {
		t.Fatalf("the resumed root's ledger %+v", l.Runs)
	}
}

// DH-D-SUBAGENT-2: subagent.manager registers the ledger fold in the
// process's fold registry, so a root's ledger is read through it.
func TestManagerRegistersTheLedgerView(t *testing.T) {
	e := newEnvOn(t, memstore.New(), subagent.Config{}, fakemodel.Reply("done"))
	vr := views.New()
	must(agent.Agents.Provide(e.root, e.reg))
	must(views.Key.Provide(e.root, vr))
	e.mountBoundary()
	must(0, must(e.root.Use(subagent.Component, subagent.Config{})).Wait())
	var rt subagent.Runtime
	var c *cordis.Context
	cf := must(e.root.Inject([]string{subagent.Key.Name()}, func(ctx *cordis.Context) (err error) {
		c = ctx
		rt, err = subagent.Key.Get(ctx)
		return err
	}))
	must(0, cf.Wait())

	lead := e.rootAgent("lead")
	settled(t, must(rt.Start(c, e.childOf("k1", lead))))
	s, _ := e.sess.Get("lead")
	h := must(views.Ensure(vr, subagent.LedgerView()))
	l := must(h.Get(must(vr.Read(bg, s))))
	if len(l.Runs) != 1 || l.Runs[0].Child != "k1" || l.Runs[0].Stop != subagent.StopCompleted {
		t.Fatalf("the ledger through the registry %+v", l.Runs)
	}
}

// flakyRead fails the next read of session id once armed.
type flakyRead struct {
	session.Service
	id    session.ID
	armed atomic.Bool
}

func (f *flakyRead) OpenRead(ctx context.Context, id session.ID) (session.ReadSession, func(), error) {
	if id == f.id && f.armed.CompareAndSwap(true, false) {
		return nil, nil, errors.New("disk hiccup")
	}
	return f.Service.OpenRead(ctx, id)
}

// DH-D-SUBAGENT-2: a start deletes only a child session it created. A stored
// session whose header cannot be read is not taken for absent: the start
// fails and the session keeps its history.
func TestFailedStartKeepsAStoredSessionItCannotRead(t *testing.T) {
	e := newEnv(t, fakemodel.Reply("first"))
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	settled(t, must(e.rt.Start(c, e.childOf("k1", lead))))

	flaky := &flakyRead{Service: e.sess, id: "k1"}
	flaky.armed.Store(true)
	e.with(subagent.Config{}, subagent.WithSessions(flaky))
	if _, err := e.rt.Start(c, e.childOf("k1", lead)); !errors.Is(err, subagent.ErrLedger) {
		t.Fatalf("a start over an unreadable stored child: %v, want %s", err, subagent.CodeLedger)
	}
	if b := e.logOf("k1"); !strings.Contains(b, "first") {
		t.Fatalf("the stored child lost its history: %s", b)
	}
}

// DH-D-SUBAGENT-2, S5: when the manager unloads while subagent/settled cannot
// be made durable (its append, or its flush, fails), the run is released
// marked as such: Result returns it with subagent/ledger-unavailable, and the
// creator is sent no notice that would pass for a settlement. The manager is
// the mounted component and the run's owner a fiber that depends on it, so
// the owner's run settles while the component is already unloading.
func TestUnloadReleasesANonDurableSettlementAsSuch(t *testing.T) {
	for _, stage := range []string{"", "/flush"} {
		t.Run("append"+stage, func(t *testing.T) {
			e := newEnv(t, hang)
			must(agent.Agents.Provide(e.root, e.reg))
			e.mountBoundary()
			mf := must(e.root.Use(subagent.Component, subagent.Config{}))
			must(0, mf.Wait())
			var c *cordis.Context
			cf := must(e.root.Inject([]string{subagent.Key.Name()}, func(ctx *cordis.Context) (err error) {
				c = ctx
				e.rt, err = subagent.Key.Get(ctx)
				return err
			}))
			must(0, cf.Wait())
			subagent.SetRetry(e.rt, time.Millisecond)
			subagent.SetFault(e.rt, func(typ string) error {
				if typ == subagent.SettledType.Name()+stage {
					return errors.New("disk full")
				}
				return nil
			})
			rec := record(e.rt)
			lead := e.rootAgent("lead")
			s := e.childOf("k1", lead)
			s.Notify = true
			act := must(e.rt.Start(c, s))
			waitRequests(t, e.tr, 1)

			unloaded := make(chan struct{})
			go func() { mf.Dispose(); close(unloaded) }()
			within(t, unloaded, "the manager's unload")
			r, err := act.Result(bg)
			if !errors.Is(err, subagent.ErrLedger) || r.Stop != subagent.StopAborted || !strings.Contains(r.Diagnostic, "not recorded: disk full") {
				t.Fatalf("result %+v, %v; want it marked not durable", r, err)
			}
			pts := rec.of("k1")
			if !slices.Contains(pts, "S5 record abandoned") || !slices.Contains(pts, "S7 notice withheld") || slices.ContainsFunc(pts, func(p string) bool { return strings.HasPrefix(p, "S7 notice ") && p != "S7 notice withheld" }) {
				t.Fatalf("k1 points %v", pts)
			}
			ls, _ := e.sess.Get("lead")
			if stage == "" {
				if got := childrenOf(e.ledgerOf("lead").Running()); !slices.Equal(got, []session.ID{"k1"}) {
					t.Fatalf("ledger running %v; the next seed closes it", got)
				}
			} else if ls.Durable() >= ls.Len() {
				t.Fatal("the root's log claims a durable settlement whose flush failed")
			}
		})
	}
}

// DH-D-SUBAGENT-4: the boundary fails closed. A manager with no session
// service, no interaction registry, or no resolver that caps, refuses a child
// of an agent before anything of it exists; a component's own child crosses
// no boundary. The manager component waits for all three, mounted late.
func TestBoundaryServicesAreRequired(t *testing.T) {
	e := newEnv(t, fakemodel.Reply("done"))
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	for name, rt := range map[string]subagent.Runtime{
		"no services":     subagent.New(e.reg, subagent.WithSessions(e.sess)),
		"no sessions":     subagent.New(e.reg, e.boundary()...),
		"no interactions": subagent.New(e.reg, subagent.WithSessions(e.sess), e.boundary()[1]),
		"a resolver that cannot cap": subagent.New(e.reg, subagent.WithSessions(e.sess), e.boundary()[0],
			subagent.WithSandbox(struct{ sandbox.Resolver }{})),
	} {
		if _, err := rt.Start(c, e.childOf("k1", lead)); !errors.Is(err, subagent.ErrBoundary) {
			t.Fatalf("%s: %v, want %s", name, err, subagent.CodeBoundary)
		}
		if _, _, err := e.sess.OpenRead(bg, "k1"); err == nil {
			t.Fatalf("%s: the refused child was stored", name)
		}
		if l := e.ledgerOf("lead"); len(l.Runs) != 0 {
			t.Fatalf("%s: ledger %+v", name, l.Runs)
		}
		e.rt = rt
	}
	if r := settled(t, must(e.rt.Start(c, e.spec("k2")))); r.Stop != subagent.StopCompleted {
		t.Fatalf("a component's own child %+v", r)
	}

	must(agent.Agents.Provide(e.root, e.reg))
	must(e.root.Use(subagent.Component, subagent.Config{}))
	got := make(chan struct{})
	once := sync.OnceFunc(func() { close(got) })
	must(e.root.Inject([]string{subagent.Key.Name()}, func(*cordis.Context) error { once(); return nil }))
	select {
	case <-got:
		t.Fatal("the manager was provided without its boundary services")
	case <-time.After(50 * time.Millisecond):
	}
	must(human.Key.Provide(e.root, human.Registry(human.New())))
	must(sandbox.ResolverKey.Provide(e.root, sandbox.Resolver(&sandboxtest.Resolver{Default: sandbox.WorkspaceWrite})))
	select {
	case <-got:
		t.Fatal("the manager was provided without the session service")
	case <-time.After(50 * time.Millisecond):
	}
	must(session.Key.Provide(e.root, e.sess))
	within(t, got, "the manager once its services are mounted")
}
