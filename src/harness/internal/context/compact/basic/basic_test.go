package basic_test

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/basic"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/imageoffload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/prune"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

var bg = context.Background()

const (
	route  vocab.RouteID = "r/compact"
	sessID               = "s-compact"
	window               = 8000
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// runes is the fake token counter: one token per rune of text, a tool
// result's included.
func runes(m vocab.Message) int {
	n := 0
	for _, b := range m.Blocks() {
		switch {
		case b.Text != nil:
			n += utf8.RuneCountInString(b.Text.Text)
		case b.ToolResult != nil:
			for _, p := range b.ToolResult.Parts {
				if p.Text != nil {
					n += utf8.RuneCountInString(p.Text.Text)
				}
			}
		}
	}
	return n
}

// recorder keeps every step request the driver streamed.
type recorder struct {
	driver.Models
	mu   sync.Mutex
	sent []session.Request
}

func (r *recorder) Prepare(ctx context.Context, rt vocab.RouteID, model string, c vocab.Controls) (llm.Prepared, error) {
	p, err := r.Models.Prepare(ctx, rt, model, c)
	if err != nil {
		return nil, err
	}
	return recorded{Prepared: p, r: r}, nil
}

type recorded struct {
	llm.Prepared
	r *recorder
}

func (p recorded) Stream(ctx context.Context, req session.Request, sink llm.AttemptSink) iter.Seq[vocab.Chunk] {
	p.r.mu.Lock()
	p.r.sent = append(p.r.sent, req)
	p.r.mu.Unlock()
	return p.Prepared.Stream(ctx, req, sink)
}

type stubAgent struct {
	agent.Agent
	ref agent.Ref
}

func (a stubAgent) Ref() agent.Ref      { return a.ref }
func (a stubAgent) ScopeKey() scope.Key { return scope.Key{} }

// rig is one driven agent on st whose pipeline compacts with the basic engine
// over a fake window of 8000 tokens and the rune counter; the summariser and
// the steps share one scripted model.
type rig struct {
	t     *testing.T
	root  *cordis.Context
	sess  session.Handle
	inbox *agent.Inbox
	drv   *driver.Driver
	model *agent.Model
	tab   scope.Table
	sent  *recorder
	eng   *basic.Engine
	turns int
}

// testWindow is the fake 8000-token window of every selection.
func testWindow(agent.ModelSelection) (int, int, error) { return window, 0, nil }

func newRig(t *testing.T, st store.Store, turns ...fakemodel.Turn) *rig {
	t.Helper()
	return newRigWith(t, st, nil, turns...)
}

// newRigWith is newRig with the engine's options changed by tweak.
func newRigWith(t *testing.T, st store.Store, tweak func(*basic.Options), turns ...fakemodel.Turn) *rig {
	t.Helper()
	return newRigWrapped(t, st, tweak, nil, turns...)
}

// newRigWrapped is newRigWith whose driver writes the session through wrap.
func newRigWrapped(t *testing.T, st store.Store, tweak func(*basic.Options), wrap func(session.Session) session.Session, turns ...fakemodel.Turn) *rig {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		must(0, must(root.Use(c, cordis.None{})).Wait())
	}
	var (
		svc tools.Service
		tab scope.Table
	)
	g := must(root.Inject([]string{tools.Key.Name(), scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		if svc, err = tools.Key.Get(c); err != nil {
			return err
		}
		tab, err = scope.TableKey.Get(c)
		return err
	}))
	must(0, g.Wait())

	sess := must(session.NewService(root, st, session.Config{}).Create(bg, nil, session.CreateOptions{Header: session.Header{ID: sessID}}))
	rt := llm.New()
	fakemodel.Register(t, rt, route, fakemodel.NewTransport(t, turns...))
	o := basic.Options{
		Config:      compact.Default(),
		Sessions:    func(agent.Ref) (session.Session, error) { return sess, nil },
		Window:      testWindow,
		Model:       basic.RuntimeModel(rt),
		Count:       runes,
		CountHeader: func(surface.RequestHeader) int { return 0 },
	}
	if tweak != nil {
		tweak(&o)
	}
	eng := must(basic.New(o))
	_, _, err := request.New(root, request.Options{
		Table: tab, Compact: eng,
		Sessions: func(agent.Ref) (request.Log, error) { return sess, nil },
		Scopes:   func(agent.Ref) (scope.Key, error) { return scope.Key{}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, root: root, sess: sess, tab: tab, sent: &recorder{Models: rt}, eng: eng}
	r.inbox = must(agent.OpenInbox(bg, sess))
	r.model = must(agent.OpenModel(bg, sess, agent.ModelOptions{Initial: agent.ModelSelection{Route: route}}))
	ps := must(prompt.New(root, tab, prompt.Config{}))
	var ds session.Session = sess
	if wrap != nil {
		ds = wrap(sess)
	}
	r.drv = must(driver.Start(driver.Options{
		Context: root, Agent: stubAgent{ref: agent.Ref{Session: session.ID(sessID), Incarnation: 1}},
		Session: ds, Inbox: r.inbox, Model: r.model, Models: r.sent, Tools: svc, Prompt: ps,
	}))
	t.Cleanup(r.close)
	return r
}

// close stops the driver and releases the session; it may run twice.
func (r *rig) close() {
	if r.drv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	if err := r.drv.Close(ctx); err != nil {
		r.t.Errorf("close the driver: %v", err)
	}
	if err := r.sess.Close(ctx); err != nil {
		r.t.Errorf("close the session: %v", err)
	}
	r.drv = nil
}

// turn sends text and waits for the agent to go idle.
func (r *rig) turn(text string) {
	r.t.Helper()
	r.turns++
	must(r.inbox.Send(bg, agent.ListNextTurn, agent.InboxMessage{ID: "m-" + string(rune('0'+r.turns)), Source: agent.SourceUser, Text: text}))
	ctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	if err := r.drv.WaitIdle(ctx); err != nil {
		r.t.Fatalf("wait idle: %v", err)
	}
}

func (r *rig) count(typ string) int {
	n := 0
	for _, e := range must(r.sess.Read(bg, 0, 0)) {
		if e.Type() == typ {
			n++
		}
	}
	return n
}

// The session at 7600 tokens after its first turn: a 3800-rune prompt and a
// 3800-rune answer.
var (
	bigPrompt = strings.Repeat("p", 3800)
	bigAnswer = strings.Repeat("a", 3800)
	summary   = "The user sent a long prompt of p and got a long answer of a."
)

// DH-T-CONTEXT-11 (25.3, C103): with a fake window of 8000 tokens and a
// session at 7600, two turns run exactly one compaction model call; the second
// proceeds on the reduced surface without summarising again.
//
//dsh:test DH-T-CONTEXT-11
func TestSummarisedOnceUnderPressure(t *testing.T) {
	// The script is exact: a second summary would ask for a turn that is not
	// there, and an unused turn fails the test.
	r := newRig(t, memstore.New(),
		fakemodel.Reply(bigAnswer),
		fakemodel.Reply(summary), fakemodel.Reply("second"),
		fakemodel.Reply("third"))
	r.turn(bigPrompt)
	if n := r.count(compact.RequestType.Name()); n != 0 {
		t.Fatalf("%d compactions under the threshold, want 0", n)
	}
	r.turn("next")
	r.turn("again")
	for _, typ := range []string{compact.StartType.Name(), compact.RequestType.Name(), compact.AttemptType.Name(), compact.SummaryType.Name(), compact.EndType.Name()} {
		if n := r.count(typ); n != 1 {
			t.Errorf("%d %s, want exactly 1", n, typ)
		}
	}
	sent := r.sent.requests()
	if len(sent) != 3 {
		t.Fatalf("%d step requests, want 3", len(sent))
	}
	for i, req := range sent[1:] {
		msgs := must(req.Messages())
		if !compact.IsCheckpoint(msgs[0]) {
			t.Errorf("turn %d: first message %+v, want the checkpoint", i+2, msgs[0])
		}
		if strings.Contains(req.Canonical(), bigAnswer) {
			t.Errorf("turn %d: the summarised answer is still sent", i+2)
		}
	}
	r.assertReplayed(sent[0])
}

// assertReplayed checks DH-ADR-CONTEXT-5: the summariser request replays the
// logged prefix (the first step's tools and messages, then its answer) byte
// for byte, forbids tools and appends exactly one instruction.
func (r *rig) assertReplayed(first session.Request) {
	r.t.Helper()
	var (
		seq   event.Seq
		found bool
	)
	for _, e := range must(r.sess.Read(bg, 0, 0)) {
		if e.Type() == compact.RequestType.Name() {
			seq, found = e.Seq(), true
		}
	}
	if !found {
		r.t.Fatal("no compaction/request")
	}
	req := must(r.sess.RequestFrom(seq))
	enc := func(v any) string { return string(must(json.Marshal(v))) }
	if got, want := enc(req.Tools()), enc(first.Tools()); got != want {
		r.t.Errorf("summariser tools %s, want the step's %s", got, want)
	}
	if c := req.Controls(); c.ToolChoice.Mode != vocab.ToolChoiceNone && len(req.Tools()) > 0 {
		r.t.Errorf("summariser tool choice %q, want none", c.ToolChoice.Mode)
	}
	msgs, prefix := must(req.Messages()), must(first.Messages())
	if len(msgs) != len(prefix)+2 {
		r.t.Fatalf("%d summariser messages, want the %d of the step, its answer and the instruction", len(msgs), len(prefix))
	}
	for i, m := range prefix {
		if got, want := enc(msgs[i]), enc(m); got != want {
			r.t.Errorf("message %d:\n got %s\nwant %s", i, got, want)
		}
	}
	if b := msgs[len(prefix)].Blocks(); msgs[len(prefix)].Role() != vocab.RoleAssistant || len(b) == 0 || b[0].Text == nil || b[0].Text.Text != bigAnswer {
		r.t.Errorf("message %d is not the logged answer", len(prefix))
	}
	last := msgs[len(msgs)-1]
	if b := last.Blocks(); last.Role() != vocab.RoleUser || len(b) != 1 || b[0].Text == nil || b[0].Text.Text != basic.Instruction {
		r.t.Errorf("last message %s, want the instruction", enc(last))
	}
}

func (r *recorder) requests() []session.Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sent)
}

