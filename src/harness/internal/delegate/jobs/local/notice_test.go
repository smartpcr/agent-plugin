package local

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
)

// notices is the job notices pending in a's next-turn list, waiting up to 5s
// for want of them. Call it only inside clock.Run.
func notices(t *testing.T, a agent.Agent, want int) []agent.InboxMessage {
	t.Helper()
	in, ok := agent.InboxOf(a)
	if !ok {
		t.Fatal("the agent keeps no inbox")
	}
	var got []agent.InboxMessage
	eventually(5*time.Second, func() bool {
		got = got[:0]
		for _, m := range in.Pending(agent.ListNextTurn) {
			if m.Source == NoticeSource {
				got = append(got, m)
			}
		}
		return len(got) >= want
	})
	return got
}

// Scenario "Model notified on job finish": a job that finishes on its own puts
// exactly one job-finished notice, with its output inline, on its owner's
// next-turn list, also with a second notifier; the output stays unread until a
// turn claims the notice, and is read once it has.
func TestModelNotifiedOnJobFinish(t *testing.T) { clock.Run(t, testModelNotifiedOnJobFinish) }

func testModelNotifiedOnJobFinish(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, memstore.New(), nil)
	if _, err := w.reg.Notify(w.root); err != nil {
		t.Fatal(err)
	}
	a, err := w.agents.Create(w.root, agent.CreateOptions{Session: "s-note"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Dispose(ctx) })
	ref := a.Agent().Ref()
	id, err := w.reg.Start(ctx, jobs.Spec{Kind: "shell", Label: "make", Owner: ref,
		Run: func(_ context.Context, h jobs.Handle) jobs.Outcome {
			h.Append(jobs.Stdout, []byte("built ok\n"))
			return jobs.Outcome{Status: jobs.StatusCompleted}
		}})
	if err != nil {
		t.Fatal(err)
	}
	got := notices(t, a.Agent(), 1)
	clock.Advance(20 * time.Millisecond) // a duplicate would have arrived by now
	if got = notices(t, a.Agent(), 1); len(got) != 1 || got[0].ID != NoticeID(id) {
		t.Fatalf("notices %+v, want one %s", got, NoticeID(id))
	}
	if !strings.Contains(got[0].Text, "finished: completed") || !strings.Contains(got[0].Text, "built ok") {
		t.Fatalf("notice text %q", got[0].Text)
	}
	if v, _ := w.reg.Get(id, jobs.AgentCaller(ref)); v.Unread != 9 {
		t.Fatalf("unread %d before the claim, want 9", v.Unread)
	}
	in, _ := agent.InboxOf(a.Agent())
	if m, ok, err := in.ClaimTurn(ctx, 1); err != nil || !ok || m.ID != NoticeID(id) {
		t.Fatalf("claim %+v %v %v", m, ok, err)
	}
	if v, _ := w.reg.Get(id, jobs.AgentCaller(ref)); v.Unread != 0 {
		t.Fatalf("unread %d after the claim, want 0", v.Unread)
	}
}

// A discarded notice commits nothing; output too large to inline is only
// pointed at.
func TestDiscardedNoticeCommitsNothing(t *testing.T) { clock.Run(t, testDiscardedNoticeCommitsNothing) }

func testDiscardedNoticeCommitsNothing(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, memstore.New(), nil)
	a, err := w.agents.Create(w.root, agent.CreateOptions{Session: "s-discard"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Dispose(ctx) })
	ref := a.Agent().Ref()
	run := func(n int) jobs.ID {
		id, err := w.reg.Start(ctx, jobs.Spec{Kind: "shell", Owner: ref,
			Run: func(_ context.Context, h jobs.Handle) jobs.Outcome {
				h.Append(jobs.Stdout, []byte(strings.Repeat("x", n)))
				return jobs.Outcome{Status: jobs.StatusCompleted}
			}})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	small := run(5)
	got := notices(t, a.Agent(), 1)
	in, _ := agent.InboxOf(a.Agent())
	if ok, err := in.Discard(ctx, agent.ListNextTurn, got[0].ID, "cancelled"); !ok || err != nil {
		t.Fatalf("discard %v %v", ok, err)
	}
	if v, _ := w.reg.Get(small, jobs.AgentCaller(ref)); v.Unread != 5 {
		t.Fatalf("unread %d after a discard, want 5", v.Unread)
	}
	big := run(DefaultInlineOutputBytes + 1)
	got = notices(t, a.Agent(), 1)
	if len(got) != 1 || got[0].ID != NoticeID(big) || strings.Contains(got[0].Text, "xxx") ||
		!strings.Contains(got[0].Text, "job_output") {
		t.Fatalf("notice of a large output %+v", got)
	}
	if _, ok, err := in.ClaimTurn(ctx, 1); !ok || err != nil {
		t.Fatalf("claim %v %v", ok, err)
	}
	if v, _ := w.reg.Get(big, jobs.AgentCaller(ref)); v.Unread != DefaultInlineOutputBytes+1 {
		t.Fatalf("unread %d after claiming a pointer notice", v.Unread)
	}
}

