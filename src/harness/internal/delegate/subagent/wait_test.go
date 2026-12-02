package subagent_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
)

// DH-D-SUBAGENT-5, DH-ADR-SUBAGENT-8: a wait ends on input that arrives on
// the caller's own next-step inbox after the position it was given, and on an
// edit moved there; not on next-turn input, another agent's inbox or input it
// already reported. It consumes nothing; cancellation and a stale caller end
// it with an error.
//
//dsh:test DH-T-SUBAGENT-18
func TestWaitEndsOnlyOnOwnStepInput(t *testing.T) {
	e := newEnv(t, hang)
	lead := e.rootAgent("lead")
	e.rootAgent("other")
	la, _ := e.reg.Get("lead")
	must(agent.Send(bg, la, agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: "go"}))
	waitRequests(t, e.tr, 1) // lead is in a turn that hangs: its queues stay put
	box, _ := agent.InboxOf(la)
	short := func(after event.Seq) subagent.WaitResult {
		t.Helper()
		ctx, cancel := context.WithTimeout(bg, 100*time.Millisecond)
		defer cancel()
		return must(e.rt.Wait(ctx, lead, after))
	}
	if r := short(0); !r.TimedOut {
		t.Fatalf("a wait with no input = %+v", r)
	}

	must(box.Send(bg, agent.ListNextTurn, agent.InboxMessage{ID: "q", Source: agent.SourceUser, Text: "later"}))
	oa, _ := e.reg.Get("other")
	ob, _ := agent.InboxOf(oa)
	must(ob.Send(bg, agent.ListNextStep, agent.InboxMessage{Source: agent.SourceUser, Text: "not yours"}))
	if r := short(0); !r.TimedOut {
		t.Fatalf("next-turn input or another inbox ended the wait: %+v", r)
	}

	got := make(chan subagent.WaitResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(bg, 10*time.Second)
		defer cancel()
		r, err := e.rt.Wait(ctx, lead, 0)
		if err != nil {
			t.Error(err)
		}
		got <- r
	}()
	s := must(box.Send(bg, agent.ListNextStep, agent.InboxMessage{ID: "s1", Source: subagent.SourceAgentMessage, By: "other", Text: "now"}))
	r := <-got
	if r.TimedOut || r.At != s.Seq {
		t.Fatalf("the wait on new steering = %+v, want at %d", r, s.Seq)
	}
	if again := short(r.At); !again.TimedOut {
		t.Fatalf("reported input ended the next wait: %+v", again)
	}
	must(box.Revise(bg, "q", "sooner", agent.ListNextStep))
	edited := short(r.At)
	if edited.TimedOut || edited.At <= r.At {
		t.Fatalf("the wait on an edit moved to next-step = %+v", edited)
	}
	if n := len(box.Pending(agent.ListNextStep)); n != 2 {
		t.Fatalf("the waits consumed input: %d left on next-step", n)
	}

	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := e.rt.Wait(ctx, lead, edited.At); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled wait = %v", err)
	}
	if _, err := e.rt.Wait(bg, agent.Ref{Session: "lead", Incarnation: lead.Incarnation + 1}, 0); !errors.Is(err, subagent.ErrInactive) {
		t.Fatalf("a wait by a stale caller = %v", err)
	}
}

var errDisk = errors.New("disk gone")

// faultStore fails, for the one session it names, every Flush while flush is
// set and every Append of a batch that rouses steering while roused is set.
// With rousedFlush set, an Append that rouses steering succeeds and turns
// flush on: the rouse lands but is not durable.
type faultStore struct {
	store.Store
	session                    string
	flush, roused, rousedFlush atomic.Bool
	// repairFlush, like rousedFlush, lets the append of a repair message land
	// and turns flush on.
	repairFlush atomic.Bool
}

type faultWriter struct {
	store.Writer
	s  *faultStore
	id string
}

func (s *faultStore) Create(ctx context.Context, h store.Header, o store.CreateOptions) (store.Writer, error) {
	w, err := s.Store.Create(ctx, h, o)
	if err != nil {
		return nil, err
	}
	return &faultWriter{w, s, h.ID}, nil
}

func (s *faultStore) OpenWrite(ctx context.Context, id string, o store.OpenOptions) (store.Writer, error) {
	w, err := s.Store.OpenWrite(ctx, id, o)
	if err != nil {
		return nil, err
	}
	return &faultWriter{w, s, id}, nil
}

func (w *faultWriter) Flush(ctx context.Context) error {
	if w.id == w.s.session && w.s.flush.Load() {
		return errDisk
	}
	return w.Writer.Flush(ctx)
}

