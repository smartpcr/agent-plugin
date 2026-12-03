package agent_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
)

func inboxSession(t *testing.T, st store.Store, id string) (session.Service, session.Handle) {
	t.Helper()
	e := newEnv(t)
	svc := session.NewService(e.root, st, session.Config{})
	h := must(svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: id}}))
	return svc, h
}

func count(t *testing.T, h session.Handle, typ string) int {
	t.Helper()
	n := 0
	for _, ty := range types(t, h, 0) {
		if ty == typ {
			n++
		}
	}
	return n
}

func userText(id, text string) agent.InboxMessage {
	return agent.InboxMessage{ID: id, Source: agent.SourceUser, By: "alice", Text: text}
}

// TC-10b: on the SQLite store, an inbox item is in the database, visible from a
// second connection, as soon as Send returns.
func TestInboxSendIsDurableBeforeItReturns(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sessions.db")
	st := must(sqlite.Open(ctx, path))
	t.Cleanup(func() { st.Close(ctx) })
	_, h := inboxSession(t, st, "s-inbox")
	t.Cleanup(func() { h.Close(ctx) })
	in := must(agent.OpenInbox(ctx, h))
	rec := must(in.Send(ctx, agent.ListNextTurn, userText("m1", "hello")))

	other := must(sqlite.Open(ctx, path))
	defer other.Close(ctx)
	r := must(other.OpenRead(ctx, "s-inbox"))
	defer r.Close(ctx)
	recs := must(r.Read(ctx, 0, 0, store.ReadOptions{}))
	i := slices.IndexFunc(recs, func(x event.Record) bool { return x.Type == agent.SplicedType.Name() })
	if i < 0 || recs[i].Seq != rec.Seq || !strings.Contains(recs[i].Payload, `"m1"`) {
		t.Fatalf("second connection saw %+v, want the splice of m1 at seq %d", recs, rec.Seq)
	}
}

// DH-T-AGENT-6, TC-10a: a driver that crashes after claiming an item leaves it
// claimed; the resumed agent does not run it again and the log has one turn for it.
func TestClaimedItemRunsAtMostOnceAcrossACrash(t *testing.T) {
	st := memstore.New()
	svc, h := inboxSession(t, st, "s-crash")
	in := must(agent.OpenInbox(bg, h))
	must(in.Send(bg, agent.ListNextTurn, userText("m1", "do it")))
	if m, ok, err := in.ClaimTurn(bg, 1); err != nil || !ok || m.ID != "m1" {
		t.Fatalf("claim = %+v %v %v", m, ok, err)
	}
	// The crash: the driver stops before turn/end.
	must(0, h.Close(bg))

	e := newEnv(t)
	h2, report := must2(svc.Open(bg, e.root, "s-crash", session.OpenOptions{}))
	t.Cleanup(func() { h2.Close(bg) })
	if !report.Interrupted {
		t.Fatal("resume did not close the open turn")
	}
	in2 := must(agent.OpenInbox(bg, h2))
	if p := in2.Pending(agent.ListNextTurn); len(p) != 0 {
		t.Fatalf("pending after resume %+v", p)
	}
	if _, ok, err := in2.ClaimTurn(bg, 2); ok || err != nil {
		t.Fatalf("resumed agent claimed again: %v %v", ok, err)
	}
	// Claimed and never admitted: reported discarded (M1-D-LOOP-1 A).
	if d := in2.Discarded(); len(d) != 1 || d[0].Message.ID != "m1" || d[0].Turn != 1 || d[0].Cause != agent.CauseUnadmitted {
		t.Fatalf("discarded %+v, want m1 of turn 1", d)
	}
	if n := count(t, h2, event.TurnStartType.Name()); n != 1 {
		t.Fatalf("%d turns, want 1", n)
	}
	// A retry of the lost send is refused with the first receipt, after the resume.
	first, _ := in2.Seen("m1")
	if _, err := in2.Send(bg, agent.ListNextTurn, userText("m1", "do it")); !errors.Is(err, agent.ErrDuplicateMessage) {
		t.Fatalf("retry = %v", err)
	} else if d := new(agent.DuplicateError); !errors.As(err, &d) || d.First != first {
		t.Fatalf("retry receipt %+v, want %+v", d.First, first)
	}
}

func must2[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(err)
	}
	return a, b
}