// The registry flags a settlement that released a live Wait and a kill by the
// owner's agent, and the notifier sends nothing for them nor for teardown and
// host-exit; a principal's kill is still reported.
func TestNoticeSuppression(t *testing.T) { clock.Run(t, testNoticeSuppression) }

func testNoticeSuppression(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, Config{})
	a := e.agent(t, "s1")
	evs := make(chan jobs.Event, 8)
	if _, err := e.reg.Subscribe(e.root, jobs.Filter{}, func(ev jobs.Event) {
		if ev.Kind == jobs.EventSettled {
			evs <- ev
		}
	}); err != nil {
		t.Fatal(err)
	}
	next := func() jobs.Event {
		select {
		case ev := <-evs:
			return ev
		case <-time.After(5 * time.Second):
			t.Fatal("no settlement")
			return jobs.Event{}
		}
	}
	release := make(chan struct{})
	waited, _ := e.held(t, a, true, release)
	waitCtx, cancelWait := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { _, _ = e.reg.Wait(waitCtx, waited, jobs.AgentCaller(a.ref)); close(done) }()
	t.Cleanup(func() {
		cancelWait()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("goroutine not released")
		}
	})
	if !eventually(5*time.Second, func() bool {
		e.reg.mu.Lock()
		defer e.reg.mu.Unlock()
		return e.reg.jobs[waited].waiters > 0
	}) {
		t.Fatal("Wait never registered as a waiter")
	}
	close(release)
	<-done
	if ev := next(); !ev.Awaited || ev.OwnerKilled {
		t.Fatalf("waited job %+v", ev)
	}
	byModel, _ := e.held(t, a, false, nil)
	if _, err := e.reg.Kill(byModel, jobs.AgentCaller(a.ref), "enough"); err != nil {
		t.Fatal(err)
	}
	if ev := next(); !ev.OwnerKilled || ev.Awaited {
		t.Fatalf("owner-killed job %+v", ev)
	}
	byUser, _ := e.held(t, a, false, nil)
	if _, err := e.reg.Kill(byUser, jobs.Caller{Principal: true}, "user stop"); err != nil {
		t.Fatal(err)
	}
	userKill := next()
	if userKill.OwnerKilled || userKill.Awaited {
		t.Fatalf("principal-killed job %+v", userKill)
	}

	if _, err := e.reg.Notify(e.root); err != nil {
		t.Fatal(err)
	}
	settled := func(c jobs.Cause) jobs.View {
		return jobs.View{ID: byUser, Owner: a.ref, Settled: &jobs.Settlement{Status: jobs.StatusKilled, Cause: c}}
	}
	for _, ev := range []jobs.Event{
		{View: settled(""), Awaited: true},
		{View: settled(jobs.CauseKilled), OwnerKilled: true},
		{View: settled(jobs.CauseTeardown)}, {View: settled(jobs.CauseHostExit)},
	} {
		if e.reg.noticeDue(ev.View, ev.Awaited, ev.OwnerKilled) {
			t.Fatalf("a notice is due for %+v", ev)
		}
	}
	if !e.reg.noticeDue(userKill.View, userKill.Awaited, userKill.OwnerKilled) {
		t.Fatal("no notice is due for a principal's kill")
	}
}

