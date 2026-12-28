package local

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
)

// An oversized append whose kept tail starts after the held chunks end drops
// them, so the window has no hole: a reader gets the gap once and never a
// byte twice (budget 10: "a", then six U+00E9 and "x").
func TestOversizedAppendKeepsWindowContiguous(t *testing.T) {
	e := newEnv(t, Config{RetainBytes: 10})
	a := e.agent(t, "s1")
	id, h := e.held(t, a, false, nil)
	c := jobs.AgentCaller(a.ref)
	h.Append(jobs.Stdout, []byte("a"))
	h.Append(jobs.Stdout, []byte(strings.Repeat("é", 6)+"x"))

	rd, tok, err := e.reg.Peek(id, c)
	if err != nil {
		t.Fatal(err)
	}
	if rd.From != 5 || rd.To != 14 || rd.Gap != 5 || string(rd.Text) != strings.Repeat("é", 4)+"x" {
		t.Fatalf("read %d-%d gap %d %q", rd.From, rd.To, rd.Gap, rd.Text)
	}
	if err := e.reg.Commit(id, tok); err != nil {
		t.Fatal(err)
	}
	h.Append(jobs.Stdout, []byte("yz"))
	rd, _, err = e.reg.Peek(id, c)
	if err != nil || rd.From != 14 || rd.Gap != 0 || string(rd.Text) != "yz" {
		t.Fatalf("next read %d gap %d %q, %v", rd.From, rd.Gap, rd.Text, err)
	}
}

// A job whose Run returns at once is still announced before it settles: every
// subscriber sees started, then settled.
func TestStartedPrecedesSettled(t *testing.T) {
	e := newEnv(t, Config{MaxConcurrentJobsPerOwner: 100})
	a := e.agent(t, "s1")
	var mu sync.Mutex
	seen := map[jobs.ID][]jobs.EventKind{}
	settled := make(chan jobs.ID, 64)
	if _, err := e.reg.Subscribe(e.root, jobs.Filter{}, func(ev jobs.Event) {
		mu.Lock()
		seen[ev.View.ID] = append(seen[ev.View.ID], ev.Kind)
		mu.Unlock()
		if ev.Kind == jobs.EventSettled {
			settled <- ev.View.ID
		}
	}); err != nil {
		t.Fatal(err)
	}
	var ids []jobs.ID
	for range 50 {
		id, err := e.reg.Start(context.Background(), jobs.Spec{Kind: "shell", Owner: a.ref,
			Run: func(context.Context, jobs.Handle) jobs.Outcome { return jobs.Outcome{Status: jobs.StatusCompleted} }})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.reg.Wait(context.Background(), id, jobs.AgentCaller(a.ref)); err != nil {
			t.Fatal(err)
		}
		// Wait returns once the job is settled; the settled event is
		// delivered after that, so wait for its receipt too.
		select {
		case got := <-settled:
			if got != id {
				t.Fatalf("settled event for %s, want %s", got, id)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no settled event for %s", id)
		}
		ids = append(ids, id)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, id := range ids {
		if got := seen[id]; len(got) != 2 || got[0] != jobs.EventStarted || got[1] != jobs.EventSettled {
			t.Fatalf("job %s events %v", id, got)
		}
	}
}

// A Close that reaches a job between reserve and launch stops it: the job is
// cancellable from the moment it is visible, so Close returns once the
// launched Run sees its cancelled context, and the job settles teardown.
func TestCloseBetweenReserveAndLaunch(t *testing.T) { clock.Run(t, testCloseBetweenReserveAndLaunch) }

func testCloseBetweenReserveAndLaunch(t *testing.T) {
	e := newEnv(t, Config{})
	a := e.agent(t, "s1")
	j, ctx := e.reg.reserve(jobs.Spec{Kind: "shell", Owner: a.ref,
		Run: func(ctx context.Context, _ jobs.Handle) jobs.Outcome {
			<-ctx.Done()
			return jobs.Outcome{Status: jobs.StatusFailed}
		}})
	closed := make(chan struct{})
	launched := false
	go func() { e.reg.Close(); close(closed) }()
	t.Cleanup(func() {
		// Close waits on every reserved job, and only launch releases a
		// reservation: an assertion that ends the test before the launch
		// below would leave Close, and this goroutine, blocked for good. The
		// job's context is cancelled here too, so a Close that never stopped
		// it cannot leave its Run waiting on a live context.
		if !launched {
			j.cancel(errors.New("test ended before launch"))
			if err := e.reg.launch(ctx, a, j); err != nil {
				t.Errorf("releasing the reserved job: %v", err)
			}
		}
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Error("goroutine not released")
		}
	})
	if !eventually(5*time.Second, func() bool {
		e.reg.mu.Lock()
		defer e.reg.mu.Unlock()
		return j.status == jobs.StatusStopping
	}) {
		t.Fatal("Close never stopped the reserved job")
	}
	// stop shows the status before it cancels, so the cancel may come just after.
	if !eventually(5*time.Second, func() bool { return ctx.Err() != nil }) {
		t.Fatal("a stopped reserved job's context is live")
	}
	err := e.reg.launch(ctx, a, j)
	launched = true
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close hung on a job stopped before launch")
	}
	if j.settled == nil || j.settled.Cause != jobs.CauseTeardown || !j.settled.ProducerReported {
		t.Fatalf("settlement %+v", j.settled)
	}
}