func (w *faultWriter) Append(ctx context.Context, b store.Batch) error {
	if w.id == w.s.session && w.s.repairFlush.Load() {
		for _, r := range b.Records {
			if strings.Contains(r.Payload, subagent.SourceRepair) {
				w.s.repairFlush.Store(false)
				w.s.flush.Store(true)
			}
		}
	}
	if w.id == w.s.session && (w.s.roused.Load() || w.s.rousedFlush.Load()) {
		for _, r := range b.Records {
			if !strings.Contains(r.Payload, agent.CauseRoused) {
				continue
			}
			if w.s.roused.Load() {
				return errDisk
			}
			w.s.flush.Store(true)
		}
	}
	return w.Writer.Append(ctx, b)
}

// A resend of a message whose first send failed to flush is not acknowledged
// until the target's inbox is durable; it is then the first receipt, queued
// once.
func TestResendWaitsForADurableInbox(t *testing.T) {
	st := &faultStore{Store: memstore.New(), session: "a"}
	e := newEnvOn(t, st, subagent.Config{}, hang)
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	aAct := must(e.rt.Start(c, e.childOf("a", lead)))
	waitRequests(t, e.tr, 1)
	box, _ := agent.InboxOf(aAct.Agent())

	st.flush.Store(true)
	msg := subagent.Message{ID: "m-a", Text: "hello"}
	if _, err := e.rt.Send(c, lead, "a", msg); err == nil {
		t.Fatal("a send whose flush failed succeeded")
	}
	if r, err := e.rt.Send(c, lead, "a", msg); err == nil {
		t.Fatalf("a resend was acknowledged while the inbox is not durable: %+v", r)
	}
	st.flush.Store(false)
	r := must(e.rt.Send(c, lead, "a", msg))
	if p := box.Pending(agent.ListNextStep); r.MessageID != "m-a" || !box.Durable() || len(p) != 1 || p[0].ID != "m-a" {
		t.Fatalf("receipt %+v, durable %v, steering %+v", r, box.Durable(), p)
	}
}

// An idle child whose parked steering cannot be roused (its append fails) is
// not released, which would discard the message: it stays open, retrying,
// and once the store recovers the message runs.
func TestIdleCloseKeepsSteeringItCannotRouse(t *testing.T) {
	idleCloseKeeps(t, func(st *faultStore) *atomic.Bool {
		st.roused.Store(true)
		return &st.roused
	})
}

// A rouse that lands but cannot be flushed has moved the steering to
// next-turn without waking the child. The run stays open, retrying the
// flush, and once the store recovers the owed wake runs the message with no
// further send.
func TestIdleCloseRetriesAFailedRouseFlush(t *testing.T) {
	idleCloseKeeps(t, func(st *faultStore) *atomic.Bool {
		st.rousedFlush.Store(true)
		return &st.flush
	})
}

// idleCloseKeeps parks a message on an idle child under the fault arm turns
// on, checks the run is kept open, then clears the fault the returned flag
// holds and expects the message to run.
func idleCloseKeeps(t *testing.T, arm func(*faultStore) *atomic.Bool) {
	t.Helper()
	st := &faultStore{Store: memstore.New(), session: "a"}
	e := newEnvOn(t, st, subagent.Config{}, hang, fakemodel.Reply("a-ack"))
	subagent.SetRetry(e.rt, 5*time.Millisecond)
	kept := make(chan struct{}, 1)
	subagent.SetTrace(e.rt, func(child session.ID, point, detail string) {
		if child == "a" && point == "S1" && detail == "keep" {
			select {
			case kept <- struct{}{}:
			default:
			}
		}
	})
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	aAct := must(e.rt.Start(c, e.childOf("a", lead)))
	waitRequests(t, e.tr, 1)

	fault := arm(st)
	must(e.rt.Send(c, lead, "a", subagent.Message{ID: "m-a", Text: "hello"}))
	must(0, e.rt.Interrupt(lead, "a")) // the turn ends; the steering stays parked
	for range 3 {
		select {
		case <-kept:
		case <-time.After(10 * time.Second):
			t.Fatal("the idle child was not kept open")
		}
	}
	if _, ok := e.reg.Get("a"); !ok {
		t.Fatal("the child was released with its steering")
	}
	st.rousedFlush.Store(false)
	fault.Store(false)
	if r := settled(t, aAct); r.Stop != subagent.StopCompleted || r.Output != "a-ack" {
		t.Fatalf("a after the store recovered: %+v", r)
	}
	logHas(t, e, "a", "Message from agent lead", "hello")
}