func records(t *testing.T, st store.Store) []event.Record {
	t.Helper()
	rd := must(st.OpenRead(bg, sessID))
	defer func() { _ = rd.Close(bg) }()
	return must(rd.Read(bg, 0, 0, store.ReadOptions{WithAux: true}))
}

// DH-T-CONTEXT-12 (25.3, TC-07, INV-10): compaction on SQLite keeps every
// stored row: after the store is closed and reopened every pre-compaction row
// is byte-identical, only compaction rows were added, the surface hides the
// shadowed nodes and the full log keeps them. The request rebuilt after the
// compaction is the committed golden.
//
//dsh:test DH-T-CONTEXT-12
func TestCompactionPreservesEveryStoredRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	st := must(sqlite.Open(bg, path))
	r := newRig(t, st, fakemodel.Reply(bigAnswer), fakemodel.Reply(summary), fakemodel.Reply("second"))
	r.turn(bigPrompt)
	before := records(t, st)

	r.turn("next")
	sent := r.sent.requests()
	golden.Assert(t, "compact/request-after", []byte(sent[len(sent)-1].Canonical()))
	r.close()
	if err := st.Close(bg); err != nil {
		t.Fatal(err)
	}

	st = must(sqlite.Open(bg, path))
	t.Cleanup(func() { _ = st.Close(bg) })
	after := records(t, st)
	if len(after) <= len(before) {
		t.Fatalf("%d rows after, %d before: compaction added none", len(after), len(before))
	}
	for i, rec := range before {
		if !rec.Equal(after[i]) {
			t.Fatalf("row %d changed:\nbefore %+v\nafter  %+v", rec.Seq, rec, after[i])
		}
	}
	var sum compact.Summary
	for _, rec := range after[len(before):] {
		if rec.Type == compact.SummaryType.Name() {
			must(0, json.Unmarshal([]byte(rec.Payload), &sum))
		}
	}
	if len(sum.Shadowed) == 0 {
		t.Fatal("no compaction/summary row")
	}

	rs, release := must2(session.NewService(cordis.New(), st, session.Config{}).OpenRead(bg, sessID))
	defer release()
	visible := rs.History().Seqs()
	logged := map[event.Seq]bool{}
	for _, e := range must(rs.Read(bg, 0, 0)) {
		logged[e.Seq()] = true
	}
	for _, s := range sum.Shadowed {
		if slices.Contains(visible, s) {
			t.Errorf("shadowed node %d is still on the surface", s)
		}
		if !logged[s] {
			t.Errorf("shadowed node %d left the full log", s)
		}
	}
}

