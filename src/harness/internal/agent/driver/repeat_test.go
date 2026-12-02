package driver_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/guard/repeat"
)

// oneSession is the repeat guard's Sessions over the rig's session.
type oneSession struct{ r **rig }

func (o oneSession) Get(id session.ID) (session.Session, bool) {
	if *o.r == nil || (*o.r).sess.ID() != id {
		return nil, false
	}
	return (*o.r).sess, true
}

// Plan 24.5 scenario "Loop reminder and stop": a scripted model repeats one
// identical call. With thresholds [3], repeatEvery 0 and stopAt 4, the third
// call's result carries the reminder (and no other does), and the turn ends
// blocked by tools.repeat-guard with "loop-detected" before a fifth step. A
// user message then resets the chain.
//
//dsh:test DH-T-TOOLS-16
func TestRepeatGuardRemindsThenStopsLoop(t *testing.T) {
	root, svc := setup(t)
	must(svc.Register(root, tool("echo")))
	var r *rig
	off := 0
	g := must(repeat.New(views.New(), oneSession{&r}, repeat.Config{Thresholds: []int{3}, RepeatEvery: &off, StopAt: 4}))
	must(0, g.Mount(root, svc))

	r = newRig(t, rigOptions{root: root, svc: svc, turns: []fakemodel.Turn{
		fakemodel.Calls(echo("c1")), fakemodel.Calls(echo("c2")),
		fakemodel.Calls(echo("c3")), fakemodel.Calls(echo("c4")),
	}})
	r.send(agent.ListNextTurn, "loop")
	r.idle()
	evs := r.events()

	ends := turnEnds(t, evs)
	if len(ends) != 1 || ends[0].Kind != event.ReasonBlocked || ends[0].By != repeat.By ||
		!strings.HasPrefix(ends[0].Detail, repeat.LoopDetected+": echo was called 4 times") {
		t.Fatalf("turn/end %+v, want one blocked by %s with %q", ends, repeat.By, repeat.LoopDetected)
	}
	if se := stepEnds(t, evs); len(se) != 4 {
		t.Fatalf("%d steps, want 4", len(se))
	}
	results := ofType(evs, "tool/result")
	if len(results) != 4 {
		t.Fatalf("%d tool results, want 4", len(results))
	}
	for i, e := range results {
		got := strings.Contains(e.Raw(), "same tool call as the previous 2")
		if got != (i == 2) {
			t.Errorf("result %d carries the reminder: %v, want %v (%s)", i+1, got, i == 2, e.Raw())
		}
	}
	if n := len(ofType(evs, repeat.RepeatType.Name())); n != 4 {
		t.Fatalf("%d tool/repeat events, want 4", n)
	}
	if ch := must(g.Chain(bg, r.sess.ID())); ch.Count != 4 || ch.Tool != "echo" {
		t.Fatalf("chain %+v, want echo x4", ch)
	}

	msg := must(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock("try something else")))
	must(r.sess.Append(bg, must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg}))))
	if ch := must(g.Chain(bg, r.sess.ID())); ch.Count != 0 {
		t.Fatalf("chain %+v after a user message, want reset", ch)
	}
}

// The stop count holds inside one batch: a step asking for ten identical calls
// with stopAt 4 runs four of them, refuses the other six uncounted with
// loop-detected, and the turn ends before a second step.
func TestRepeatGuardStopsInsideOneBatch(t *testing.T) {
	root, svc := setup(t)
	must(svc.Register(root, tool("echo")))
	var r *rig
	g := must(repeat.New(views.New(), oneSession{&r}, repeat.Config{StopAt: 4}))
	must(0, g.Mount(root, svc))
	var batch []fakemodel.Event
	for i := 1; i <= 10; i++ {
		batch = append(batch, echo(fmt.Sprintf("c%d", i)))
	}
	r = newRig(t, rigOptions{root: root, svc: svc, turns: []fakemodel.Turn{fakemodel.Calls(batch...)}})
	r.send(agent.ListNextTurn, "loop in one batch")
	r.idle()
	evs := r.events()

	ends := turnEnds(t, evs)
	if len(ends) != 1 || ends[0].Kind != event.ReasonBlocked || ends[0].By != repeat.By ||
		!strings.HasPrefix(ends[0].Detail, repeat.LoopDetected+": echo was called 4 times") {
		t.Fatalf("turn/end %+v, want one blocked by %s at 4", ends, repeat.By)
	}
	if se := stepEnds(t, evs); len(se) != 1 {
		t.Fatalf("%d steps, want 1", len(se))
	}
	ran, refused := 0, 0
	for _, e := range ofType(evs, "tool/result") {
		p := decode[event.ToolResultPayload](t, e)
		switch {
		case !p.IsError:
			ran++
		case strings.Contains(e.Raw(), repeat.LoopDetected):
			refused++
		}
	}
	if ran != 4 || refused != 6 {
		t.Fatalf("%d calls ran and %d were refused with %s, want 4 and 6", ran, refused, repeat.LoopDetected)
	}
	if n := len(ofType(evs, repeat.RepeatType.Name())); n != 4 {
		t.Fatalf("%d tool/repeat events, want 4", n)
	}
}

// The reminder counts: the first threshold's short text, later thresholds and
// every repeatEvery after the last naming the tool, count and preview.
func TestRepeatGuardReminderCounts(t *testing.T) {
	g := must(repeat.New(views.New(), oneSession{new(*rig)}, repeat.Config{}))
	for n := 1; n <= 20; n++ {
		r := g.Reminder(repeat.Chain{Tool: "grep", Preview: `{"q":"x"}`, Count: n})
		want := n == 3 || n == 5 || n == 8 || n == 13 || n == 18
		if (r != "") != want {
			t.Errorf("count %d: reminder %q, want one: %v", n, r, want)
		}
		if n == 5 && !strings.Contains(r, `grep 5 times`) {
			t.Errorf("count 5: %q does not name the tool and count", r)
		}
	}
	for _, bad := range []repeat.Config{{Thresholds: []int{1}}, {Thresholds: []int{3, 3}}, {StopAt: 1}, {BlockAt: -1}, {Exclude: []string{"["}}} {
		if _, err := repeat.New(views.New(), oneSession{new(*rig)}, bad); err == nil {
			t.Errorf("config %+v was accepted", bad)
		}
	}
}