// DH-T-AGENT-6: an injection while idle logs a splice and opens no turn; it is
// claimed at the next step boundary by a splice alone: its user message is the
// driver's to admit at point 8 (M1-D-LOOP-1 A).
func TestIdleInjectionOpensNoTurnAndIsClaimedAtTheNextStep(t *testing.T) {
	_, h := inboxSession(t, memstore.New(), "s-idle")
	t.Cleanup(func() { h.Close(bg) })
	in := must(agent.OpenInbox(bg, h))
	must(in.Send(bg, agent.ListNextStep, userText("s1", "also this")))
	if got := strings.Join(types(t, h, 0), ","); got != "agent/inbox/spliced" {
		t.Fatalf("log %s", got)
	}
	if _, ok, _ := in.ClaimTurn(bg, 1); ok {
		t.Fatal("a next-step item opened a turn")
	}
	if h.Len() != 1 {
		t.Fatal("a wake with nothing pending appended")
	}
	must(h.Append(bg, must(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))))
	got := must(in.ClaimStep(bg, 1))
	if len(got) != 1 || got[0].ID != "s1" || len(in.Pending(agent.ListNextStep)) != 0 {
		t.Fatalf("claimed %+v", got)
	}
	if got := strings.Join(types(t, h, 0), ","); got != "agent/inbox/spliced,turn/start,agent/inbox/spliced" {
		t.Fatalf("log %s", got)
	}
	if must(in.ClaimStep(bg, 1)) != nil {
		t.Fatal("claimed twice")
	}
}

// DH-T-SUBAGENT-17 (DH-D-SUBAGENT-5): steering parked on an idle agent is
// roused onto next-turn under its id, in order, after queued follow-ups, with
// a wake; the move survives a reopen and the id is still taken.
func TestRouseMovesParkedSteeringToNextTurn(t *testing.T) {
	st := memstore.New()
	svc, h := inboxSession(t, st, "s-rouse")
	in := must(agent.OpenInbox(bg, h))
	if n, err := in.Rouse(bg); n != 0 || err != nil {
		t.Fatalf("rouse of an empty inbox = %d, %v", n, err)
	}
	select {
	case <-in.Wake():
		t.Fatal("an empty rouse woke the agent")
	default:
	}
	must(in.Send(bg, agent.ListNextTurn, userText("t1", "queued")))
	<-in.Wake()
	must(in.Send(bg, agent.ListNextStep, userText("s1", "one")))
	must(in.Send(bg, agent.ListNextStep, userText("s2", "two")))
	if n, err := in.Rouse(bg); n != 2 || err != nil {
		t.Fatalf("rouse = %d, %v; want 2 moved", n, err)
	}
	select {
	case <-in.Wake():
	default:
		t.Fatal("rouse did not wake the agent")
	}
	ids := func(b *agent.Inbox, l agent.List) string {
		var out []string
		for _, m := range b.Pending(l) {
			out = append(out, m.ID+"="+m.Text)
		}
		return strings.Join(out, ",")
	}
	if got := ids(in, agent.ListNextTurn) + "|" + ids(in, agent.ListNextStep); got != "t1=queued,s1=one,s2=two|" {
		t.Fatalf("after rouse %q", got)
	}
	must(0, h.Close(bg))
	h2, _ := must2(svc.Open(bg, newEnv(t).root, "s-rouse", session.OpenOptions{}))
	t.Cleanup(func() { h2.Close(bg) })
	in2 := must(agent.OpenInbox(bg, h2))
	if got := ids(in2, agent.ListNextTurn) + "|" + ids(in2, agent.ListNextStep); got != "t1=queued,s1=one,s2=two|" {
		t.Fatalf("reopened %q", got)
	}
	if _, err := in2.Send(bg, agent.ListNextStep, userText("s1", "again")); !errors.Is(err, agent.ErrDuplicateMessage) {
		t.Fatalf("resend of a roused id = %v", err)
	}
}

// DH-T-AGENT-5: two queued follow-ups give two turns; a discarded item opens none.
func TestQueuedFollowUpsAreOneTurnEach(t *testing.T) {
	_, h := inboxSession(t, memstore.New(), "s-two")
	t.Cleanup(func() { h.Close(bg) })
	in := must(agent.OpenInbox(bg, h))
	for _, id := range []string{"a", "b", "c"} {
		must(in.Send(bg, agent.ListNextTurn, userText(id, id)))
	}
	if ok := must(in.Discard(bg, agent.ListNextTurn, "b", "cancelled")); !ok {
		t.Fatal("discard b")
	}
	var ran []string
	for turn := 1; ; turn++ {
		m, ok, err := in.ClaimTurn(bg, turn)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		ran = append(ran, m.ID)
		must(h.Append(bg, must(event.TurnEndType.Draft(event.TurnEnd{Turn: turn, Reason: event.Reason{Kind: event.ReasonCompleted}}))))
		must(h.Flush(bg))
	}
	if !slices.Equal(ran, []string{"a", "c"}) || count(t, h, event.TurnStartType.Name()) != 2 {
		t.Fatalf("ran %v", ran)
	}
	// The fold of the log equals the live lists.
	again := must(agent.OpenInbox(bg, h))
	if len(again.Pending(agent.ListNextTurn)) != 0 {
		t.Fatal("refold disagrees")
	}
	if _, err := in.Send(bg, agent.ListNextTurn, userText("b", "b")); !errors.Is(err, agent.ErrDuplicateMessage) {
		t.Fatalf("a discarded id was admitted again: %v", err)
	}
}