func must2[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(err)
	}
	return a, b
}

// forbidden is a summariser that fails the test when called.
type forbidden struct{ t *testing.T }

func (f forbidden) Summarize(context.Context, string, session.Request) (basic.Reply, error) {
	f.t.Error("the summariser was called after the backoff")
	return basic.Reply{}, nil
}

// DH-T-CONTEXT-11 (25.3, §6.2): after MaxConsecutiveFailures failed pressure
// compactions on a route the session stops compacting on it. The count is the
// session's log, not engine memory, so a new engine (a restarted host) over the
// same session keeps the backoff.
//
//dsh:test DH-T-CONTEXT-11
func TestFailedCompactionsBackOffAcrossRestart(t *testing.T) {
	// Each over-threshold turn first asks for a summary; an empty one fails.
	r := newRig(t, memstore.New(),
		fakemodel.Reply(bigAnswer),
		fakemodel.Reply(""), fakemodel.Reply("s2"),
		fakemodel.Reply(""), fakemodel.Reply("s3"),
		fakemodel.Reply(""), fakemodel.Reply("s4"),
		fakemodel.Reply("s5"))
	r.turn(bigPrompt)
	for _, text := range []string{"two", "three", "four", "five"} {
		r.turn(text)
	}
	if n := r.count(compact.EndType.Name()); n != 3 {
		t.Fatalf("%d compaction/end, want the 3 failures and no fourth try", n)
	}
	st := views.Refold(compact.StateView(), r.sess.Header(), must(r.sess.Read(bg, 0, 0)))
	if st.Route != route || st.Failures != 3 || st.Open != "" || st.FailedAt == 0 {
		t.Fatalf("compaction.state = %+v, want 3 failures on %s and no open bracket", st, route)
	}
	if st.Backoff("r/other", st.FailedAt, 3) {
		t.Fatal("another route is backed off")
	}
	if st.Backoff(route, st.FailedAt-1, 3) {
		t.Fatal("a shrunk history is still backed off")
	}
	// The restarted host reads the fold through its own registry.
	fresh := must(basic.New(basic.Options{
		Config:   compact.Default(),
		Sessions: func(agent.Ref) (session.Session, error) { return r.sess, nil },
		Window:   testWindow, Model: forbidden{t}, Count: runes,
		CountHeader: func(surface.RequestHeader) int { return 0 },
		Views:       views.New(),
	}))
	res, err := fresh.Consider(bg, agent.Ref{Session: session.ID(sessID), Incarnation: 1},
		request.Trigger{Kind: request.TriggerPressure, Turn: 6, Step: 1, Selection: agent.ModelSelection{Route: route}})
	if res != nil || err != nil {
		t.Fatalf("Consider after restart = %+v, %v; want the backoff kept", res, err)
	}
	if n := r.count(compact.StartType.Name()); n != 3 {
		t.Fatalf("%d compaction/start, want 3", n)
	}
}

// seed appends one user message, then, when tool is set, a tool call and its
// result carrying tool, before the rig's first turn.
func (r *rig) seed(user vocab.Message, tool string) {
	r.t.Helper()
	ds := []event.Draft{must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user}))}
	if tool != "" {
		call := must(vocab.NewMessage(vocab.RoleAssistant, vocab.ToolUseBlock("c1", "read", json.RawMessage(`{}`))))
		res := must(vocab.NewMessage(vocab.RoleTool, vocab.ToolResultBlock("c1", false, vocab.TextPart(tool))))
		ds = append(ds,
			must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: call})),
			must(event.ToolResult.Draft(event.Append(), event.ToolResultPayload{Message: res, CallID: "c1"})))
	}
	must(r.sess.AppendGroup(bg, ds))
}

// DH-T-CONTEXT-16 (25.4, DH-ADR-CONTEXT-6): model-free reductions run first.
// A tool result pushes the session over the threshold; the production pipeline
// prunes it, measures again and, the request now fitting, closes the
// compaction as reduced with no summariser call. The script has no summary
// turn: asking for one fails the test.
//
//dsh:test DH-T-CONTEXT-16
func TestPruneThatFitsSkipsTheSummary(t *testing.T) {
	r := newRigWith(t, memstore.New(), func(o *basic.Options) { o.Config.PruneChars = 1000 }, fakemodel.Reply("done"))
	big := strings.Repeat("line of tool output\n", 350)
	r.seed(must(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock("read it"))), big)
	r.turn("next")

	for typ, want := range map[string]int{
		compact.StartType.Name(): 1, prune.Type.Name(): 1, compact.EndType.Name(): 1,
		compact.RequestType.Name(): 0, compact.AttemptType.Name(): 0, compact.SummaryType.Name(): 0,
	} {
		if n := r.count(typ); n != want {
			t.Errorf("%d %s, want %d", n, typ, want)
		}
	}
	var order []string
	for _, e := range must(r.sess.Read(bg, 0, 0)) {
		switch e.Type() {
		case compact.StartType.Name(), prune.Type.Name():
			order = append(order, e.Type())
		case compact.EndType.Name():
			end := must(compact.EndType.As(e))
			order = append(order, e.Type()+":"+end.Outcome)
		}
	}
	if want := []string{compact.StartType.Name(), prune.Type.Name(), compact.EndType.Name() + ":" + compact.OutcomeReduced}; !slices.Equal(order, want) {
		t.Fatalf("compaction events %v, want %v", order, want)
	}
	sent := r.sent.requests()
	if len(sent) != 1 {
		t.Fatalf("%d step requests, want 1", len(sent))
	}
	if c := sent[0].Canonical(); strings.Contains(c, big) || !strings.Contains(c, "pruned ") {
		t.Error("the step request does not carry the pruned result")
	}
}

