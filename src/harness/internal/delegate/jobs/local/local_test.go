package local

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
)

// fakeClock is virtual time: timers fire only on Advance.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	at   time.Time
	f    func()
	dead bool
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Unix(1_700_000_000, 0)} }

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

func (c *fakeClock) AfterFunc(d time.Duration, f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{at: c.now.Add(d), f: f}
	c.timers = append(c.timers, t)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		was := !t.dead
		t.dead = true
		return was
	}
}

// Advance moves time by d and runs every timer due, outside the lock.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []func()
	for _, t := range c.timers {
		if !t.dead && !t.at.After(c.now) {
			t.dead = true
			due = append(due, t.f)
		}
	}
	c.mu.Unlock()
	for _, f := range due {
		f()
	}
}

type fakeAgent struct {
	ref   agent.Ref
	sc    *scope.Scope
	state agent.State
	// send, when set, receives what agent.Send queues.
	send func(agent.InboxMessage)
}

func (a *fakeAgent) Send(_ context.Context, _ agent.List, m agent.InboxMessage) (agent.Receipt, error) {
	if a.send == nil {
		return agent.Receipt{}, errors.New("takes no input")
	}
	a.send(m)
	return agent.Receipt{MessageID: m.ID}, nil
}

func (a *fakeAgent) Ref() agent.Ref               { return a.ref }
func (a *fakeAgent) Session() session.ReadSession { return nil }
func (a *fakeAgent) Scope() *cordis.Context       { return a.sc.Ctx() }
func (a *fakeAgent) ScopeKey() scope.Key          { return a.sc.Key() }
func (a *fakeAgent) Status() agent.Status         { return agent.StatusIdle }
func (a *fakeAgent) State() agent.State           { return a.state }
func (a *fakeAgent) Close(context.Context) error  { return a.sc.Close() }

type fakeAgents map[agent.Ref]*fakeAgent

func (f fakeAgents) Resolve(r agent.Ref) (agent.Agent, error) {
	if a, ok := f[r]; ok {
		return a, nil
	}
	return nil, errors.New("no such agent")
}

type env struct {
	root   *cordis.Context
	tab    scope.Table
	agents fakeAgents
	clock  *fakeClock
	reg    *Registry
}

