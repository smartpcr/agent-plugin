package sdkserver

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal/rounds"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// stillClock is a fake rounds.Clock that never moves.
type stillClock struct{ now time.Time }

func (c stillClock) Now() time.Time                         { return c.now }
func (c stillClock) AfterFunc(time.Duration, func()) func() { return func() {} }

// goalRunRig is a session with an inbox, a goal service and a round driver;
// run plays one turn, calling during after the user message is admitted.
type goalRunRig struct {
	svc  *goal.Service
	d    *rounds.Driver
	in   *agent.Inbox
	live session.Session
	ref  agent.Ref
	run  func(text string, during func())
}

func newGoalRunRig(t *testing.T) goalRunRig {
	t.Helper()
	ctx := context.Background()
	h, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "dsh.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(ctx) })
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	scope.NewTable(root)
	ss := session.NewService(root, h, session.Config{})
	svc, err := goal.New(goal.DefaultConfig(), views.New(), ss)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ss.Create(ctx, nil, session.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	live, _ := ss.Get(s.ID())
	in, err := agent.OpenInbox(ctx, live)
	if err != nil {
		t.Fatal(err)
	}
	ref := agent.Ref{Session: s.ID(), Incarnation: 1}
	d := rounds.New(rounds.DefaultConfig(), svc, func(agent.Ref) *agent.Inbox { return in },
		stillClock{time.Unix(1_700_000_000, 0)})
	t.Cleanup(func() { _ = d.Close() })
	appendOK := func(dr event.Draft, err error) {
		t.Helper()
		if err == nil {
			_, err = live.Append(ctx, dr)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	// turn claims the next message, admits it, answers text and ends.
	turn := 0
	run := func(text string, during func()) {
		t.Helper()
		turn++
		m, ok, err := in.ClaimTurn(ctx, turn)
		if err != nil || !ok {
			t.Fatalf("claim turn %d = %v, %v", turn, ok, err)
		}
		msg, err := m.Message()
		if err != nil {
			t.Fatal(err)
		}
		appendOK(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg}))
		if during != nil {
			during()
		}
		a, err := vocab.RestoreMessage("a"+m.ID, vocab.RoleAssistant, nil, vocab.TextBlock(text))
		if err != nil {
			t.Fatal(err)
		}
		appendOK(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: a}))
		appendOK(event.TurnEndType.Draft(event.TurnEnd{Turn: turn, Reason: event.Reason{Kind: event.ReasonCompleted}}))
	}

	return goalRunRig{svc: svc, d: d, in: in, live: live, ref: ref, run: run}
}

// results replays the session log through a fresh run tracker.
func (g goalRunRig) results(t *testing.T) ([]protocol.RunCompletedNotification, []event.Event) {
	t.Helper()
	evs, err := g.live.Read(context.Background(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	tr := newRunTracker()
	var got []protocol.RunCompletedNotification
	for _, e := range evs {
		rs, err := tr.observe(e)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, rs...)
	}
	return got, evs
}

// Goal stops for a recorded reason (H-4, DH-D-SDK-5): a prompt whose turn
// arms a goal of 3 rounds runs exactly 3 rounds on a fake clock, and its run
// result reports the goal's stop reason budget, once, after the last round;
// the round messages are no runs of their own.
//
//dsh:test DH-T-SDK-11
func TestRunResultCarriesGoalStop(t *testing.T) {
	ctx := context.Background()
	g := newGoalRunRig(t)
	svc, d, in, ref, run := g.svc, g.d, g.in, g.ref, g.run
	if _, err := in.Send(ctx, agent.ListNextTurn, agent.InboxMessage{ID: "p1", Source: agent.SourceUser, Text: "work on it"}); err != nil {
		t.Fatal(err)
	}
	run("armed", func() {
		if _, err := svc.Create(ctx, ref, goal.Authority{Person: true, Principal: "op"},
			goal.CreateRequest{Objective: "o", MaxRounds: 3}); err != nil {
			t.Fatal(err)
		}
	})
	sent := 0
	for {
		out, err := d.Idle(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		if out != rounds.Sent {
			if out != rounds.Stopped {
				t.Fatalf("idle = %q", out)
			}
			break
		}
		sent++
		run("round", nil)
	}
	if sent != 3 {
		t.Fatalf("%d rounds ran, want 3", sent)
	}

	got, evs := g.results(t)
	last := evs[len(evs)-1].Seq()
	if len(got) != 1 {
		t.Fatalf("run results %+v, want the prompt's alone", got)
	}
	r := got[0]
	if r.Run.MessageID != "p1" || r.FinishReason != event.ReasonBudget || r.Turn != 4 ||
		r.FinalResponse != "round" || r.LastSeq != int64(last) {
		t.Fatalf("run result %+v, want p1 stopped on budget at turn 4, seq %d", r, last)
	}
}

// A goal completed inside its round completes the held prompt when that
// round ends, with the round's turn and answer -- not at the goal change; a
// steer claimed into that round completes with it, once.
func TestRunResultWaitsForTheStoppingRound(t *testing.T) {
	ctx := context.Background()
	g := newGoalRunRig(t)
	if _, err := g.in.Send(ctx, agent.ListNextTurn, agent.InboxMessage{ID: "p1", Source: agent.SourceUser, Text: "work on it"}); err != nil {
		t.Fatal(err)
	}
	g.run("armed", func() {
		if _, err := g.svc.Create(ctx, g.ref, goal.Authority{Person: true, Principal: "op"},
			goal.CreateRequest{Objective: "o", MaxRounds: 3}); err != nil {
			t.Fatal(err)
		}
	})
	if out, err := g.d.Idle(ctx, g.ref); err != nil || out != rounds.Sent {
		t.Fatalf("idle = %q, %v", out, err)
	}
	var before []protocol.RunCompletedNotification
	g.run("done", func() {
		if _, err := g.in.Send(ctx, agent.ListNextStep, agent.InboxMessage{ID: "h1", Source: agent.SourceUser, Text: "steer"}); err != nil {
			t.Fatal(err)
		}
		if ms, err := g.in.ClaimStep(ctx, 2); err != nil || len(ms) != 1 {
			t.Fatalf("claim step = %+v, %v", ms, err)
		}
		v, ok, err := g.svc.Get(ctx, g.ref)
		if err != nil || !ok {
			t.Fatalf("get = %v, %v", ok, err)
		}
		if _, err := g.svc.Update(ctx, g.ref, goal.Model, v.Ref(), goal.Operation{Op: goal.OpComplete}); err != nil {
			t.Fatal(err)
		}
		before, _ = g.results(t)
	})
	if len(before) != 0 {
		t.Fatalf("results before the round ended: %+v", before)
	}
	got, evs := g.results(t)
	last := evs[len(evs)-1]
	if len(got) != 2 || last.Type() != event.TurnEndType.Name() {
		t.Fatalf("run results %+v (last event %s), want p1 and h1 once each at the round's end", got, last.Type())
	}
	r := got[0]
	if r.Run.MessageID != "p1" || r.FinishReason != "completed" || r.Turn != 2 ||
		r.FinalResponse != "done" || r.LastSeq != int64(last.Seq()) {
		t.Fatalf("run result %+v, want p1 completed at turn 2 with the round's answer, seq %d", r, last.Seq())
	}
	if h := got[1]; h.Run.MessageID != "h1" || h.Turn != 2 || h.FinishReason != event.ReasonCompleted ||
		h.FinalResponse != "done" || h.LastSeq != int64(last.Seq()) {
		t.Fatalf("steer result %+v, want h1 completed with the round", h)
	}
}