// DH-T-CONTEXT-17 (25.4, DH-ADR-CONTEXT-6): where the selected model's entry
// declares an image budget, the production pipeline offloads the oldest images
// before the step request is sent, under the threshold and with no compaction.
//
//dsh:test DH-T-CONTEXT-17
func TestDeclaredImageBudgetOffloadsBeforeDispatch(t *testing.T) {
	r := newRigWith(t, memstore.New(), func(o *basic.Options) {
		o.Images = func(sel agent.ModelSelection) (int, bool) { return 1, sel.Route == route }
	}, fakemodel.Reply("seen"))
	r.seed(must(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock("one"), vocab.ImageBlock("image/png", "att-1"), vocab.ImageBlock("image/png", "att-2"))), "")
	r.turn("look")

	if n := r.count(imageoffload.Type.Name()); n != 1 {
		t.Fatalf("%d image/offload, want 1", n)
	}
	if n := r.count(compact.StartType.Name()); n != 0 {
		t.Fatalf("%d compaction/start under the threshold, want 0", n)
	}
	sent := r.sent.requests()
	if len(sent) != 1 {
		t.Fatalf("%d step requests, want 1", len(sent))
	}
	var refs []string
	for _, m := range must(sent[0].Messages()) {
		for _, b := range m.Blocks() {
			if b.Image != nil {
				refs = append(refs, b.Image.Ref)
			}
		}
	}
	if !slices.Equal(refs, []string{"att-2"}) {
		t.Fatalf("sent images %v, want only the newest", refs)
	}
}

// DH-ADR-CONTEXT-6: the budget counts the step's incoming images, which
// enter the history after the check. One stored image plus one incoming
// under keep=1 dispatches only the incoming one.
func TestImageBudgetCountsTheIncomingBatch(t *testing.T) {
	r := newRigWith(t, memstore.New(), func(o *basic.Options) {
		o.Images = func(sel agent.ModelSelection) (int, bool) { return 1, sel.Route == route }
	}, fakemodel.Reply("seen"))
	r.seed(must(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock("one"), vocab.ImageBlock("image/png", "att-old"))), "")
	must(r.inbox.Send(bg, agent.ListNextTurn, agent.InboxMessage{ID: "m-img", Source: agent.SourceUser, Text: "look",
		Images: []vocab.Image{{MediaType: "image/png", Ref: "att-new"}}}))
	ctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	if err := r.drv.WaitIdle(ctx); err != nil {
		t.Fatalf("wait idle: %v", err)
	}

	sent := r.sent.requests()
	if len(sent) != 1 {
		t.Fatalf("%d step requests, want 1", len(sent))
	}
	var refs []string
	for _, m := range must(sent[0].Messages()) {
		for _, b := range m.Blocks() {
			if b.Image != nil {
				refs = append(refs, b.Image.Ref)
			}
		}
	}
	if !slices.Equal(refs, []string{"att-new"}) {
		t.Fatalf("sent images %v, want only the incoming one", refs)
	}
	if n := r.count(imageoffload.Type.Name()); n != 1 {
		t.Fatalf("%d image/offload, want 1", n)
	}
}

// DH-ADR-CONTEXT-6: a batch that alone exceeds the declared budget is logged
// whole with an image/offload of its older image in the same group, so the
// first dispatch carries the placeholder and a reopened session derives the
// same reduced history.
func TestImageBudgetFitsAnOversizedIncomingBatch(t *testing.T) {
	fitOversizedBatch(t, nil)
}

// interleaved appends one log-only row, standing for a concurrent inbox
// splice, just before the first admission group carrying an image/offload is
// written: after the driver read the head and built the group's coordinates.
type interleaved struct {
	session.Session
	at event.Seq
}

func (s *interleaved) splice(ctx context.Context, ds []event.Draft) error {
	if s.at != 0 || !slices.ContainsFunc(ds, func(d event.Draft) bool { return d.Type() == imageoffload.Type.Name() }) {
		return nil
	}
	rc, err := s.Session.AppendPluginRecord(ctx, "plugin:test/splice", json.RawMessage(`{}`))
	s.at = rc.Seq
	return err
}

func (s *interleaved) AppendGroup(ctx context.Context, ds []event.Draft) ([]event.Receipt, error) {
	if err := s.splice(ctx, ds); err != nil {
		return nil, err
	}
	return s.Session.AppendGroup(ctx, ds)
}

func (s *interleaved) AppendGroupAt(ctx context.Context, first event.Seq, ds []event.Draft) ([]event.Receipt, error) {
	if err := s.splice(ctx, ds); err != nil {
		return nil, err
	}
	return s.Session.AppendGroupAt(ctx, first, ds)
}

// DH-ADR-CONTEXT-6: an append landing between the admission's head read and
// its write moves the batch; the offload still names the stored image, so the
// first dispatch keeps the budget and the reopened history agrees.
func TestAdmittedOffloadSurvivesAConcurrentAppend(t *testing.T) {
	var w *interleaved
	admitted := fitOversizedBatch(t, func(s session.Session) session.Session {
		w = &interleaved{Session: s}
		return w
	})
	if w.at == 0 || w.at >= admitted {
		t.Fatalf("spliced row at %d, admitted message at %d; want the splice first", w.at, admitted)
	}
}

