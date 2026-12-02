package acpserver_test

import (
	"context"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpserver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
)

type echoIn struct {
	Text string `json:"text"`
}

// recorder keeps the updates a client saw, in order.
type recorder struct {
	mu  sync.Mutex
	got []acpwire.Update
}

func (r *recorder) add(_ string, u acpwire.Update) {
	r.mu.Lock()
	r.got = append(r.got, u)
	r.mu.Unlock()
}

func (r *recorder) updates() []acpwire.Update {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.got)
}

// A tool turn streams the tool call, its result, the reply and the usage of
// each model reply as session/update, in seq order, before the prompt settles.
func TestPromptForwardsCommittedEventsInOrder(t *testing.T) {
	root, reg, _ := newRegistry(t,
		fakemodel.Calls(fakemodel.Tool("c1", "echo", `{"text":"ping"}`)),
		fakemodel.Reply("pong"))
	register(t, root, tools.Define(tools.Spec[echoIn, string]{
		Name: "echo", Description: "Echoes its text.",
		Run: func(_ context.Context, in echoIn, _ tools.Run) (string, error) { return in.Text, nil },
	}))
	srv := must(acpserver.New(acpserver.Options{Owner: root, Agents: reg, Window: func(r vocab.RouteID) int64 {
		if r == route {
			return 1000
		}
		return 0
	}}))
	rec := &recorder{}
	c := dial(t, srv, rec.add)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	must(c.Initialize(ctx))
	id := must(c.NewSession(ctx, t.TempDir()))
	if stop := must(c.Prompt(ctx, id, "call echo")); stop != acpwire.EndTurn {
		t.Fatalf("stopReason = %q; want end_turn", stop)
	}

	got := rec.updates()
	var kinds []acpwire.UpdateKind
	for _, u := range got {
		kinds = append(kinds, u.Kind)
	}
	want := []acpwire.UpdateKind{acpwire.UpdateUsage, acpwire.UpdateToolCall, acpwire.UpdateToolResult, acpwire.UpdateText, acpwire.UpdateUsage}
	if !slices.Equal(kinds, want) {
		t.Fatalf("update kinds = %v; want %v (%+v)", kinds, want, got)
	}
	if call := got[1]; call.ToolCallID != "c1" || call.ToolName != "echo" || !strings.Contains(call.Text, "ping") {
		t.Fatalf("tool_call = %+v; want c1 echo with its arguments", call)
	}
	if res := got[2]; res.ToolCallID != "c1" || res.Failed || !strings.Contains(res.Text, "ping") {
		t.Fatalf("tool_call_update = %+v; want c1 completed with the echo", res)
	}
	if got[3].Text != "pong" {
		t.Fatalf("agent text = %q; want pong", got[3].Text)
	}
	if u := got[0]; u.Used != 2 || u.Size != 1000 {
		t.Fatalf("usage = %+v; want used 2 of a 1000-token window", u)
	}
}

