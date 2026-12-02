package subagent_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
)

// logHas fails t unless one user/message in id's log carries every part.
func logHas(t *testing.T, e *env, id session.ID, parts ...string) {
	t.Helper()
	rd, done := must2(e.sess.OpenRead(bg, id))
	defer done()
	for _, ev := range must(rd.Read(bg, 0, 0)) {
		if ev.Type() != event.UserMessage.Name() {
			continue
		}
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(ev.Raw(), p)
		}
		if ok {
			return
		}
	}
	t.Fatalf("no user/message of %s carries %q", id, parts)
}

// DH-D-SUBAGENT-5, 29.4: a message from the root steers a running child
// durably with source agent-message, a resend is the first receipt, sends
// from outside the tree, to self, to no session and from a stale sender are
// refused; an interrupt by a non-ancestor is refused and the parent's keeps
// the queue, which then runs; a cold child is resumed by a message; Tree
// lists the tree.
//
//dsh:test DH-T-SUBAGENT-17
//dsh:test DH-T-SUBAGENT-19
func TestAgentMessagesWithinATree(t *testing.T) {
	e := newEnv(t, hang, fakemodel.Reply("done"), fakemodel.Reply("a-ack"), fakemodel.Reply("b-ack"))
	lead := e.rootAgent("lead")
	other := e.rootAgent("other")
	_, c := e.component("C")
	aAct := must(e.rt.Start(c, e.childOf("a", lead)))
	waitRequests(t, e.tr, 1)
	if r := settled(t, must(e.rt.Start(c, e.childOf("b", lead)))); r.Stop != subagent.StopCompleted {
		t.Fatalf("b: %+v", r)
	}

	tree := must(e.rt.Tree(bg, "a"))
	var got []string
	for _, m := range tree {
		got = append(got, fmt.Sprintf("%s:%s:%d", m.Session, m.Status, m.Depth))
	}
	if s := strings.Join(got, " "); s != "lead:inactive:0 a:running:1 b:settled:1" {
		t.Fatalf("tree %s", s)
	}

	r := must(e.rt.Send(c, lead, "a", subagent.Message{ID: "m-a", Text: "hello"}))
	box, _ := agent.InboxOf(aAct.Agent())
	p := box.Pending(agent.ListNextStep)
	if len(p) != 1 || p[0].ID != "m-a" || p[0].Source != subagent.SourceAgentMessage || p[0].By != "lead" ||
		!strings.Contains(p[0].Text, "hello") || r.MessageID != "m-a" {
		t.Fatalf("receipt %+v, steering %+v", r, p)
	}
	if again := must(e.rt.Send(c, lead, "a", subagent.Message{ID: "m-a", Text: "hello"})); again != r {
		t.Fatalf("resend receipt %+v, want %+v", again, r)
	}
	for _, x := range []struct {
		from agent.Ref
		to   session.ID
		want error
	}{
		{lead, "lead", subagent.ErrSelfMessage},
		{other, "a", subagent.ErrNotInTree},
		{lead, "nope", subagent.ErrNotInTree},
		{agent.Ref{Session: "lead", Incarnation: lead.Incarnation + 1}, "a", subagent.ErrInactive},
	} {
		if _, err := e.rt.Send(c, x.from, x.to, subagent.Message{Text: "x"}); !errors.Is(err, x.want) {
			t.Fatalf("send %s -> %s = %v, want %v", x.from, x.to, err, x.want)
		}
	}
	if err := e.rt.Interrupt(other, "a"); !errors.Is(err, subagent.ErrNotAncestor) {
		t.Fatalf("interrupt by another root = %v", err)
	}
	if err := e.rt.Interrupt(aAct.Agent().Ref(), "lead"); !errors.Is(err, subagent.ErrNotAncestor) {
		t.Fatalf("interrupt of the root by its child = %v", err)
	}

	// The parent's interrupt ends the hanging turn; the kept steering runs.
	must(0, e.rt.Interrupt(lead, "a"))
	waitRequests(t, e.tr, 3)
	logHas(t, e, "a", "Message from agent lead", "hello")
	if r := settled(t, aAct); r.Stop != subagent.StopCompleted || r.Output != "a-ack" {
		t.Fatalf("a after the interrupt: %+v", r)
	}

	// A cold child is resumed by the message; its ledger gains a resume run.
	must(e.rt.Send(c, lead, "b", subagent.Message{ID: "m-b", Text: "one more", ToolCall: "call-1"}))
	waitRequests(t, e.tr, 4)
	logHas(t, e, "b", "Message from agent lead", "one more")
	ctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	must(0, e.rt.WaitQuiet(ctx, c))
	l := e.ledgerOf("lead")
	last := l.Runs[len(l.Runs)-1]
	if last.Child != "b" || last.Kind != subagent.KindResume || last.ToolCall != "call-1" || last.Name != "b" {
		t.Fatalf("the resume run %+v", last)
	}
	if la, _ := e.reg.Get("lead"); la.Ref() != lead {
		t.Fatalf("the creator was replaced: %s", la.Ref())
	}
	if _, err := e.rt.Tree(bg, "nope"); !errors.Is(err, subagent.ErrNotInTree) {
		t.Fatalf("tree of no session = %v", err)
	}
}