// fitOversizedBatch runs a two-image batch under keep=1 with the driver's
// session wrapped by wrap and checks the logged offload, the first dispatch
// and the reopened history; it returns the admitted message's seq.
func fitOversizedBatch(t *testing.T, wrap func(session.Session) session.Session) event.Seq {
	t.Helper()
	st := memstore.New()
	r := newRigWrapped(t, st, func(o *basic.Options) {
		o.Images = func(sel agent.ModelSelection) (int, bool) { return 1, sel.Route == route }
	}, wrap, fakemodel.Reply("seen"))
	must(r.inbox.Send(bg, agent.ListNextTurn, agent.InboxMessage{ID: "m-two", Source: agent.SourceUser, Text: "look",
		Images: []vocab.Image{{MediaType: "image/png", Ref: "att-a"}, {MediaType: "image/png", Ref: "att-b"}}}))
	ctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	if err := r.drv.WaitIdle(ctx); err != nil {
		t.Fatalf("wait idle: %v", err)
	}

	sent := r.sent.requests()
	if len(sent) != 1 {
		t.Fatalf("%d step requests, want 1", len(sent))
	}
	var refs []string
	placeholder := false
	for _, m := range must(sent[0].Messages()) {
		for _, b := range m.Blocks() {
			if b.Image != nil {
				refs = append(refs, b.Image.Ref)
			}
			if b.Text != nil && b.Text.Text == imageoffload.Placeholder(vocab.Image{MediaType: "image/png", Ref: "att-a"}) {
				placeholder = true
			}
		}
	}
	if !slices.Equal(refs, []string{"att-b"}) || !placeholder {
		t.Fatalf("sent images %v (placeholder %v), want only att-b and att-a's placeholder", refs, placeholder)
	}

	// The admitted message is logged whole; one image/offload in its group
	// names att-a, so the reduction is the versioned rewrite's (INV-10).
	var (
		admitted event.Event
		found    bool
		offloads []imageoffload.Offload
	)
	for _, e := range must(r.sess.Read(bg, 0, 0)) {
		switch e.Type() {
		case event.UserMessage.Name():
			if strings.Contains(e.Raw(), "att-b") {
				admitted, found = e, true
			}
		case imageoffload.Type.Name():
			var p imageoffload.Offload
			must(0, json.Unmarshal([]byte(e.Raw()), &p))
			offloads = append(offloads, p)
		}
	}
	if !found || !strings.Contains(admitted.Raw(), "att-a") || strings.Contains(admitted.Raw(), "[image omitted") {
		t.Fatalf("admitted user/message %v; want both images stored", admitted)
	}
	want := []imageoffload.Occurrence{{Seq: admitted.Seq(), Index: 0}}
	if len(offloads) != 1 || offloads[0].Reason != imageoffload.ReasonBudget || !slices.Equal(offloads[0].Occurrences, want) {
		t.Fatalf("image/offload %+v; want one budget offload of %v", offloads, want)
	}

	live := must(imageoffload.View(r.sess.History()))
	r.close()
	rs, release := must2(session.NewService(cordis.New(), st, session.Config{}).OpenRead(bg, sessID))
	defer release()
	again := must(imageoffload.View(rs.History()))
	if !reflect.DeepEqual(again, live) {
		t.Fatal("the reopened history differs from the live one")
	}
	for _, n := range again {
		if n.Seq != admitted.Seq() {
			continue
		}
		for _, m := range must(sent[0].Messages()) {
			if m.ID() == n.Message.ID() && !reflect.DeepEqual(m.Blocks(), n.Message.Blocks()) {
				t.Fatalf("reopened node %+v differs from the sent message %+v", n.Message.Blocks(), m.Blocks())
			}
		}
	}
	return admitted.Seq()
}

// DH-T-CONTEXT-11 (25.3, §6.2): the backoff lasts until the route changes or
// the history shrinks. A step captured on another route resets the run, so
// changing away and back retries; a closed bracket leaves none open.
//
//dsh:test DH-T-CONTEXT-11
func TestBackoffResetsWhenTheRouteChanges(t *testing.T) {
	sess := must(session.NewService(cordis.New(), memstore.New(), session.Config{}).Create(bg, nil, session.CreateOptions{}))
	t.Cleanup(func() { _ = sess.Close(bg) })
	fail := func(id string, pressure int) {
		must(sess.Append(bg, must(compact.StartType.Draft(compact.Start{ID: id, Trigger: "pressure", Route: route, Pressure: pressure}))))
		must(sess.Append(bg, must(compact.EndType.Draft(compact.End{ID: id, Outcome: compact.OutcomeFailed}))))
	}
	capture := func(rt vocab.RouteID) {
		must(sess.Append(bg, must(agent.SelectionType.Draft(agent.SelectionRecord{Selection: agent.ModelSelection{Route: rt}, Source: agent.SourceDefault, Turn: 1, Step: 1}))))
	}
	state := func() compact.State {
		return views.Refold(compact.StateView(), sess.Header(), must(sess.Read(bg, 0, 0)))
	}

	capture(route)
	fail("c-1", 7000)
	fail("c-2", 7100)
	fail("c-3", 7200)
	if st := state(); !st.Backoff(route, 7200, 3) || st.Open != "" {
		t.Fatalf("after 3 failures %+v, want backed off with no open bracket", st)
	}
	capture(route)
	if !state().Backoff(route, 7300, 3) {
		t.Fatal("a step on the same route reset the backoff")
	}
	capture("r/other")
	capture(route)
	if st := state(); st.Backoff(route, 7300, 3) || st.Failures != 0 {
		t.Fatalf("after changing away and back %+v, want no backoff", st)
	}
}