// A launch on an owner scope that already closed leaves nothing: no record,
// no event, no goroutine, and a Close waiting on it returns.
func TestLaunchOnClosedOwnerLeavesNothing(t *testing.T) {
	e := newEnv(t, Config{})
	a := e.agent(t, "s1")
	var events atomic.Int32
	if _, err := e.reg.Subscribe(e.root, jobs.Filter{}, func(jobs.Event) { events.Add(1) }); err != nil {
		t.Fatal(err)
	}
	ran := false
	j, ctx := e.reg.reserve(jobs.Spec{Kind: "shell", Owner: a.ref,
		Run: func(context.Context, jobs.Handle) jobs.Outcome { ran = true; return jobs.Outcome{} }})
	if err := a.sc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := e.reg.launch(ctx, a, j); !errors.Is(err, jobs.ErrOwnerInactive) {
		t.Fatalf("launch on a closed scope: %v", err)
	}
	if _, err := e.reg.Get(j.id, jobs.AgentCaller(a.ref)); !errors.Is(err, jobs.ErrNotFound) {
		t.Fatalf("discarded job still listed: %v", err)
	}
	e.reg.Close()
	if ran || events.Load() != 0 {
		t.Fatalf("ran %v, events %d", ran, events.Load())
	}
}

// An owner scope disposed while the job's effect is being acquired runs the
// job's cleanup on the acquisition's stack: Start refuses the job instead of
// waiting there for a job it has not launched, and the disposal returns.
func TestOwnerDisposedDuringAcquisition(t *testing.T) {
	clock.Run(t, testOwnerDisposedDuringAcquisition)
}

func testOwnerDisposedDuringAcquisition(t *testing.T) {
	e := newEnv(t, Config{})
	a := e.agent(t, "s1")
	var events atomic.Int32
	if _, err := e.reg.Subscribe(e.root, jobs.Filter{}, func(jobs.Event) { events.Add(1) }); err != nil {
		t.Fatal(err)
	}
	disposed := make(chan error, 1)
	closerDone := make(chan struct{})
	e.reg.acquireHook = func(j *job) {
		var h *cordis.EffectHandle
		for _, eh := range a.Scope().Fiber().Effects() {
			if eh.Label() == "job "+string(j.id) {
				h = eh
			}
		}
		if h == nil {
			t.Error("the job's effect is not on the owner's fiber")
			close(closerDone)
			return
		}
		go func() { defer close(closerDone); disposed <- a.sc.Close() }()
		if !eventually(5*time.Second, func() bool { return !h.Alive() }) {
			t.Error("the owner's effect outlived its scope's close")
		}
	}
	ran := atomic.Bool{}
	started := make(chan error, 1)
	startCtx, cancelStart := context.WithCancel(context.Background())
	startDone := make(chan struct{})
	go func() {
		defer close(startDone)
		_, err := e.reg.Start(startCtx, jobs.Spec{Kind: "shell", Owner: a.ref,
			Run: func(context.Context, jobs.Handle) jobs.Outcome { ran.Store(true); return jobs.Outcome{} }})
		started <- err
	}()
	t.Cleanup(func() {
		cancelStart()
		for _, done := range []chan struct{}{startDone, closerDone} {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("goroutine not released")
			}
		}
	})
	select {
	case err := <-started:
		if !errors.Is(err, jobs.ErrOwnerInactive) {
			t.Fatalf("Start on a scope closed during acquisition: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Start hung on a scope closed during acquisition")
	}
	select {
	case <-disposed:
	case <-time.After(5 * time.Second):
		t.Fatal("the owner's disposal hung")
	}
	if l := e.reg.List(jobs.AgentCaller(a.ref)); len(l) != 0 {
		t.Fatalf("list after refusal: %v", l)
	}
	e.reg.Close()
	if ran.Load() || events.Load() != 0 {
		t.Fatalf("ran %v, events %d", ran.Load(), events.Load())
	}
}