// DH-T-AGENT-4: many goroutines send; receipts follow splice order, each id is
// admitted once, and the fold equals the live list.
func TestConcurrentSendsAreOrderedAndUnique(t *testing.T) {
	_, h := inboxSession(t, memstore.New(), "s-many")
	t.Cleanup(func() { h.Close(bg) })
	in := must(agent.OpenInbox(bg, h))
	var wg sync.WaitGroup
	var mu sync.Mutex
	var receipts []agent.Receipt
	dups := 0
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 10 {
				// Every id is sent twice, by two goroutines.
				r, err := in.Send(bg, agent.ListNextTurn, userText(fmt.Sprintf("m%d", (g/2)*10+i), "x"))
				mu.Lock()
				if err != nil {
					dups++
				} else {
					receipts = append(receipts, r)
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(receipts) != 40 || dups != 40 {
		t.Fatalf("%d admitted, %d refused", len(receipts), dups)
	}
	slices.SortFunc(receipts, func(a, b agent.Receipt) int { return int(a.Seq) - int(b.Seq) })
	live := in.Pending(agent.ListNextTurn)
	for i, r := range receipts {
		if live[i].ID != r.MessageID {
			t.Fatalf("position %d holds %s, receipt order says %s", i, live[i].ID, r.MessageID)
		}
	}
	if again := must(agent.OpenInbox(bg, h)); !reflect.DeepEqual(again.Pending(agent.ListNextTurn), live) {
		t.Fatal("the fold differs from the live list")
	}
}

// flakyFlush fails the next fails flushes; appends stay buffered in the session.
type flakyFlush struct {
	session.Handle
	fails int
}

func (l *flakyFlush) Flush(ctx context.Context) (event.Offset, error) {
	if l.fails > 0 {
		l.fails--
		return 0, errors.New("injected flush failure")
	}
	return l.Handle.Flush(ctx)
}

// A next-turn send whose flush fails is admitted but not durable: it does not
// wake the agent and a resend is a duplicate, never a second admission. Sync
// completes the durability and then pays the wake, once.
func TestFailedFlushOwesTheWakeUntilSync(t *testing.T) {
	ctx := context.Background()
	_, h := inboxSession(t, memstore.New(), "s-flush")
	t.Cleanup(func() { h.Close(ctx) })
	log := &flakyFlush{Handle: h, fails: 1}
	in := must(agent.OpenInbox(ctx, log))
	if _, err := in.Send(ctx, agent.ListNextTurn, userText("m1", "hello")); err == nil {
		t.Fatal("a failed flush was not reported")
	}
	select {
	case <-in.Wake():
		t.Fatal("a send that is not durable woke the agent")
	default:
	}
	if in.Durable() || len(in.Pending(agent.ListNextTurn)) != 1 {
		t.Fatalf("durable %v, pending %v", in.Durable(), in.Pending(agent.ListNextTurn))
	}
	if _, err := in.Send(ctx, agent.ListNextTurn, userText("m1", "hello")); !errors.Is(err, agent.ErrDuplicateMessage) {
		t.Fatalf("resend %v", err)
	}
	if err := in.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-in.Wake():
	default:
		t.Fatal("Sync did not pay the owed wake")
	}
	if !in.Durable() || count(t, h, agent.SplicedType.Name()) != 1 {
		t.Fatalf("durable %v, splices %d", in.Durable(), count(t, h, agent.SplicedType.Name()))
	}
	if err := in.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-in.Wake():
		t.Fatal("a clean Sync woke the agent again")
	default:
	}
}