// down is a summariser whose model is unreachable.
type down struct{}

func (down) Summarize(context.Context, string, session.Request) (basic.Reply, error) {
	return basic.Reply{}, errors.New("model unreachable")
}

// endRefused is a session whose store refuses compaction/end.
type endRefused struct{ session.Session }

func (s endRefused) Append(ctx context.Context, d event.Draft) (event.Receipt, error) {
	if d.Type() == compact.EndType.Name() {
		return event.Receipt{}, errors.New("disk full")
	}
	return s.Session.Append(ctx, d)
}

// 25.3 (§7): a failed compaction whose close cannot be stored reports both
// failures, not only the first, and leaves its bracket open; the next Consider
// closes it as interrupted.
func TestUnstoredCloseIsReported(t *testing.T) {
	r := newRig(t, memstore.New(), fakemodel.Reply(bigAnswer))
	r.turn(bigPrompt)
	eng := func(s session.Session, cfg compact.Config) *basic.Engine {
		return must(basic.New(basic.Options{
			Config: cfg, Sessions: func(agent.Ref) (session.Session, error) { return s, nil },
			Window: testWindow, Model: down{}, Count: runes,
			CountHeader: func(surface.RequestHeader) int { return 0 },
			Views:       views.New(),
		}))
	}
	ref := agent.Ref{Session: session.ID(sessID), Incarnation: 1}
	trig := func(k request.TriggerKind) request.Trigger {
		return request.Trigger{Kind: k, Turn: 2, Step: 1, Selection: agent.ModelSelection{Route: route}}
	}
	_, err := eng(endRefused{r.sess}, compact.Default()).Consider(bg, ref, trig(request.TriggerManual))
	if err == nil || !strings.Contains(err.Error(), "model unreachable") || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("Consider = %v; want the summary failure and the unstored close", err)
	}
	st := views.Refold(compact.StateView(), r.sess.Header(), must(r.sess.Read(bg, 0, 0)))
	if st.Open == "" || r.count(compact.EndType.Name()) != 0 {
		t.Fatalf("compaction.state = %+v; want the bracket left open", st)
	}
	off := compact.Default()
	off.Auto = false
	if res, err := eng(r.sess, off).Consider(bg, ref, trig(request.TriggerPressure)); res != nil || err != nil {
		t.Fatalf("Consider = %+v, %v", res, err)
	}
	st = views.Refold(compact.StateView(), r.sess.Header(), must(r.sess.Read(bg, 0, 0)))
	if st.Open != "" || st.Failures != 0 || r.count(compact.EndType.Name()) != 1 {
		t.Fatalf("compaction.state = %+v after resume; want one interrupted close", st)
	}
}

// says is a summariser that always answers text.
type says string

func (s says) Summarize(context.Context, string, session.Request) (basic.Reply, error) {
	return basic.Reply{Text: string(s)}, nil
}

// flushFails is a session whose store cannot flush once a group is appended.
type flushFails struct {
	session.Session
	grouped bool
}

func (s *flushFails) AppendGroup(ctx context.Context, ds []event.Draft) ([]event.Receipt, error) {
	s.grouped = true
	return s.Session.AppendGroup(ctx, ds)
}

func (s *flushFails) Flush(ctx context.Context) (session.Offset, error) {
	if s.grouped {
		return s.Session.Durable(), errors.New("fsync: disk full")
	}
	return s.Session.Flush(ctx)
}

// 25.3 (§7 "commit as one group, then flush"): a /compact reports success only
// once its group is durable, and a flush that fails after the group is stored
// is the /compact's failure, with the one end already stored and no second.
func TestManualCompactionFlushesItsGroup(t *testing.T) {
	ref := agent.Ref{Session: session.ID(sessID), Incarnation: 1}
	manual := request.Trigger{Kind: request.TriggerManual, Turn: 2, Step: 1, Selection: agent.ModelSelection{Route: route}}
	eng := func(s session.Session) *basic.Engine {
		return must(basic.New(basic.Options{
			Config: compact.Default(), Sessions: func(agent.Ref) (session.Session, error) { return s, nil },
			Window: testWindow, Model: says(summary), Count: runes,
			CountHeader: func(surface.RequestHeader) int { return 0 },
			Views:       views.New(),
		}))
	}

	r := newRig(t, memstore.New(), fakemodel.Reply(bigAnswer))
	r.turn(bigPrompt)
	if res, err := eng(r.sess).Consider(bg, ref, manual); err != nil || res == nil || res.Outcome != compact.OutcomeSummarized {
		t.Fatalf("Consider = %+v, %v", res, err)
	}
	if durable, stored := r.sess.Durable(), len(must(r.sess.Read(bg, 0, 0))); int(durable) < stored {
		t.Fatalf("durable offset %d after /compact, want the %d stored events", durable, stored)
	}

	r = newRig(t, memstore.New(), fakemodel.Reply(bigAnswer))
	r.turn(bigPrompt)
	res, err := eng(&flushFails{Session: r.sess}).Consider(bg, ref, manual)
	if res != nil || err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("Consider = %+v, %v; want the flush failure", res, err)
	}
	if _, ends := r.compactions(); len(ends) != 1 || ends[0].Outcome != compact.OutcomeSummarized {
		t.Fatalf("ends %+v, want the one stored summarised end", ends)
	}
}

// efforts records the effort and model each summary call is prepared with.
type efforts struct {
	*fakemodel.Adapter
	mu     sync.Mutex
	got    []string
	models []string
}

func (a *efforts) Prepare(ctx context.Context, r vocab.RouteID, m string, cfg vocab.CallConfig) (llm.Call, error) {
	a.mu.Lock()
	a.got = append(a.got, cfg.Controls.Effort)
	a.models = append(a.models, m)
	a.mu.Unlock()
	return a.Adapter.Prepare(ctx, r, m, cfg)
}

