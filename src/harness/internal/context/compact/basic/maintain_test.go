package basic_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/basic"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	hcmd "github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
)

// gated is a summariser whose first call blocks until release is closed.
type gated struct {
	entered, release chan struct{}
	calls            atomic.Int32
}

func (g *gated) Summarize(ctx context.Context, _ string, _ session.Request) (basic.Reply, error) {
	if g.calls.Add(1) == 1 {
		close(g.entered)
	}
	select {
	case <-g.release:
	case <-ctx.Done():
		return basic.Reply{}, ctx.Err()
	}
	return basic.Reply{Text: "S."}, nil
}

// driven is the rig's agent as the command resolves it: its loop is the real
// driver.
type driven struct {
	agent.Agent
	ref agent.Ref
	r   *rig
}

func (a driven) Ref() agent.Ref { return a.ref }
func (a driven) Maintain(ctx context.Context, fn func(context.Context) error) error {
	return a.r.drv.Maintain(ctx, fn)
}
func (a driven) CurrentModel(ctx context.Context) (agent.ModelSelection, agent.SelectionSource, error) {
	return a.r.model.Current(ctx)
}

// DH-T-CONTEXT-18 (25.5, DH-ADR-CONTEXT-4): /compact is a maintenance task of
// the agent's real driver. While its summariser call is in flight a waking
// prompt opens no turn and a second /compact opens no bracket; afterwards no
// compaction bracket encloses a turn or another bracket, and no manual
// compaction starts inside a turn.
//
//dsh:test DH-T-CONTEXT-18
func TestCompactCommandIsAMaintenanceTask(t *testing.T) {
	g := &gated{entered: make(chan struct{}), release: make(chan struct{})}
	r := newRigWith(t, memstore.New(), func(o *basic.Options) { o.Model = g }, fakemodel.Reply("ok"))
	must(r.sess.AppendGroup(bg, []event.Draft{
		must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: must(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock(strings.Repeat("p", 3000))))})),
		must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: must(vocab.NewMessage(vocab.RoleAssistant, vocab.TextBlock(strings.Repeat("a", 3000))))})),
	}))
	ref := agent.Ref{Session: session.ID(sessID), Incarnation: 1}
	eng := must(basic.New(basic.Options{
		Config: compact.Default(), Sessions: func(agent.Ref) (session.Session, error) { return r.sess, nil },
		Window: testWindow, Model: g, Count: runes, CountHeader: func(surface.RequestHeader) int { return 0 },
	}))
	reg := hcmd.NewRegistry(r.tab)
	must(reg.Register(r.root, must(command.New(command.Options{Engine: eng, Resolve: func(agent.Ref) (agent.Agent, error) {
		return driven{ref: ref, r: r}, nil
	}}))))
	target, by := hcmd.Target{Agent: ref, Log: r.sess}, human.Actor{Channel: "cli", Name: "alice"}

	var wg sync.WaitGroup
	results := make([]hcmd.Result, 2)
	run := func(i int) {
		defer wg.Done()
		results[i] = must(reg.Execute(bg, target, by, "/compact"))
	}
	wg.Add(1)
	go run(0)
	select {
	case <-g.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the first /compact never reached its summariser")
	}
	wg.Add(1)
	go run(1)
	must(r.inbox.Send(bg, agent.ListNextTurn, agent.InboxMessage{ID: "m-wake", Source: agent.SourceUser, Text: "go"}))
	time.Sleep(150 * time.Millisecond)
	if n, m := r.count(compact.StartType.Name()), r.count(event.TurnStartType.Name()); n != 1 || m != 0 || len(r.sent.requests()) != 0 {
		t.Fatalf("inside the summariser call: %d compaction/start, %d turn/start, %d step requests; want 1, 0, 0", n, m, len(r.sent.requests()))
	}
	close(g.release)
	wg.Wait()
	ctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	if err := r.drv.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if results[0].Outcome != hcmd.OutcomeOK {
		t.Fatalf("first /compact = %+v", results[0])
	}
	if n := r.count(event.TurnEndType.Name()); n != 1 {
		t.Fatalf("%d turn/end, want the woken turn to run once", n)
	}
	inBracket, inTurn := false, false
	for _, ev := range must(r.sess.Read(bg, 0, 0)) {
		switch ev.Type() {
		case compact.StartType.Name():
			st := must(compact.StartType.As(ev))
			if inBracket || (inTurn && st.Trigger == string(request.TriggerManual)) {
				t.Fatalf("compaction %s started inside a bracket (%v) or a turn (%v)", st.ID, inBracket, inTurn)
			}
			inBracket = true
		case compact.EndType.Name():
			inBracket = false
		case event.TurnStartType.Name():
			if inBracket {
				t.Fatal("a turn opened inside a /compact bracket")
			}
			inTurn = true
		case event.TurnEndType.Name():
			inTurn = false
		}
	}
}

// DH-T-CONTEXT-13 (25.3, §7): a log cut after compaction/start and its flushed
// request, as a host dying inside the summariser call leaves it, is closed
// once as interrupted by the first step of the resumed session, before its
// request is built; the surface is the one before the lost call.
//
//dsh:test DH-T-CONTEXT-13
func TestInterruptedCompactionClosesOnResume(t *testing.T) {
	r := newRig(t, memstore.New(), fakemodel.Reply("one"), fakemodel.Reply("two"))
	r.seed(must(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock("before"))), "")
	before := r.sess.History().Seqs()
	must(r.sess.Append(bg, must(compact.StartType.Draft(compact.Start{ID: "compaction-9", Trigger: "pressure", Route: route, Pressure: 7000, Threshold: 6400}))))
	must(r.sess.Append(bg, must(compact.RequestType.Draft(compact.Request{ID: "compaction-9", Route: route, Instruction: basic.Instruction, Span: before}))))

	r.turn("after")
	r.turn("again")
	var ends []compact.End
	for _, ev := range must(r.sess.Read(bg, 0, 0)) {
		if ev.Type() == compact.EndType.Name() {
			ends = append(ends, must(compact.EndType.As(ev)))
		}
	}
	if len(ends) != 1 || ends[0].ID != "compaction-9" || ends[0].Outcome != compact.OutcomeInterrupted {
		t.Fatalf("compaction/end %+v, want one interrupted close of compaction-9", ends)
	}
	if got := r.sess.History().Seqs(); len(got) < len(before) || !slices.Equal(got[:len(before)], before) {
		t.Fatalf("surface %v does not start with the one before the lost call %v", got, before)
	}
	if st := views.Refold(compact.StateView(), r.sess.Header(), must(r.sess.Read(bg, 0, 0))); st.Open != "" || st.Failures != 0 {
		t.Fatalf("compaction.state %+v, want no open bracket and no failure counted", st)
	}
	if n := r.count(compact.StartType.Name()); n != 1 {
		t.Fatalf("%d compaction/start, want only the interrupted one", n)
	}
}