// lifeAgent is a stub agent whose session is the real one of its id.
type lifeAgent struct {
	ref agent.Ref
	h   session.Handle
	sc  *scope.Scope
	in  *agent.Inbox
}

func (a *lifeAgent) Inbox() *agent.Inbox { return a.in }
func (a *lifeAgent) Send(ctx context.Context, l agent.List, m agent.InboxMessage) (agent.Receipt, error) {
	return a.in.Send(ctx, l, m)
}

func (a *lifeAgent) Ref() agent.Ref               { return a.ref }
func (a *lifeAgent) Session() session.ReadSession { return a.h }
func (a *lifeAgent) Scope() *cordis.Context       { return a.sc.Ctx() }
func (a *lifeAgent) ScopeKey() scope.Key          { return a.sc.Key() }
func (a *lifeAgent) Status() agent.Status         { return agent.StatusIdle }
func (a *lifeAgent) State() agent.State           { return agent.StateLive }

// Close ends the agent's scope (its jobs settle teardown) before its session's
// final flush, the order of the real agent's disposal.
func (a *lifeAgent) Close(ctx context.Context) error {
	_ = a.sc.Close()
	return a.h.Close(ctx)
}

// world is a host: a session service on store st, an agent registry whose
// factory resumes a session when st has it, and a jobs registry bound to both.
type world struct {
	root     *cordis.Context
	sessions session.Service
	agents   agent.Registry
	reg      *Registry
	last     *lifeAgent
	notify   *cordis.EffectHandle
	// refuse fails every append of an agent's inbox while set.
	refuse atomic.Bool
}

// refusingLog is an inbox log whose appends fail while on is set.
type refusingLog struct {
	session.Handle
	on *atomic.Bool
}

func (l refusingLog) Append(ctx context.Context, d event.Draft) (event.Receipt, error) {
	if l.on.Load() {
		return event.Receipt{}, errors.New("injected inbox append failure")
	}
	return l.Handle.Append(ctx, d)
}

func (l refusingLog) AppendGroup(ctx context.Context, ds []event.Draft) ([]event.Receipt, error) {
	if l.on.Load() {
		return nil, errors.New("injected inbox append failure")
	}
	return l.Handle.AppendGroup(ctx, ds)
}

// deadHost finds no session once dead is set: a host that died writes nothing.
type deadHost struct {
	session.Service
	dead *atomic.Bool
}

func (s deadHost) Get(id session.ID) (session.Session, bool) {
	if s.dead.Load() {
		return nil, false
	}
	return s.Service.Get(id)
}