// A prompt does not settle while a subagent of its session is still running,
// though the root is idle: it settles once the whole tree is quiet.
func TestPromptSettlesAtTreeQuiescence(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	root, reg, tr := newRegistry(t,
		fakemodel.Calls(fakemodel.Tool("k1", "hold", "")), // the child's first step
		fakemodel.Reply("root done"),                      // the root's turn
		fakemodel.Reply("child done"))                     // the child's last step
	register(t, root, tools.Define(tools.Spec[struct{}, string]{
		Name: "hold", Description: "Holds until released.",
		Run: func(ctx context.Context, _ struct{}, _ tools.Run) (string, error) {
			close(started)
			select {
			case <-release:
				return "released", nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		},
	}))
	srv := must(acpserver.New(acpserver.Options{Owner: root, Agents: reg}))
	rec := &recorder{}
	c := dial(t, srv, rec.add)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	must(c.Initialize(ctx))
	id := must(c.NewSession(ctx, t.TempDir()))
	parent, ok := reg.Get(session.ID(id))
	if !ok {
		t.Fatalf("no agent for session %s", id)
	}
	kid := must(reg.Create(root, agent.CreateOptions{Session: "ses_acp_kid", Parent: parent.Ref()}))
	t.Cleanup(func() { _ = kid.Dispose(context.Background()) })
	must(agent.Send(ctx, kid.Agent(), agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, By: "test", Text: "work"}))
	<-started

	type result struct {
		stop acpwire.StopReason
		err  error
	}
	settled := make(chan result, 1)
	go func() {
		stop, err := c.Prompt(ctx, id, "hi")
		settled <- result{stop, err}
	}()
	must(0, tr.WaitRequests(ctx, 2))
	must(0, agent.WaitIdle(ctx, parent))
	select {
	case r := <-settled:
		t.Fatalf("the prompt settled (%+v) while the subagent was running", r)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	r := <-settled
	if r.err != nil || r.stop != acpwire.EndTurn {
		t.Fatalf("prompt = %q, %v; want end_turn", r.stop, r.err)
	}
	if kid.Agent().Status() != agent.StatusIdle {
		t.Fatal("the prompt settled before the subagent was idle")
	}
	if got := rec.updates(); !slices.ContainsFunc(got, func(u acpwire.Update) bool { return u.Text == "root done" }) {
		t.Fatalf("updates = %+v; want the root's reply", got)
	}
}

// session/cancel aborts the turn with cause user: the prompt settles as
// cancelled, not as a failure or end_turn.
func TestSessionCancelSettlesAsCancelled(t *testing.T) {
	root, reg, tr := newRegistry(t, fakemodel.Turn{Hang: true})
	srv := must(acpserver.New(acpserver.Options{Owner: root, Agents: reg}))
	c := dial(t, srv, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	must(c.Initialize(ctx))
	id := must(c.NewSession(ctx, t.TempDir()))
	type result struct {
		stop acpwire.StopReason
		err  error
	}
	settled := make(chan result, 1)
	go func() {
		stop, err := c.Prompt(ctx, id, "hang")
		settled <- result{stop, err}
	}()
	must(0, tr.WaitRequests(ctx, 1))
	must(0, c.Cancel(ctx, id))
	if r := <-settled; r.err != nil || r.stop != acpwire.Cancelled {
		t.Fatalf("prompt = %q, %v; want cancelled", r.stop, r.err)
	}
}

// Cancelling a prompt while a tool runs still delivers the tool's committed
// result, drained after session/cancel cancelled the prompt's context: the
// prompt settles as cancelled with every committed update, not as an error.
func TestSessionCancelDrainsACancelledToolsResult(t *testing.T) {
	root, reg, _ := newRegistry(t, fakemodel.Calls(fakemodel.Tool("c1", "block", `{"text":""}`)))
	started := make(chan struct{})
	register(t, root, tools.Define(tools.Spec[echoIn, string]{
		Name: "block", Description: "Blocks until cancelled.",
		Run: func(ctx context.Context, _ echoIn, _ tools.Run) (string, error) {
			close(started)
			<-ctx.Done()
			return "", ctx.Err()
		},
	}))
	srv := must(acpserver.New(acpserver.Options{Owner: root, Agents: reg}))
	rec := &recorder{}
	c := dial(t, srv, rec.add)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	must(c.Initialize(ctx))
	id := must(c.NewSession(ctx, t.TempDir()))
	type result struct {
		stop acpwire.StopReason
		err  error
	}
	settled := make(chan result, 1)
	go func() {
		stop, err := c.Prompt(ctx, id, "call block")
		settled <- result{stop, err}
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("the tool never started")
	}
	must(0, c.Cancel(ctx, id))
	if r := <-settled; r.err != nil || r.stop != acpwire.Cancelled {
		t.Fatalf("prompt = %q, %v; want cancelled", r.stop, r.err)
	}
	if !slices.ContainsFunc(rec.updates(), func(u acpwire.Update) bool {
		return u.Kind == acpwire.UpdateToolResult && u.ToolCallID == "c1"
	}) {
		t.Fatalf("updates = %+v; want the cancelled tool's result", rec.updates())
	}
}

// session/cancel discards input parked behind the cancelled turn (InboxDiscard,
// cause user): a later prompt's turn never admits it.
func TestSessionCancelDiscardsParkedInput(t *testing.T) {
	root, reg, tr := newRegistry(t, fakemodel.Turn{Hang: true}, fakemodel.Reply("ok"))
	srv := must(acpserver.New(acpserver.Options{Owner: root, Agents: reg}))
	c := dial(t, srv, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	must(c.Initialize(ctx))
	id := must(c.NewSession(ctx, t.TempDir()))
	settled := make(chan error, 1)
	go func() {
		_, err := c.Prompt(ctx, id, "hang")
		settled <- err
	}()
	must(0, tr.WaitRequests(ctx, 1))
	h, ok := reg.Get(session.ID(id))
	if !ok {
		t.Fatalf("no agent for session %s", id)
	}
	must(agent.Send(ctx, h, agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, By: "test", Text: "parked-input"}))
	must(0, c.Cancel(ctx, id))
	must(0, <-settled)

	if stop := must(c.Prompt(ctx, id, "after")); stop != acpwire.EndTurn {
		t.Fatalf("stopReason = %q; want end_turn", stop)
	}
	discarded := false
	for _, ev := range must(h.Session().Read(ctx, 0, 1000)) {
		if ev.Type() == "user/message" && strings.Contains(ev.Raw(), "parked-input") {
			t.Fatalf("the cancelled turn's parked input ran later: %s", ev.Raw())
		}
		if ev.Type() == "agent/inbox/spliced" && strings.Contains(ev.Raw(), `"outcome":{"cause":"user","kind":"discarded"}`) {
			discarded = true
		}
	}
	if !discarded {
		t.Fatal("no inbox splice discarded the parked input with cause user")
	}
	if n := len(tr.Requests()); n != 2 {
		t.Fatalf("model requests = %d; want 2", n)
	}
}

// A turn that ends in error fails the prompt with a JSON-RPC error whose
// data.code is the failure's own code (sdk-acp-typert.md §6.2): a model that
// refuses the key fails it with -32000 and llm/auth, never end_turn.
func TestFailedTurnIsAnErrorWithDataCode(t *testing.T) {
	root, reg, _ := newRegistry(t, fakemodel.Status(401))
	c := dial(t, must(acpserver.New(acpserver.Options{Owner: root, Agents: reg})), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	must(c.Initialize(ctx))
	id := must(c.NewSession(ctx, t.TempDir()))
	stop, err := c.Prompt(ctx, id, "hello")
	if err == nil {
		t.Fatalf("prompt = %q, nil; want an error", stop)
	}
	if code, data := acpwire.Code(err), acpwire.DataCode(err); code != acpwire.CodeApplication || data != string(vocab.CodeAuth) {
		t.Fatalf("prompt error = %v (code %d, data.code %q); want -32000 with %s", err, code, data, vocab.CodeAuth)
	}
}

// trackedReader counts the reads of a closable transport still in flight.
type trackedReader struct {
	r       *io.PipeReader
	reads   atomic.Int32
	reading atomic.Int32
}

func (t *trackedReader) Read(p []byte) (int, error) {
	t.reads.Add(1)
	t.reading.Add(1)
	defer t.reading.Add(-1)
	return t.r.Read(p)
}

func (t *trackedReader) Close() error { return t.r.Close() }

// Cancelling Serve with the client's pipes still open ends the connection: the
// prompt in flight is cancelled, Serve returns, every session is closed and no
// read of the transport is left blocked behind it.
func TestServeStopsOnCancelWithPipesOpen(t *testing.T) {
	root, reg, tr := newRegistry(t, fakemodel.Turn{Hang: true})
	srv := must(acpserver.New(acpserver.Options{Owner: root, Agents: reg}))
	cr, sw := io.Pipe()
	sr, cw := io.Pipe()
	t.Cleanup(func() { _ = cw.Close(); _ = sw.Close() })
	serveCtx, stopServe := context.WithCancel(context.Background())
	served := make(chan error, 1)
	in := &trackedReader{r: sr}
	go func() { served <- srv.Serve(serveCtx, acpwire.Info{Name: "dsh"}, in, sw) }()
	c := acpwire.Dial(cr, cw, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	must(c.Initialize(ctx))
	id := must(c.NewSession(ctx, t.TempDir()))
	go func() { _, _ = c.Prompt(ctx, id, "hang") }()
	must(0, tr.WaitRequests(ctx, 1))

	stopServe()
	select {
	case <-served:
	case <-ctx.Done():
		t.Fatal("Serve did not return after its context was cancelled")
	}
	if st := must(srv.Status(ctx, id)); st.Open {
		t.Fatal("the session is still open after Serve returned")
	}
	if in.reads.Load() == 0 || in.reading.Load() != 0 {
		t.Fatalf("after Serve returned: %d reads, %d still blocked; want none blocked", in.reads.Load(), in.reading.Load())
	}
}