// session.queue: a queued message is edited in place or moved to steering, and
// withdrawn; one a turn has claimed, or one withdrawn before, is not queued.
// The fold of the log after a reopen equals the live lists.
func TestReviseAndWithdrawQueuedMessages(t *testing.T) {
	_, h := inboxSession(t, memstore.New(), "s-queue")
	t.Cleanup(func() { h.Close(bg) })
	in := must(agent.OpenInbox(bg, h))
	for _, id := range []string{"a", "b", "c", "d"} {
		must(in.Send(bg, agent.ListNextTurn, userText(id, id)))
	}
	ids := func(l agent.List) string {
		var out []string
		for _, m := range in.Pending(l) {
			out = append(out, m.ID+"="+m.Text)
		}
		return strings.Join(out, ",")
	}
	if m, ok, err := in.ClaimTurn(bg, 1); err != nil || !ok || m.ID != "a" {
		t.Fatalf("claim = %+v %v %v", m, ok, err)
	}
	if _, err := in.Revise(bg, "a", "late", agent.ListNextTurn); !errors.Is(err, agent.ErrNotQueued) {
		t.Fatalf("revise a claimed message = %v, want not queued", err)
	}
	if _, err := in.Revise(bg, "b", "b2", agent.ListNextTurn); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Revise(bg, "c", "", agent.ListNextStep); err != nil {
		t.Fatal(err)
	}
	if err := in.Withdraw(bg, "d"); err != nil {
		t.Fatal(err)
	}
	if err := in.Withdraw(bg, "d"); !errors.Is(err, agent.ErrNotQueued) {
		t.Fatalf("withdraw twice = %v, want not queued", err)
	}
	if _, err := in.Revise(bg, "nope", "x", agent.ListNextTurn); !errors.Is(err, agent.ErrNotQueued) {
		t.Fatalf("revise unknown = %v, want not queued", err)
	}
	if got := ids(agent.ListNextTurn) + "|" + ids(agent.ListNextStep); got != "b=b2|c=c" {
		t.Fatalf("lists %s, want b=b2|c=c", got)
	}
	if _, err := in.Send(bg, agent.ListNextTurn, userText("b", "again")); !errors.Is(err, agent.ErrDuplicateMessage) {
		t.Fatalf("a revised id is taken: %v", err)
	}
	again := must(agent.OpenInbox(bg, h))
	in = again
	if got := ids(agent.ListNextTurn) + "|" + ids(agent.ListNextStep); got != "b=b2|c=c" {
		t.Fatalf("folded lists %s, want b=b2|c=c", got)
	}
	if err := in.Withdraw(bg, "c"); err != nil || ids(agent.ListNextStep) != "" {
		t.Fatalf("withdraw steering c = %v, left %q", err, ids(agent.ListNextStep))
	}
}

// K15: a message's Images are the inbox's own from Send on. Changing the slice
// given to Send, or one read back from Pending, alters neither the live queue
// nor what a claim hands out, which stay equal to the durable fold.
func TestInboxImagesAreNotShared(t *testing.T) {
	_, h := inboxSession(t, memstore.New(), "s-images")
	in := must(agent.OpenInbox(bg, h))
	want := []vocab.Image{{MediaType: "image/png", Ref: "file:a"}, {MediaType: "image/png", Ref: "file:b"}}
	images := slices.Clone(want)
	m := userText("m1", "look")
	m.Images = images
	must(in.Send(bg, agent.ListNextTurn, m))
	images[0].Ref = "file:changed-after-send"
	p := in.Pending(agent.ListNextTurn)
	if len(p) != 1 || !reflect.DeepEqual(p[0].Images, want) {
		t.Fatalf("pending %+v, want images %v", p, want)
	}
	p[0].Images[1].Ref = "file:changed-from-pending"
	if again := must(agent.OpenInbox(bg, h)); !reflect.DeepEqual(again.Pending(agent.ListNextTurn), in.Pending(agent.ListNextTurn)) {
		t.Fatalf("live %+v differs from the durable fold %+v", in.Pending(agent.ListNextTurn), again.Pending(agent.ListNextTurn))
	}
	got, ok, err := in.ClaimTurn(bg, 1)
	if err != nil || !ok || !reflect.DeepEqual(got.Images, want) {
		t.Fatalf("claim = %+v %v %v, want images %v", got, ok, err, want)
	}
}

// DH-D-CLI-7: Seal refuses while input waits, and once sealed every admission,
// a direct SendWith or Hand included, is agent/closing and appends nothing.
func TestSealRefusesEveryAdmissionAfterIt(t *testing.T) {
	_, h := inboxSession(t, memstore.New(), "s-seal")
	t.Cleanup(func() { h.Close(bg) })
	in := must(agent.OpenInbox(bg, h))
	must(in.Send(bg, agent.ListNextTurn, userText("w", "waiting")))
	if in.Seal() {
		t.Fatal("sealed with input waiting")
	}
	if err := in.Withdraw(bg, "w"); err != nil {
		t.Fatal(err)
	}
	if !in.Seal() {
		t.Fatal("an empty inbox did not seal")
	}
	n := h.Len()
	if _, err := in.SendWith(bg, agent.ListNextTurn, userText("late", "late")); !errors.Is(err, agent.ErrClosing) {
		t.Errorf("SendWith after the seal = %v", err)
	}
	if _, err := in.Hand(bg, userText("hand", "answer"), ""); !errors.Is(err, agent.ErrClosing) {
		t.Errorf("Hand after the seal = %v", err)
	}
	if h.Len() != n {
		t.Error("a refused admission appended")
	}
}