// finished starts a job of owner that writes out and completes.
func finished(t *testing.T, w *world, owner agent.Ref, out string) jobs.ID {
	t.Helper()
	id, err := w.reg.Start(context.Background(), jobs.Spec{Kind: "shell", Owner: owner,
		Run: func(_ context.Context, h jobs.Handle) jobs.Outcome {
			h.Append(jobs.Stdout, []byte(out))
			return jobs.Outcome{Status: jobs.StatusCompleted}
		}})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// listOf is the inbox list job id's notice is pending on, waiting up to 5s.
// Call it only inside clock.Run.
func listOf(t *testing.T, in *agent.Inbox, id jobs.ID) agent.List {
	t.Helper()
	var found agent.List
	if eventually(5*time.Second, func() bool {
		for _, l := range []agent.List{agent.ListNextTurn, agent.ListNextStep} {
			for _, m := range in.Pending(l) {
				if m.ID == NoticeID(id) {
					found = l
					return true
				}
			}
		}
		return false
	}) {
		return found
	}
	t.Fatalf("no notice of %s", id)
	return ""
}

// Reloading the notifier with a notice pending loses no output: the token
// lives with the registry, so the claim commits through the new instance
// (jobs-schedule-goal-plan.md sec. 6.4).
//
//dsh:test DH-T-JOBS-7
func TestPendingNoticeCommitsAfterNotifierReload(t *testing.T) {
	clock.Run(t, testPendingNoticeCommitsAfterNotifierReload)
}

func testPendingNoticeCommitsAfterNotifierReload(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, memstore.New(), nil)
	a, err := w.agents.Create(w.root, agent.CreateOptions{Session: "s-reload"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Dispose(ctx) })
	ref := a.Agent().Ref()
	id := finished(t, w, ref, "out\n")
	notices(t, a.Agent(), 1)
	w.notify.Dispose()
	if _, err := w.reg.Notify(w.root); err != nil {
		t.Fatal(err)
	}
	in, _ := agent.InboxOf(a.Agent())
	if m, ok, err := in.ClaimTurn(ctx, 1); err != nil || !ok || m.ID != NoticeID(id) {
		t.Fatalf("claim %+v %v %v", m, ok, err)
	}
	if v, _ := w.reg.Get(id, jobs.AgentCaller(ref)); v.Unread != 0 {
		t.Fatalf("unread %d after the claim through a reloaded notifier, want 0", v.Unread)
	}
}

// A job's job/settled and its notice are one log group. When the log refuses
// it, neither is kept and the job stays open with its notice owed; the next
// incarnation writes the real settlement and the notice together, once.
func TestRefusedSettlementIsToldOnResume(t *testing.T) {
	clock.Run(t, testRefusedSettlementIsToldOnResume)
}