// DH-ADR-CONTEXT-5: the summary asks for the lowest effort the route's model
// accepts, so a route whose default is high still summarises at low.
func TestSummaryUsesTheLowestEffort(t *testing.T) {
	summariser := llm.New()
	ad := &efforts{Adapter: fakemodel.NewAdapter(fakemodel.NewTransport(t, fakemodel.Reply(summary)))}
	fakemodel.RegisterRoute(t, summariser, llm.Route{
		ID: route, Models: []llm.Model{{Name: fakemodel.ModelName, Efforts: []string{"low", "medium", "high"}}},
		Defaults: vocab.Controls{Effort: "high"}, Adapter: ad,
	})
	r := newRigWith(t, memstore.New(), func(o *basic.Options) {
		o.Model = basic.RuntimeModel(summariser)
		o.Efforts = summariser.Efforts
	}, fakemodel.Reply(bigAnswer), fakemodel.Reply("second"))
	r.turn(bigPrompt)
	r.turn("next")
	if !slices.Equal(ad.got, []string{"low"}) {
		t.Fatalf("summary efforts = %v, want [low] over the route's default high", ad.got)
	}
	for _, e := range must(r.sess.Read(bg, 0, 0)) {
		if e.Type() == compact.RequestType.Name() {
			if req := must(compact.RequestType.Decode(e.Record())); req.Effort != "low" {
				t.Fatalf("logged summary request effort = %q, want low", req.Effort)
			}
		}
	}
}

// imagesRefused is a provider's refusal of the request's images.
var imagesRefused = fakemodel.Turn{Events: []fakemodel.Event{fakemodel.Error(vocab.CodeImageOffloadRequired, "too many images")}}

// repairRig is a rig with Repair on agent.AttemptFailed and a user message
// carrying two images, sent with "look".
func repairRig(t *testing.T, turns ...fakemodel.Turn) *rig {
	t.Helper()
	r := newRig(t, memstore.New(), turns...)
	must(agent.AttemptFailed.On(r.root, r.eng.Repair))
	r.seed(must(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock("one"), vocab.ImageBlock("image/png", "att-1"), vocab.ImageBlock("image/png", "att-2"))), "")
	r.turn("look")
	return r
}

func sentImages(req session.Request) int {
	n := 0
	for _, m := range must(req.Messages()) {
		for _, b := range m.Blocks() {
			if b.Image != nil {
				n++
			}
		}
	}
	return n
}

// lastTurnEnd is the reason the last turn ended.
func (r *rig) lastTurnEnd() event.Reason {
	var end event.TurnEnd
	for _, e := range must(r.sess.Read(bg, 0, 0)) {
		if e.Type() == event.TurnEndType.Name() {
			end = must(event.TurnEndType.Decode(e.Record()))
		}
	}
	return end.Reason
}

// Architecture F2: an attempt the provider refuses for its images is repaired
// once: the images are offloaded (reason rejected) and the step retried on the
// reduced surface, which succeeds.
func TestRefusedImagesAreRepairedOnce(t *testing.T) {
	r := repairRig(t, imagesRefused, fakemodel.Reply("seen"))
	if n := r.count(imageoffload.Type.Name()); n != 1 {
		t.Fatalf("%d image/offload, want 1", n)
	}
	for _, e := range must(r.sess.Read(bg, 0, 0)) {
		if e.Type() == imageoffload.Type.Name() {
			if o := must(imageoffload.Type.Decode(e.Record())); o.Reason != imageoffload.ReasonRejected || len(o.Occurrences) != 2 {
				t.Fatalf("offload %+v, want both images for the rejection", o)
			}
		}
	}
	sent := r.sent.requests()
	if len(sent) != 2 || sentImages(sent[0]) != 2 || sentImages(sent[1]) != 0 {
		t.Fatalf("%d attempts; want 2, the retry without images", len(sent))
	}
	if end := r.lastTurnEnd(); end.Failure != nil {
		t.Fatalf("the repaired turn ended with %+v", end)
	}
}

// A second refusal in the same step is not repaired again: the turn ends with
// the provider's own failure after exactly one repair.
func TestExhaustedRepairKeepsTheFailure(t *testing.T) {
	r := repairRig(t, imagesRefused, imagesRefused)
	if n := r.count(imageoffload.Type.Name()); n != 1 {
		t.Fatalf("%d image/offload, want 1", n)
	}
	if n := len(r.sent.requests()); n != 2 {
		t.Fatalf("%d attempts, want 2: one repair, no more", n)
	}
	if end := r.lastTurnEnd(); end.Failure == nil || end.Failure.Code != vocab.CodeImageOffloadRequired {
		t.Fatalf("turn ended %+v, want the provider's llm/image-offload-required", end)
	}
}

var overflowed = fakemodel.Turn{Events: []fakemodel.Event{fakemodel.Error(vocab.CodeContextWindowExceeded, "prompt is too long")}}

// overflowRig is a rig with Repair on agent.AttemptFailed and pressure
// compaction off, whose session holds the 7600-token first turn; the second
// turn, "next", is sent by the test.
func overflowRig(t *testing.T, turns ...fakemodel.Turn) *rig {
	t.Helper()
	r := newRigWith(t, memstore.New(), func(o *basic.Options) { o.Config.Auto = false }, append([]fakemodel.Turn{fakemodel.Reply(bigAnswer)}, turns...)...)
	must(agent.AttemptFailed.On(r.root, r.eng.Repair))
	r.turn(bigPrompt)
	r.turn("next")
	return r
}

// compactions are the session's compaction/start and compaction/end records.
func (r *rig) compactions() ([]compact.Start, []compact.End) {
	var starts []compact.Start
	var ends []compact.End
	for _, e := range must(r.sess.Read(bg, 0, 0)) {
		switch e.Type() {
		case compact.StartType.Name():
			starts = append(starts, must(compact.StartType.Decode(e.Record())))
		case compact.EndType.Name():
			ends = append(ends, must(compact.EndType.Decode(e.Record())))
		}
	}
	return starts, ends
}

