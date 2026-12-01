package local

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
)

// notices is the job notices pending in a's next-turn list, waiting up to 5s
// for want of them.
func notices(t *testing.T, a agent.Agent, want int) []agent.InboxMessage {
	t.Helper()
	in, ok := agent.InboxOf(a)
	if !ok {
		t.Fatal("the agent keeps no inbox")
	}
	var got []agent.InboxMessage
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		got = got[:0]
		for _, m := range in.Pending(agent.ListNextTurn) {
			if m.Source == NoticeSource {
				got = append(got, m)
			}
		}
		if len(got) >= want {
			break
		}
	}
	return got
}

// Scenario "Model notified on job finish": a job that finishes on its own puts
// exactly one job-finished notice, with its output inline, on its owner's
// next-turn list, also with a second notifier; the output stays unread until a
// turn claims the notice, and is read once it has.
func TestModelNotifiedOnJobFinish(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, memstore.New(), nil)
	if _, err := w.reg.Notify(w.root, 0); err != nil {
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
	time.Sleep(20 * time.Millisecond) // a duplicate would have arrived by now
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
func TestDiscardedNoticeCommitsNothing(t *testing.T) {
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
func TestNoticeSuppression(t *testing.T) {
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
	done := make(chan struct{})
	go func() { _, _ = e.reg.Wait(ctx, waited, jobs.AgentCaller(a.ref)); close(done) }()
	for {
		e.reg.mu.Lock()
		n := e.reg.jobs[waited].waiters
		e.reg.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(time.Millisecond)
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

	n := &notifier{r: e.reg, inline: DefaultInlineOutputBytes, tokens: map[string]jobs.Token{}, hooked: map[*agent.Inbox]func(){}}
	sent := 0
	a.send = func(agent.InboxMessage) { sent++ }
	settled := func(c jobs.Cause) jobs.Event {
		return jobs.Event{Kind: jobs.EventSettled, View: jobs.View{ID: byUser, Owner: a.ref,
			Settled: &jobs.Settlement{Status: jobs.StatusKilled, Cause: c}}}
	}
	for _, ev := range []jobs.Event{
		{Kind: jobs.EventSettled, View: settled("").View, Awaited: true},
		{Kind: jobs.EventSettled, View: settled(jobs.CauseKilled).View, OwnerKilled: true},
		settled(jobs.CauseTeardown), settled(jobs.CauseHostExit),
	} {
		n.settled(ev)
	}
	if sent != 0 {
		t.Fatalf("%d notices for suppressed settlements", sent)
	}
	n.settled(userKill)
	if sent != 1 {
		t.Fatalf("%d notices for a principal's kill, want 1", sent)
	}
}