func testRefusedSettlementIsToldOnResume(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, memstore.New(), nil)
	a1, err := w.agents.Create(w.root, agent.CreateOptions{Session: "s-owed"})
	if err != nil {
		t.Fatal(err)
	}
	w.refuse.Store(true)
	id := finished(t, w, a1.Agent().Ref(), "out\n")
	if !eventually(5*time.Second, func() bool {
		w.reg.mu.Lock()
		defer w.reg.mu.Unlock()
		return w.reg.jobs[id].noticeOwed
	}) {
		t.Fatal("the refused notice is not owed")
	}
	w.refuse.Store(false)
	if got := strings.Join(jobEvents(t, w, "s-owed"), ","); got != "registered:"+string(id) {
		t.Fatalf("log after a refused group %s", got)
	}
	if err := a1.Dispose(ctx); err != nil {
		t.Fatal(err)
	}
	want := "registered:" + string(id) + ",settled:" + string(id) + ":"
	for i := range 2 {
		a, err := w.agents.Create(w.root, agent.CreateOptions{Session: "s-owed"})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(jobEvents(t, w, "s-owed"), ","); got != want {
			t.Fatalf("resume %d: log %s, want %s", i, got, want)
		}
		in, _ := agent.InboxOf(a.Agent())
		if i == 0 {
			if m, ok, err := in.ClaimTurn(ctx, 1); err != nil || !ok || m.ID != NoticeID(id) || !strings.Contains(m.Text, "out") {
				t.Fatalf("claim %+v %v %v", m, ok, err)
			}
		} else if p := in.Pending(agent.ListNextTurn); len(p) != 0 {
			t.Fatalf("a second resume queued %+v", p)
		}
		if err := a.Dispose(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// The host-exit settlements and their notice are one group: a resume whose
// group the log refuses keeps neither and fails, and the next writes both once.
func TestRefusedHostExitGroupKeepsNothing(t *testing.T) {
	ctx := context.Background()
	st := memstore.New()
	var dead atomic.Bool
	crashed := newWorld(t, st, func(s session.Service) Sessions { return deadHost{s, &dead} })
	a, err := crashed.agents.Create(crashed.root, agent.CreateOptions{Session: "s-exit"})
	if err != nil {
		t.Fatal(err)
	}
	j, err := crashed.reg.Start(ctx, block(a.Agent().Ref()))
	if err != nil {
		t.Fatal(err)
	}
	dead.Store(true)
	if err := crashed.last.h.Close(ctx); err != nil {
		t.Fatal(err)
	}
	next := newWorld(t, st, nil)
	next.refuse.Store(true)
	if _, err := next.agents.Create(next.root, agent.CreateOptions{Session: "s-exit"}); err == nil {
		t.Fatal("a resume whose host-exit group was refused succeeded")
	}
	next.refuse.Store(false)
	b, err := next.agents.Create(next.root, agent.CreateOptions{Session: "s-exit"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Dispose(ctx) })
	want := "registered:" + string(j) + ",settled:" + string(j) + ":host-exit"
	if got := strings.Join(jobEvents(t, next, "s-exit"), ","); got != want {
		t.Fatalf("log %s, want %s", got, want)
	}
	if n := hostExitNotices(t, b.Agent()); n != 1 {
		t.Fatalf("%d host-exit notices, want 1", n)
	}
}

// Retention prunes by settlement, after the notice: with one settled record
// kept, a job started first and finished last is still told with its output,
// and the earlier-settled record is the one forgotten.
func TestRetentionKeepsTheNoticeOfTheLastSettled(t *testing.T) {
	clock.Run(t, testRetentionKeepsTheNoticeOfTheLastSettled)
}

func testRetentionKeepsTheNoticeOfTheLastSettled(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, memstore.New(), nil)
	w.reg.cfg.MaxSettledPerOwner = 1
	a, err := w.agents.Create(w.root, agent.CreateOptions{Session: "s-prune"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Dispose(ctx) })
	ref := a.Agent().Ref()
	in, _ := agent.InboxOf(a.Agent())
	release := make(chan struct{})
	first, err := w.reg.Start(ctx, jobs.Spec{Kind: "shell", Owner: ref,
		Run: func(_ context.Context, h jobs.Handle) jobs.Outcome {
			<-release
			h.Append(jobs.Stdout, []byte("first out\n"))
			return jobs.Outcome{Status: jobs.StatusCompleted}
		}})
	if err != nil {
		t.Fatal(err)
	}
	second := finished(t, w, ref, "second out\n")
	listOf(t, in, second)
	close(release)
	listOf(t, in, first)
	var text string
	for _, m := range in.Pending(agent.ListNextTurn) {
		if m.ID == NoticeID(first) {
			text = m.Text
		}
	}
	if !strings.Contains(text, "first out") {
		t.Fatalf("the last-settled job's notice %q lacks its output", text)
	}
	if _, err := w.reg.Get(first, jobs.AgentCaller(ref)); err != nil {
		t.Fatalf("the last-settled job was pruned: %v", err)
	}
	// first's prune runs once its subscribers return, after its notice.
	waitGone(t, w, second)
}

// Retention spares a record whose settlement is still being published: with
// one settled record kept, another job settling while the first is between
// its settlement and its notice must not prune the first, or its notice would
// be lost.
func TestRetentionSparesARecordStillPublishing(t *testing.T) {
	clock.Run(t, testRetentionSparesARecordStillPublishing)
}

func testRetentionSparesARecordStillPublishing(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, memstore.New(), nil)
	w.reg.cfg.MaxSettledPerOwner = 1
	paused, resume := make(chan struct{}), make(chan struct{})
	w.reg.publishHook = func(j *job) {
		if j.spec.Label == "first" {
			close(paused)
			<-resume
		}
	}
	a, err := w.agents.Create(w.root, agent.CreateOptions{Session: "s-publishing"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Dispose(ctx) })
	ref := a.Agent().Ref()
	in, _ := agent.InboxOf(a.Agent())
	// Each settlement's subscriber reads the job's output (plan sec. 6.3:
	// still readable through ReadAt when subscribers are told).
	var readMu sync.Mutex
	reads := map[jobs.ID]string{}
	inSub, release := make(chan struct{}), make(chan struct{})
	if _, err := w.reg.Subscribe(w.root, jobs.Filter{Owner: ref.Session}, func(ev jobs.Event) {
		if ev.Kind != jobs.EventSettled {
			return
		}
		if ev.View.Label == "first" {
			close(inSub)
			select {
			case <-release:
			case <-time.After(5 * time.Second):
			}
		}
		or, err := w.reg.ReadAt(ev.View.ID, 0, jobs.AgentCaller(ref))
		readMu.Lock()
		defer readMu.Unlock()
		if err != nil {
			reads[ev.View.ID] = "error: " + err.Error()
			return
		}
		reads[ev.View.ID] = string(or.Text)
	}); err != nil {
		t.Fatal(err)
	}
	first, err := w.reg.Start(ctx, jobs.Spec{Kind: "shell", Label: "first", Owner: ref,
		Run: func(_ context.Context, h jobs.Handle) jobs.Outcome {
			h.Append(jobs.Stdout, []byte("first out\n"))
			return jobs.Outcome{Status: jobs.StatusCompleted}
		}})
	if err != nil {
		t.Fatal(err)
	}
	<-paused
	second := finished(t, w, ref, "second out\n")
	listOf(t, in, second)
	close(resume)
	listOf(t, in, first)
	var text string
	for _, m := range in.Pending(agent.ListNextTurn) {
		if m.ID == NoticeID(first) {
			text = m.Text
		}
	}
	if !strings.Contains(text, "first out") {
		t.Fatalf("the notice of the job pruned while publishing %q lacks its output", text)
	}
	// While first's subscriber runs, a third settlement prunes second (told),
	// not first, whose subscriber still reads its output.
	<-inSub
	third := finished(t, w, ref, "third out\n")
	if !eventually(5*time.Second, func() bool {
		w.reg.mu.Lock()
		defer w.reg.mu.Unlock()
		return w.reg.jobs[third] != nil && w.reg.jobs[third].told
	}) {
		t.Fatalf("job %s was not told", third)
	}
	waitGone(t, w, second)
	close(release)
	// Once told, first is the earliest settled and the one forgotten.
	waitGone(t, w, first)
	if _, err := w.reg.Get(third, jobs.AgentCaller(ref)); err != nil {
		t.Fatalf("the last-settled job was pruned: %v", err)
	}
	readMu.Lock()
	defer readMu.Unlock()
	if reads[first] != "first out\n" || reads[second] != "second out\n" || reads[third] != "third out\n" {
		t.Fatalf("subscribers read %q, want each job's output", reads)
	}
}

