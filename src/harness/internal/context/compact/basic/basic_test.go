package basic_test

import (
	"context"
	"encoding/json"
	"iter"
	"path/filepath"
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

// runes is the fake token counter: one token per rune of text.
func runes(m vocab.Message) int {
	n := 0
	for _, b := range m.Blocks() {
		if b.Text != nil {
			n += utf8.RuneCountInString(b.Text.Text)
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
	sent  *recorder
	turns int
}

// testWindow is the fake 8000-token window of every selection.
func testWindow(agent.ModelSelection) (int, int, error) { return window, 0, nil }

func newRig(t *testing.T, st store.Store, turns ...fakemodel.Turn) *rig {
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
	eng := must(basic.New(basic.Options{
		Config:      compact.Default(),
		Sessions:    func(agent.Ref) (session.Session, error) { return sess, nil },
		Window:      testWindow,
		Model:       basic.RuntimeModel(rt),
		Count:       runes,
		CountHeader: func(surface.RequestHeader) int { return 0 },
	}))
	_, _, err := request.New(root, request.Options{
		Table: tab, Compact: eng,
		Sessions: func(agent.Ref) (request.Log, error) { return sess, nil },
		Scopes:   func(agent.Ref) (scope.Key, error) { return scope.Key{}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, root: root, sess: sess, sent: &recorder{Models: rt}}
	r.inbox = must(agent.OpenInbox(bg, sess))
	mod := must(agent.OpenModel(bg, sess, agent.ModelOptions{Initial: agent.ModelSelection{Route: route}}))
	ps := must(prompt.New(root, tab, prompt.Config{}))
	r.drv = must(driver.Start(driver.Options{
		Context: root, Agent: stubAgent{ref: agent.Ref{Session: session.ID(sessID), Incarnation: 1}},
		Session: sess, Inbox: r.inbox, Model: mod, Models: r.sent, Tools: svc, Prompt: ps,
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

func (f forbidden) Summarize(context.Context, session.Request) (basic.Reply, error) {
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
	if n := basic.Failures(must(r.sess.Read(bg, 0, 0)), route); n != 3 {
		t.Fatalf("Failures = %d, want 3", n)
	}
	if n := basic.Failures(must(r.sess.Read(bg, 0, 0)), "r/other"); n != 0 {
		t.Fatalf("Failures on another route = %d, want 0", n)
	}
	fresh := must(basic.New(basic.Options{
		Config:   compact.Default(),
		Sessions: func(agent.Ref) (session.Session, error) { return r.sess, nil },
		Window:   testWindow, Model: forbidden{t}, Count: runes,
		CountHeader: func(surface.RequestHeader) int { return 0 },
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