func newWorld(t *testing.T, st *memstore.Store, wrap func(session.Service) Sessions) *world {
	t.Helper()
	ctx := context.Background()
	root := cordis.New()
	t.Cleanup(root.Dispose)
	w := &world{root: root, sessions: session.NewService(root, st, session.Config{}), agents: agent.NewRegistry(root)}
	tab := scope.NewTable(root)
	if _, err := w.agents.SetFactory(root, agent.FactoryFunc(func(owner *cordis.Context, o agent.CreateOptions, ref agent.Ref) (agent.Instance, error) {
		h, _, err := w.sessions.Open(ctx, owner, o.Session, session.OpenOptions{})
		if err != nil {
			h, err = w.sessions.Create(ctx, owner, session.CreateOptions{Header: session.Header{ID: string(o.Session)}})
		}
		if err != nil {
			return nil, err
		}
		sc, err := tab.New(owner, ref.String())
		if err != nil {
			return nil, err
		}
		in, err := agent.OpenInbox(ctx, refusingLog{h, &w.refuse})
		if err != nil {
			return nil, err
		}
		w.last = &lifeAgent{ref: ref, h: h, sc: sc, in: in}
		return w.last, nil
	})); err != nil {
		t.Fatal(err)
	}
	var ss Sessions = w.sessions
	if wrap != nil {
		ss = wrap(w.sessions)
	}
	w.reg = New(w.agents, WithSessions(ss))
	t.Cleanup(w.reg.Close)
	for _, err := range []error{
		func() error { _, err := w.reg.RegisterKind(root, "shell"); return err }(),
		func() error { _, err := w.reg.AttachController(root, "test"); return err }(),
		func() error { _, err := w.reg.Bind(root); return err }(),
		func() (err error) { w.notify, err = w.reg.Notify(root); return err }(),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return w
}

// block is a job that runs until it is stopped.
func block(owner agent.Ref) jobs.Spec {
	return jobs.Spec{Kind: "shell", Label: "sleep 60", Owner: owner, Run: func(ctx context.Context, _ jobs.Handle) jobs.Outcome {
		<-ctx.Done()
		return jobs.Outcome{Status: jobs.StatusFailed}
	}}
}

// jobEvents is the job/* events of session id's log, as "type:jobId[:cause]".
func jobEvents(t *testing.T, w *world, id session.ID) []string {
	t.Helper()
	h, ok := w.sessions.Get(id)
	if !ok {
		t.Fatalf("session %s is not live", id)
	}
	evs, err := h.Read(context.Background(), 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, ev := range evs {
		switch ev.Type() {
		case jobs.RegisteredType.Name():
			r, err := jobs.RegisteredType.As(ev)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, "registered:"+string(r.JobID))
		case jobs.SettledType.Name():
			s, err := jobs.SettledType.As(ev)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, "settled:"+string(s.JobID)+":"+string(s.Cause))
		}
	}
	return out
}

// settledFails is a session whose job/settled appends fail while on is set.
type settledFails struct {
	session.Session
	on *atomic.Bool
}

func (s settledFails) Append(ctx context.Context, d event.Draft) (event.Receipt, error) {
	if s.on.Load() && d.Type() == jobs.SettledType.Name() {
		return event.Receipt{}, errors.New("injected job/settled failure")
	}
	return s.Session.Append(ctx, d)
}

type failingSettles struct {
	session.Service
	on *atomic.Bool
}

func (s failingSettles) Get(id session.ID) (session.Session, bool) {
	h, ok := s.Service.Get(id)
	if !ok {
		return nil, false
	}
	return settledFails{h, s.on}, true
}

// DH-D-JOBS-2: job/registered lands in the owner's log when the job starts;
// disposing the owner settles the job teardown and writes job/settled before
// the session's final flush; the next incarnation finds nothing to close.
//
//dsh:test DH-T-JOBS-4
func TestJobJournalTeardownBeforeFinalFlush(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, memstore.New(), nil)
	a1, err := w.agents.Create(w.root, agent.CreateOptions{Session: "s-jobs"})
	if err != nil {
		t.Fatal(err)
	}
	id, err := w.reg.Start(ctx, block(a1.Agent().Ref()))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(jobEvents(t, w, "s-jobs"), ","); got != "registered:"+string(id) {
		t.Fatalf("log after start %s", got)
	}
	if err := a1.Dispose(ctx); err != nil {
		t.Fatal(err)
	}
	a2, err := w.agents.Create(w.root, agent.CreateOptions{Session: "s-jobs"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a2.Dispose(ctx) })
	want := "registered:" + string(id) + ",settled:" + string(id) + ":teardown"
	if got := strings.Join(jobEvents(t, w, "s-jobs"), ","); got != want {
		t.Fatalf("log after resume %s, want %s", got, want)
	}
}