// waitGone waits up to 5s for retention to forget job id. Call it only inside
// clock.Run.
func waitGone(t *testing.T, w *world, id jobs.ID) {
	t.Helper()
	if !eventually(5*time.Second, func() bool {
		w.reg.mu.Lock()
		defer w.reg.mu.Unlock()
		return w.reg.jobs[id] == nil
	}) {
		t.Fatalf("job %s outlived a retention of one", id)
	}
}

// A settled job holds its admission slot while it publishes and while its
// subscribers run, and keeps it if the log refuses its notice: with one slot
// and one retained record, overlapping publications and refusals never admit
// a start nor hold more than the two records the caps allow.
func TestPublishingHoldsAdmission(t *testing.T) { clock.Run(t, testPublishingHoldsAdmission) }

func testPublishingHoldsAdmission(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, memstore.New(), nil)
	w.reg.cfg.MaxSettledPerOwner = 1
	w.reg.cfg.MaxConcurrentJobsPerOwner = 1
	a, err := w.agents.Create(w.root, agent.CreateOptions{Session: "s-holding"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Dispose(ctx) })
	ref := a.Agent().Ref()
	paused, resume := make(chan jobs.ID, 1), make(chan struct{})
	telling, told := make(chan jobs.ID, 1), make(chan struct{})
	// After the test ends (or fails) no hook blocks, so cleanup can settle.
	var over atomic.Bool
	t.Cleanup(func() { over.Store(true); close(resume); close(told) })
	w.reg.publishHook = func(j *job) {
		if over.Load() {
			return
		}
		select {
		case paused <- j.id:
			<-resume
		case <-resume:
		}
	}
	if _, err := w.reg.Subscribe(w.root, jobs.Filter{Owner: ref.Session}, func(ev jobs.Event) {
		if ev.Kind == jobs.EventSettled && !over.Load() {
			select {
			case telling <- ev.View.ID:
				<-told
			case <-told:
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	held := func(want int) {
		t.Helper()
		if _, err := w.reg.Start(ctx, block(ref)); !errors.Is(err, jobs.ErrCapacity) {
			t.Fatalf("a start while a settled job holds the slot: %v", err)
		}
		w.reg.mu.Lock()
		n := len(w.reg.jobs)
		w.reg.mu.Unlock()
		if n != want {
			t.Fatalf("%d records held, want %d", n, want)
		}
	}
	// Publishing, then telling subscribers, then retained: the slot frees
	// only at the last.
	ok := finished(t, w, ref, "ok\n")
	<-paused
	held(1)
	resume <- struct{}{}
	<-telling
	held(1)
	told <- struct{}{}
	waitAdmits := func() jobs.ID {
		t.Helper()
		var id jobs.ID
		var err error
		eventually(5*time.Second, func() bool {
			id, err = w.reg.Start(ctx, jobs.Spec{Kind: "shell", Owner: ref,
				Run: func(context.Context, jobs.Handle) jobs.Outcome { return jobs.Outcome{Status: jobs.StatusCompleted} }})
			return err == nil || !errors.Is(err, jobs.ErrCapacity)
		})
		if err != nil {
			t.Fatalf("a start once the settled job was told: %v", err)
		}
		return id
	}
	// The next job's publication overlaps a refused log: it is owed, so it
	// keeps the slot, and the told record of ok is the one retained.
	w.refuse.Store(true)
	owed := waitAdmits()
	<-paused
	held(2)
	resume <- struct{}{}
	waitOwed(t, w, owed)
	<-telling
	told <- struct{}{}
	for range 3 {
		held(2)
	}
	if _, err := w.reg.Get(ok, jobs.AgentCaller(ref)); err != nil {
		t.Fatalf("the told record was forgotten: %v", err)
	}
}

// Records whose settlement and notice the log refused are kept for the resume
// but hold admission slots, so repeated refusals cannot grow the backlog past
// MaxConcurrentJobsPerOwner; the resume that tells them frees the slots.
func TestOwedNoticesAreBoundedByAdmission(t *testing.T) {
	clock.Run(t, testOwedNoticesAreBoundedByAdmission)
}

func testOwedNoticesAreBoundedByAdmission(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, memstore.New(), nil)
	w.reg.cfg.MaxSettledPerOwner = 1
	w.reg.cfg.MaxConcurrentJobsPerOwner = 2
	a1, err := w.agents.Create(w.root, agent.CreateOptions{Session: "s-backlog"})
	if err != nil {
		t.Fatal(err)
	}
	ref := a1.Agent().Ref()
	w.refuse.Store(true)
	for range 2 {
		waitOwed(t, w, finished(t, w, ref, "out\n"))
	}
	for range 2 {
		if _, err := w.reg.Start(ctx, block(ref)); !errors.Is(err, jobs.ErrCapacity) {
			t.Fatalf("a start past an owed backlog of 2: %v", err)
		}
	}
	w.reg.mu.Lock()
	held := len(w.reg.jobs)
	w.reg.mu.Unlock()
	if held != 2 {
		t.Fatalf("%d records held, want the 2 owed", held)
	}
	w.refuse.Store(false)
	if err := a1.Dispose(ctx); err != nil {
		t.Fatal(err)
	}
	a2, err := w.agents.Create(w.root, agent.CreateOptions{Session: "s-backlog"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a2.Dispose(ctx) })
	if n := len(notices(t, a2.Agent(), 2)); n != 2 {
		t.Fatalf("%d notices told on resume, want 2", n)
	}
	// The resume frees both slots and retention keeps one told record, so
	// filling the slots holds 2 + 1 records, within the caps' bound of 3.
	ref2 := a2.Agent().Ref()
	var ids []jobs.ID
	var startErr error
	eventually(5*time.Second, func() bool {
		for len(ids) < 2 {
			id, err := w.reg.Start(ctx, block(ref2))
			if startErr = err; err != nil {
				return !errors.Is(err, jobs.ErrCapacity)
			}
			ids = append(ids, id)
		}
		return true
	})
	if len(ids) < 2 {
		t.Fatalf("start %d after the resume told the backlog: %v", len(ids)+1, startErr)
	}
	t.Cleanup(func() {
		for _, id := range ids {
			_, _ = w.reg.Kill(id, jobs.AgentCaller(ref2), "done")
		}
	})
	if _, err := w.reg.Start(ctx, block(ref2)); !errors.Is(err, jobs.ErrCapacity) {
		t.Fatalf("a start past the freed slots: %v", err)
	}
	w.reg.mu.Lock()
	held = len(w.reg.jobs)
	w.reg.mu.Unlock()
	if held > 3 {
		t.Fatalf("%d records held, want at most MaxConcurrentJobsPerOwner+MaxSettledPerOwner = 3", held)
	}
}

// waitOwed waits up to 5s for job id's refused notice to be owed. Call it only
// inside clock.Run.
func waitOwed(t *testing.T, w *world, id jobs.ID) {
	t.Helper()
	if !eventually(5*time.Second, func() bool {
		w.reg.mu.Lock()
		defer w.reg.mu.Unlock()
		return w.reg.jobs[id] != nil && w.reg.jobs[id].noticeOwed
	}) {
		t.Fatalf("the refused notice of %s is not owed", id)
	}
}

// DH-ADR-JOBS-3: notices wake (next-turn) while the owner's wake budget
// lasts and are injected (next-step) once it is spent; one wake returns per
// refill interval, a claimed user message restores the budget, and quiet
// delivery never wakes.
//
//dsh:test DH-T-JOBS-8
func TestWakeBudget(t *testing.T) { clock.Run(t, testWakeBudget) }

func testWakeBudget(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, memstore.New(), nil)
	clock := newFakeClock()
	two := 2
	w.reg.clock, w.reg.cfg.MaxConsecutiveWakes = clock, &two
	a, err := w.agents.Create(w.root, agent.CreateOptions{Session: "s-wake"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Dispose(ctx) })
	ref := a.Agent().Ref()
	in, _ := agent.InboxOf(a.Agent())
	expect := func(step string, want agent.List) {
		t.Helper()
		if got := listOf(t, in, finished(t, w, ref, "")); got != want {
			t.Fatalf("%s: notice on %s, want %s", step, got, want)
		}
	}
	expect("first wake", agent.ListNextTurn)
	expect("second wake", agent.ListNextTurn)
	expect("budget spent", agent.ListNextStep)
	clock.Advance(w.reg.cfg.WakeRefillInterval)
	expect("refilled one", agent.ListNextTurn)
	expect("spent again", agent.ListNextStep)
	for _, m := range in.Pending(agent.ListNextTurn) {
		if _, err := in.Discard(ctx, agent.ListNextTurn, m.ID, "cancelled"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := in.Send(ctx, agent.ListNextTurn, agent.InboxMessage{ID: "u1", Source: agent.SourceUser, Text: "go on"}); err != nil {
		t.Fatal(err)
	}
	if m, ok, err := in.ClaimTurn(ctx, 1); err != nil || !ok || m.ID != "u1" {
		t.Fatalf("claim %+v %v %v", m, ok, err)
	}
	expect("restored by a user message", agent.ListNextTurn)
	w.reg.cfg.CompletionDelivery = DeliveryQuiet
	expect("quiet", agent.ListNextStep)
}