// DH-E-CONTEXT-4 (1), in-process: with automatic pressure off, an attempt the
// provider refuses as too long runs one compaction with trigger overflow and
// is retried once in the same step on the summarised surface, which succeeds.
func TestOverflowIsCompactedAndRetriedOnce(t *testing.T) {
	r := overflowRig(t, overflowed, fakemodel.Reply(summary), fakemodel.Reply("ok"))
	starts, ends := r.compactions()
	if len(starts) != 1 || starts[0].Trigger != string(request.TriggerOverflow) || len(ends) != 1 || ends[0].Outcome != compact.OutcomeSummarized {
		t.Fatalf("compactions %+v ended %+v, want one overflow compaction summarised", starts, ends)
	}
	sent := r.sent.requests()
	if len(sent) != 3 {
		t.Fatalf("%d step attempts, want 3: the first turn, the refused one and its retry", len(sent))
	}
	if before, after := len(must(sent[1].Messages())), len(must(sent[2].Messages())); after >= before {
		t.Fatalf("the retry carried %d messages, the refused attempt %d; want the summarised surface", after, before)
	}
	if end := r.lastTurnEnd(); end.Failure != nil {
		t.Fatalf("the repaired turn ended with %+v", end)
	}
}

// DH-E-CONTEXT-4 (2), in-process: a summariser that cannot serve closes the
// overflow compaction failed, the step is not retried, and the turn ends with
// the provider's original overflow, not the summariser's failure.
func TestFailedOverflowCompactionKeepsTheOverflow(t *testing.T) {
	r := overflowRig(t, overflowed, fakemodel.Status(401))
	starts, ends := r.compactions()
	if len(starts) != 1 || starts[0].Trigger != string(request.TriggerOverflow) || len(ends) != 1 || ends[0].Outcome != compact.OutcomeFailed {
		t.Fatalf("compactions %+v ended %+v, want one overflow compaction failed", starts, ends)
	}
	if n := r.count(compact.AttemptType.Name()); n != 1 {
		t.Fatalf("%d compaction/attempt, want the one failed call", n)
	}
	if n := len(r.sent.requests()); n != 2 {
		t.Fatalf("%d step attempts, want 2: no retry after a failed repair", n)
	}
	if end := r.lastTurnEnd(); end.Failure == nil || end.Failure.Code != vocab.CodeContextWindowExceeded {
		t.Fatalf("turn ended %+v, want the provider's llm/context-window-exceeded", end)
	}
}

// DH-D-CONTEXT-6 step 3 for an overflow: a model-free prune that brings the
// request under the threshold closes the overflow compaction as reduced, with
// no summariser call, even though older history is left to summarise; the
// step is retried on the pruned surface. The script has no summary turn.
func TestOverflowReducedByPruneSkipsTheSummary(t *testing.T) {
	r := newRigWith(t, memstore.New(), func(o *basic.Options) {
		o.Config.Auto, o.Config.PruneChars = false, 1000
	}, overflowed, fakemodel.Reply("ok"))
	must(agent.AttemptFailed.On(r.root, r.eng.Repair))
	big := strings.Repeat("line of tool output\n", 350)
	r.seed(must(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock(strings.Repeat("u", 3000)))), big)
	r.turn("next")

	starts, ends := r.compactions()
	if len(starts) != 1 || starts[0].Trigger != string(request.TriggerOverflow) || len(ends) != 1 || ends[0].Outcome != compact.OutcomeReduced {
		t.Fatalf("compactions %+v ended %+v, want one overflow compaction reduced", starts, ends)
	}
	if n := r.count(compact.RequestType.Name()); n != 0 {
		t.Fatalf("%d compaction/request, want no summariser call", n)
	}
	sent := r.sent.requests()
	if len(sent) != 2 || strings.Contains(sent[1].Canonical(), big) {
		t.Fatalf("%d step attempts; want 2, the retry on the pruned surface", len(sent))
	}
	if end := r.lastTurnEnd(); end.Failure != nil {
		t.Fatalf("the repaired turn ended with %+v", end)
	}
}

// The summary is served by the model the compaction was measured for, not the
// route's default: with "second" selected on a route whose default is "first",
// the call is prepared on "second" at that model's lowest effort, and the
// logged compaction/request names it.
func TestSummaryUsesTheSelectedModel(t *testing.T) {
	summariser := llm.New()
	ad := &efforts{Adapter: fakemodel.NewAdapter(fakemodel.NewTransport(t, fakemodel.Reply(summary)))}
	fakemodel.RegisterRoute(t, summariser, llm.Route{
		ID: route, Models: []llm.Model{{Name: "first", Efforts: []string{"high"}}, {Name: "second", Efforts: []string{"medium", "high"}}},
		Adapter: ad,
	})
	r := newRigWith(t, memstore.New(), func(o *basic.Options) {
		o.Model = basic.RuntimeModel(summariser)
		o.Efforts = summariser.Efforts
	}, fakemodel.Reply(bigAnswer))
	r.turn(bigPrompt)
	sel := agent.ModelSelection{Route: route, Model: "second"}
	if res, err := r.eng.Consider(bg, agent.Ref{Session: session.ID(sessID), Incarnation: 1}, request.Trigger{Kind: request.TriggerManual, Selection: sel}); err != nil || res == nil {
		t.Fatalf("Consider = %+v, %v", res, err)
	}
	if !slices.Equal(ad.models, []string{"second"}) || !slices.Equal(ad.got, []string{"medium"}) {
		t.Fatalf("summary prepared on models %v at efforts %v, want [second] at [medium]", ad.models, ad.got)
	}
	for _, e := range must(r.sess.Read(bg, 0, 0)) {
		if e.Type() == compact.RequestType.Name() {
			if req := must(compact.RequestType.Decode(e.Record())); req.Model != "second" {
				t.Fatalf("logged summary request model = %q, want second", req.Model)
			}
		}
	}
}