// DH-D-JOBS-2: a job/settled append that fails never blocks the owner's
// disposal; the next incarnation writes the job's real settlement, which the
// registry still holds, rather than host-exit.
//
//dsh:test DH-T-JOBS-4
func TestJobJournalFailedAppendDoesNotBlockCleanup(t *testing.T) {
	ctx := context.Background()
	var on atomic.Bool
	on.Store(true)
	w := newWorld(t, memstore.New(), func(s session.Service) Sessions { return failingSettles{s, &on} })
	a1, err := w.agents.Create(w.root, agent.CreateOptions{Session: "s-fail"})
	if err != nil {
		t.Fatal(err)
	}
	id, err := w.reg.Start(ctx, block(a1.Agent().Ref()))
	if err != nil {
		t.Fatal(err)
	}
	disposed := make(chan error, 1)
	go func() { disposed <- a1.Dispose(ctx) }()
	select {
	case err := <-disposed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a failed job/settled append blocked the owner's disposal")
	}
	v, err := w.reg.Get(id, jobs.Caller{Principal: true})
	if err != nil || v.Settled == nil || v.Settled.Cause != jobs.CauseTeardown {
		t.Fatalf("view %+v, %v", v, err)
	}
	on.Store(false)
	a2, err := w.agents.Create(w.root, agent.CreateOptions{Session: "s-fail"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a2.Dispose(ctx) })
	want := "registered:" + string(id) + ",settled:" + string(id) + ":teardown"
	if got := strings.Join(jobEvents(t, w, "s-fail"), ","); got != want {
		t.Fatalf("log %s, want %s", got, want)
	}
}

// DH-D-JOBS-2, M4-C-10: a host that dies leaves its jobs open in the log; the
// next host that opens the session ends each with exactly one
// job/settled{host-exit}, leaves settled ones alone, and a second resume
// appends nothing.
//
//dsh:test DH-T-JOBS-5
func TestResumeSettlesOpenJobsHostExit(t *testing.T) {
	ctx := context.Background()
	st := memstore.New()

	// The first host: two jobs left running, one settled; then it "dies":
	// its registry is never closed, so no teardown settlement is written.
	var dead atomic.Bool
	crashed := newWorld(t, st, func(s session.Service) Sessions { return deadHost{s, &dead} })
	a, err := crashed.agents.Create(crashed.root, agent.CreateOptions{Session: "s-crash"})
	if err != nil {
		t.Fatal(err)
	}
	ref := a.Agent().Ref()
	j1, err := crashed.reg.Start(ctx, block(ref))
	if err != nil {
		t.Fatal(err)
	}
	j2, err := crashed.reg.Start(ctx, block(ref))
	if err != nil {
		t.Fatal(err)
	}
	j3, err := crashed.reg.Start(ctx, jobs.Spec{Kind: "shell", Owner: ref,
		Run: func(context.Context, jobs.Handle) jobs.Outcome { return jobs.Outcome{Status: jobs.StatusCompleted} }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := crashed.reg.Wait(ctx, j3, jobs.AgentCaller(ref)); err != nil {
		t.Fatal(err)
	}
	// The host dies: it writes nothing more, and its store keeps what was
	// flushed. Its jobs never settle in the log.
	dead.Store(true)
	if err := crashed.last.h.Close(ctx); err != nil {
		t.Fatal(err)
	}

	next := newWorld(t, st, nil)
	b, err := next.agents.Create(next.root, agent.CreateOptions{Session: "s-crash"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"registered:" + string(j1), "registered:" + string(j2), "registered:" + string(j3),
		"settled:" + string(j3) + ":", "settled:" + string(j1) + ":host-exit", "settled:" + string(j2) + ":host-exit"}
	if got := jobEvents(t, next, "s-crash"); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("log after resume\n got %v\nwant %v", got, want)
	}
	if n := hostExitNotices(t, b.Agent()); n != 1 {
		t.Fatalf("%d host-exit notices after resume, want 1", n)
	}
	if err := b.Dispose(ctx); err != nil {
		t.Fatal(err)
	}
	c, err := next.agents.Create(next.root, agent.CreateOptions{Session: "s-crash"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Dispose(ctx) })
	if got := jobEvents(t, next, "s-crash"); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("a second resume appended: %v", got)
	}
	if n := hostExitNotices(t, c.Agent()); n != 1 {
		t.Fatalf("%d host-exit notices after a second resume, want 1", n)
	}
}

// hostExitNotices counts the host-exit notices pending in a's inbox.
func hostExitNotices(t *testing.T, a agent.Agent) int {
	t.Helper()
	in, ok := agent.InboxOf(a)
	if !ok {
		t.Fatal("the agent keeps no inbox")
	}
	n := 0
	for _, m := range in.Pending(agent.ListNextTurn) {
		if m.Source == NoticeSource && strings.HasPrefix(m.ID, "jobs-host-exit:") {
			n++
		}
	}
	return n
}