func newEnv(t *testing.T, c Config) *env {
	t.Helper()
	root := cordis.New()
	t.Cleanup(func() { root.Dispose() })
	e := &env{root: root, tab: scope.NewTable(root), agents: fakeAgents{}, clock: newFakeClock()}
	e.reg = New(e.agents, WithConfig(c), WithClock(e.clock))
	t.Cleanup(e.reg.Close)
	if _, err := e.reg.RegisterKind(root, "shell"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.reg.AttachController(root, "test"); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) agent(t *testing.T, id string) *fakeAgent {
	t.Helper()
	sc, err := e.tab.New(e.root, "agent "+id)
	if err != nil {
		t.Fatal(err)
	}
	a := &fakeAgent{ref: agent.Ref{Session: session.ID(id)}, sc: sc, state: agent.StateLive}
	e.agents[a.ref] = a
	return a
}

// held starts a job whose Run hands its Handle out and blocks until stopped
// (or, with ignore, until release is closed).
func (e *env) held(t *testing.T, a *fakeAgent, ignore bool, release chan struct{}) (jobs.ID, jobs.Handle) {
	t.Helper()
	hc := make(chan jobs.Handle, 1)
	id, err := e.reg.Start(context.Background(), jobs.Spec{Kind: "shell", Owner: a.ref,
		Run: func(ctx context.Context, h jobs.Handle) jobs.Outcome {
			hc <- h
			if ignore {
				<-release
			} else {
				<-ctx.Done()
			}
			return jobs.Outcome{Status: jobs.StatusFailed}
		}})
	if err != nil {
		t.Fatal(err)
	}
	return id, <-hc
}

// eventually checks fact, then lets a millisecond of the bubble's virtual time
// pass (clock.Advance) between checks, until fact holds; it reports false once
// within of virtual time has passed without it. Call it only inside clock.Run.
func eventually(within time.Duration, fact func() bool) bool {
	for end := time.Now().Add(within); ; clock.Advance(time.Millisecond) {
		if fact() {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// toldOf waits up to 5s until the settlement of id has been told to the
// registry's subscribers, which is when its admission slot frees and it
// becomes a retention candidate (Wait returns before that). Call it only
// inside clock.Run.
func toldOf(t *testing.T, r *Registry, id jobs.ID) {
	t.Helper()
	if !eventually(5*time.Second, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		j := r.jobs[id]
		return j == nil || j.told
	}) {
		t.Fatalf("the settlement of %s was not told", id)
	}
}

// Scenario "Chunk ring stays bounded": a 64 KiB ring, a job writing 5 MiB;
// a reader peeks and commits in steps. The ring never holds more than its
// bound, dropped ranges come back as a gap, and no byte is returned twice.
//
//dsh:test DH-T-JOBS-2
func TestChunkRingStaysBounded(t *testing.T) {
	const budget, total, step = 64 << 10, 5 << 20, 4 << 10
	e := newEnv(t, Config{RetainBytes: budget})
	a := e.agent(t, "s1")
	id, h := e.held(t, a, false, nil)
	c := jobs.AgentCaller(a.ref)

	var seen, gaps, next int64
	gapped := false
	chunk := []byte(strings.Repeat("x", step))
	for written := 0; written < total; written += step {
		h.Append(jobs.Stdout, chunk)
		e.reg.mu.Lock()
		held := e.reg.jobs[id].ring.held
		e.reg.mu.Unlock()
		if held > budget {
			t.Fatalf("ring holds %d bytes, bound %d", held, budget)
		}
		// The reader lags: it reads only every 40 writes (160 KiB).
		if (written/step)%40 != 39 {
			continue
		}
		rd, tok, err := e.reg.Peek(id, c)
		if err != nil {
			t.Fatal(err)
		}
		again, _, _ := e.reg.Peek(id, c)
		if again.From != rd.From || again.To != rd.To {
			t.Fatalf("peek moved the cursor: %v-%v then %v-%v", rd.From, rd.To, again.From, again.To)
		}
		if rd.From < next {
			t.Fatalf("read from %d returns bytes before %d again", rd.From, next)
		}
		if rd.Gap != rd.From-next {
			t.Fatalf("gap %d, want %d", rd.Gap, rd.From-next)
		}
		gapped = gapped || rd.Gap > 0
		if err := e.reg.Commit(id, tok); err != nil {
			t.Fatal(err)
		}
		if err := e.reg.Commit(id, tok); !errors.Is(err, jobs.ErrStaleToken) {
			t.Fatalf("second commit of one token: %v, want stale-token", err)
		}
		seen += int64(len(rd.Text))
		gaps += rd.Gap
		next = rd.To
	}
	if !gapped {
		t.Fatal("a lagging reader saw no gap marker")
	}
	rd, tok, _ := e.reg.Peek(id, c)
	_ = e.reg.Commit(id, tok)
	seen, gaps = seen+int64(len(rd.Text)), gaps+rd.Gap
	if seen+gaps != total {
		t.Fatalf("read %d + gaps %d != written %d", seen, gaps, total)
	}
	if v, _ := e.reg.Get(id, c); v.Written != total || v.Unread != 0 {
		t.Fatalf("view written %d unread %d", v.Written, v.Unread)
	}
	// An observer read below the window is lossy and never moves the cursor.
	h.Append(jobs.Stdout, []byte("tail"))
	or, err := e.reg.ReadAt(id, 0, c)
	if err != nil || !or.Lossy || or.To != total+4 || or.From != or.To-int64(len(or.Text)) {
		t.Fatalf("observer read %d-%d lossy %v: %v", or.From, or.To, or.Lossy, err)
	}
	if rd, _, _ := e.reg.Peek(id, c); rd.From != total || string(rd.Text) != "tail" || rd.Gap != 0 {
		t.Fatalf("cursor moved by an observer read: %d %q", rd.From, rd.Text)
	}
}

// A chunk larger than the ring keeps its tail, cut to a rune start.
//
//dsh:test DH-T-JOBS-2
func TestOversizedChunkKeepsValidUTF8Tail(t *testing.T) {
	r := newRing(10)
	r.append([]byte(strings.Repeat("é", 8))) // 16 bytes
	text, at, lossy := r.read(0, 0)
	if !utf8.Valid(text) || len(text) > 10 || at != 16-int64(len(text)) || !lossy {
		t.Fatalf("text %q at %d lossy %v", text, at, lossy)
	}
	if text, _, _ = r.read(at, 3); string(text) != "é" {
		t.Fatalf("limit cut mid-rune: %q", text)
	}
}

// DH-D-JOBS-1 admission refuses in a fixed order and leaves nothing behind.
//
//dsh:test DH-T-JOBS-1
func TestAdmissionOrder(t *testing.T) { clock.Run(t, testAdmissionOrder) }

func testAdmissionOrder(t *testing.T) {
	e := newEnv(t, Config{MaxConcurrentJobsPerOwner: 1})
	a := e.agent(t, "s1")
	run := func(ctx context.Context, _ jobs.Handle) jobs.Outcome { <-ctx.Done(); return jobs.Outcome{} }
	spec := func(kind string, r agent.Ref) jobs.Spec { return jobs.Spec{Kind: kind, Owner: r, Run: run} }

	cases := []struct {
		name string
		s    jobs.Spec
		want error
	}{
		{"no run", jobs.Spec{Kind: "shell", Owner: a.ref}, jobs.ErrInvalid},
		{"unknown kind", spec("mcp", a.ref), jobs.ErrUnknownKind},
		{"no owner", spec("shell", agent.Ref{Session: "ghost"}), jobs.ErrOwnerInactive},
	}
	for _, c := range cases {
		if _, err := e.reg.Start(context.Background(), c.s); !errors.Is(err, c.want) {
			t.Fatalf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	a.state = agent.StateClosing
	if _, err := e.reg.Start(context.Background(), spec("shell", a.ref)); !errors.Is(err, jobs.ErrOwnerInactive) {
		t.Fatalf("closing owner: %v", err)
	}
	a.state = agent.StateLive

	other := cordis.New()
	t.Cleanup(func() { other.Dispose() })
	osc, err := scope.NewTable(other).New(other, "stray")
	if err != nil {
		t.Fatal(err)
	}
	stray := &fakeAgent{ref: agent.Ref{Session: "stray"}, sc: osc, state: agent.StateLive}
	e.agents[stray.ref] = stray
	if _, err := e.reg.Start(context.Background(), spec("shell", stray.ref)); !errors.Is(err, jobs.ErrNoController) {
		t.Fatalf("uncontrolled owner: %v", err)
	}
	// A controller in a scope the owner's scope encloses (a preset's) serves it
	// while attached.
	ptab := scope.NewTable(other)
	psc, err := ptab.New(other, "preset")
	if err != nil {
		t.Fatal(err)
	}
	asc, err := ptab.New(other, "bound")
	if err != nil {
		t.Fatal(err)
	}
	bound := &fakeAgent{ref: agent.Ref{Session: "bound"}, sc: asc, state: agent.StateLive}
	e.agents[bound.ref] = bound
	ctl, err := e.reg.AttachController(psc.Ctx(), "preset")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.reg.Start(context.Background(), spec("shell", bound.ref)); !errors.Is(err, jobs.ErrNoController) {
		t.Fatalf("owner not yet enclosing the controller's scope: %v", err)
	}
	if err := asc.SetEnclosing(psc.Key()); err != nil {
		t.Fatal(err)
	}
	bj, err := e.reg.Start(context.Background(), spec("shell", bound.ref))
	if err != nil {
		t.Fatalf("owner enclosing the controller's scope: %v", err)
	}
	if _, err := e.reg.Kill(bj, jobs.Caller{Principal: true}, "done"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.reg.Wait(context.Background(), bj, jobs.Caller{Principal: true}); err != nil {
		t.Fatal(err)
	}
	if err := e.reg.Remove(bj, jobs.Caller{Principal: true}); err != nil {
		t.Fatal(err)
	}
	// A Remove while subscribers are told takes effect as they return.
	toldOf(t, e.reg, bj)
	ctl.Dispose()
	if _, err := e.reg.Start(context.Background(), spec("shell", bound.ref)); !errors.Is(err, jobs.ErrNoController) {
		t.Fatalf("after the controller is gone: %v", err)
	}

	if _, err := e.reg.Start(context.Background(), spec("shell", a.ref)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.reg.Start(context.Background(), spec("shell", a.ref)); !errors.Is(err, jobs.ErrCapacity) {
		t.Fatalf("over cap: %v", err)
	}
	if n := len(e.reg.List(jobs.Caller{Principal: true})); n != 1 {
		t.Fatalf("%d records after refusals, want 1", n)
	}
	only := e.reg.List(jobs.AgentCaller(a.ref))[0].ID
	if _, err := e.reg.Kill(only, jobs.AgentCaller(stray.ref), ""); !errors.Is(err, jobs.ErrForeign) {
		t.Fatalf("kill by another session: %v", err)
	}
	if _, err := e.reg.RegisterKind(e.root, "shell"); !errors.Is(err, jobs.ErrKindTaken) {
		t.Fatalf("second shell kind: %v", err)
	}
	e.reg.Close()
	if _, err := e.reg.Start(context.Background(), spec("shell", a.ref)); !errors.Is(err, jobs.ErrClosed) {
		t.Fatalf("closed: %v", err)
	}
}

// Kill settles killed when the producer stops; one that ignores its context
// is force-settled failed after stopGrace, detached, and its late return
// changes nothing but the detached flag (first outcome wins).
//
//dsh:test DH-T-JOBS-3
func TestKillGraceAndFirstOutcomeWins(t *testing.T) { clock.Run(t, testKillGraceAndFirstOutcomeWins) }

func testKillGraceAndFirstOutcomeWins(t *testing.T) {
	e := newEnv(t, Config{StopGrace: 5 * time.Second, MaxConcurrentJobsPerOwner: 1})
	a := e.agent(t, "s1")
	c := jobs.AgentCaller(a.ref)

	id, _ := e.held(t, a, false, nil)
	if _, err := e.reg.Kill(id, c, "user asked"); err != nil {
		t.Fatal(err)
	}
	v, err := e.reg.Wait(context.Background(), id, c)
	if err != nil || v.Status != jobs.StatusKilled || v.Settled.Cause != jobs.CauseKilled || !v.Settled.ProducerReported {
		t.Fatalf("killed: %+v %v", v.Settled, err)
	}
	if k, _ := e.reg.Kill(id, c, ""); !k.AlreadySettled {
		t.Fatal("second kill is not already-settled")
	}
	toldOf(t, e.reg, id)

	release := make(chan struct{})
	id2, _ := e.held(t, a, true, release)
	_, _ = e.reg.Kill(id2, c, "")
	if v, _ := e.reg.Get(id2, c); v.Status != jobs.StatusStopping {
		t.Fatalf("before grace: %s", v.Status)
	}
	e.clock.Advance(5 * time.Second)
	v, _ = e.reg.Wait(context.Background(), id2, c)
	if v.Status != jobs.StatusFailed || v.Settled.ProducerReported || !v.Detached {
		t.Fatalf("forced: %+v detached %v", v.Settled, v.Detached)
	}
	// The forced settlement freed the owner's one slot once told.
	toldOf(t, e.reg, id2)
	id3, _ := e.held(t, a, false, nil)
	_, _ = e.reg.Kill(id3, c, "")
	close(release)
	eventually(5*time.Second, func() bool {
		v, _ = e.reg.Get(id2, c)
		return !v.Detached
	})
	if v.Detached || v.Status != jobs.StatusFailed || v.Settled.ProducerReported {
		t.Fatalf("after late return: %+v detached %v", v.Settled, v.Detached)
	}
}

// A deadline stops the job with cause deadline.
func TestDeadline(t *testing.T) {
	e := newEnv(t, Config{})
	a := e.agent(t, "s1")
	id, err := e.reg.Start(context.Background(), jobs.Spec{Kind: "shell", Owner: a.ref, Deadline: time.Minute,
		Run: func(ctx context.Context, _ jobs.Handle) jobs.Outcome { <-ctx.Done(); return jobs.Outcome{} }})
	if err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Minute)
	v, _ := e.reg.Wait(context.Background(), id, jobs.AgentCaller(a.ref))
	if v.Status != jobs.StatusKilled || v.Settled.Cause != jobs.CauseDeadline {
		t.Fatalf("%+v", v.Settled)
	}
}

// Closing the owner's scope tears its jobs down; other sessions cannot reach
// them; settled records are capped per owner.
//
//dsh:test DH-T-JOBS-3
func TestOwnershipTeardownAndRetention(t *testing.T) { clock.Run(t, testOwnershipTeardownAndRetention) }

func testOwnershipTeardownAndRetention(t *testing.T) {
	e := newEnv(t, Config{MaxSettledPerOwner: 2})
	a, b := e.agent(t, "s1"), e.agent(t, "s2")
	id, _ := e.held(t, a, false, nil)
	if _, err := e.reg.Get(id, jobs.AgentCaller(b.ref)); !errors.Is(err, jobs.ErrForeign) {
		t.Fatalf("foreign get: %v", err)
	}
	if _, err := e.reg.Get(id, jobs.Caller{Principal: true}); err != nil {
		t.Fatalf("principal get: %v", err)
	}
	if err := a.sc.Close(); err != nil {
		t.Fatal(err)
	}
	v, _ := e.reg.Get(id, jobs.AgentCaller(a.ref))
	if v.Status != jobs.StatusKilled || v.Settled.Cause != jobs.CauseTeardown {
		t.Fatalf("teardown: %+v", v.Settled)
	}

	ok := func(context.Context, jobs.Handle) jobs.Outcome { return jobs.Outcome{Status: jobs.StatusCompleted} }
	for range 3 {
		id, err := e.reg.Start(context.Background(), jobs.Spec{Kind: "shell", Owner: b.ref, Run: ok})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = e.reg.Wait(context.Background(), id, jobs.AgentCaller(b.ref))
		toldOf(t, e.reg, id)
	}
	if n := len(e.reg.List(jobs.AgentCaller(b.ref))); n != 2 {
		t.Fatalf("%d settled records kept, want 2", n)
	}
}