const (
	messageCrashEnv  = "DSH_SUBAGENT_MESSAGE_CRASH"
	messageCrashExit = 3
)

// TestMessageCrashChild is the host of TestMessageSurvivesAHostKill, run as a
// process of its own: it starts child kid of root lead on the SQLite home at
// $DSH_SUBAGENT_MESSAGE_CRASH, with a turn that hangs, sends kid a message,
// reports "sent" once Send has returned and exits at once, as a killed host
// would: nothing is closed or flushed further.
func TestMessageCrashChild(t *testing.T) {
	path := os.Getenv(messageCrashEnv)
	if path == "" {
		t.Skip("the host process of TestMessageSurvivesAHostKill")
	}
	st := must(sqlite.Open(bg, path))
	e := newEnvOn(t, st, subagent.Config{}, hang)
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	must(e.rt.Start(c, e.childOf("kid", lead)))
	waitRequests(t, e.tr, 1)
	r, err := e.rt.Send(c, lead, "kid", subagent.Message{ID: "m1", Text: "the build is green"})
	if err != nil {
		fmt.Printf("send failed: %v\n", err)
		os.Exit(messageCrashExit + 1)
	}
	fmt.Printf("sent seq=%d\n", r.Seq)
	os.Exit(messageCrashExit)
}

// DH-D-SUBAGENT-5, 29.4 scenario "Message to a child survives host restart":
// two processes, one after the other, on one SQLite home. The first sends a
// working child a message and is killed before the child takes it; after the
// restart the root resends it (a retried call) and the child receives it
// exactly once, in one turn; a further resend delivers nothing.
func TestMessageSurvivesAHostKill(t *testing.T) {
	if os.Getenv(messageCrashEnv) != "" {
		t.Skip("in the host process")
	}
	path := filepath.Join(t.TempDir(), "sessions.db")
	cmd := exec.Command(os.Args[0], "-test.run=^TestMessageCrashChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), messageCrashEnv+"="+path)
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != messageCrashExit || !strings.Contains(string(out), "sent seq=") {
		t.Fatalf("the host exited with %v, want exit %d after the send:\n%s", err, messageCrashExit, out)
	}

	st := must(sqlite.Open(bg, path))
	t.Cleanup(func() { _ = st.Close(bg) })
	e := newEnvOn(t, st, subagent.Config{}, fakemodel.Reply("ack"))
	h := must(e.reg.Resume(e.root, agent.CreateOptions{Session: "lead", Model: agent.ModelSelection{Route: route}}))
	lead := h.Agent().Ref()
	_, c := e.component("C")
	msg := subagent.Message{ID: "m1", Text: "the build is green"}
	r := must(e.rt.Send(c, lead, "kid", msg))
	if r.MessageID != "m1" {
		t.Fatalf("resend receipt %+v", r)
	}
	waitRequests(t, e.tr, 1)
	logHas(t, e, "kid", "Message from agent lead", "the build is green")
	ctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	must(0, e.rt.WaitQuiet(ctx, c))
	if again := must(e.rt.Send(c, lead, "kid", msg)); again != r {
		t.Fatalf("a resend after delivery = %+v, want %+v", again, r)
	}
	must(0, e.rt.WaitQuiet(ctx, c))

	rd, done := must2(e.sess.OpenRead(bg, "kid"))
	defer done()
	admitted, turns := 0, 0
	for _, ev := range must(rd.Read(bg, 0, 0)) {
		switch ev.Type() {
		case event.UserMessage.Name():
			if strings.Contains(ev.Raw(), `"m1"`) {
				admitted++
			}
		case event.TurnStartType.Name():
			turns++
		}
	}
	// The first turn is the hanging one the kill interrupted.
	if admitted != 1 || turns != 2 || len(e.tr.Requests()) != 1 {
		t.Fatalf("m1 admitted %d times in %d turns, %d model requests; want once, 2 turns, 1 request",
			admitted, turns, len(e.tr.Requests()))
	}
}
