//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/basic"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/sessionref"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// cmcOuterT is the test running the suite; scenario-scoped TBs wrap it.
var cmcOuterT *testing.T

var cmcBG = context.Background()

// The rig matches the compaction engine's own unit rig (route, session id,
// message ids, prompts) so the request it rebuilds after compaction is the
// committed golden of the impl workstream.
const (
	cmcRoute  vocab.RouteID = "r/compact"
	cmcSessID               = "s-compact"
	cmcWindow               = 8000
)

var (
	cmcBigPrompt = strings.Repeat("p", 3800)
	cmcBigAnswer = strings.Repeat("a", 3800)
	cmcSummary   = "The user sent a long prompt of p and got a long answer of a."
)

// cmcGoldenDir is the impl's committed golden directory, relative to this
// package.
var cmcGoldenDir = filepath.Join("..", "..", "..", "internal", "context", "compact", "basic")

// ---------------------------------------------------------------------------
// Scenario-scoped testing.TB: the testkit helpers take a testing.TB and
// register cleanups; this TB runs them when the scenario ends and turns a
// Fatal into the failing step's error.
// ---------------------------------------------------------------------------

type cmcFatal struct{}

type cmcTB struct {
	testing.TB

	mu       sync.Mutex
	cleanups []func()
	errs     []string
}

func (t *cmcTB) Helper() {}

func (t *cmcTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

func (t *cmcTB) TempDir() string {
	dir, err := os.MkdirTemp("", "cmc-e2e-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func (t *cmcTB) Error(args ...any)            { t.record(fmt.Sprint(args...)) }
func (t *cmcTB) Errorf(f string, args ...any) { t.record(fmt.Sprintf(f, args...)) }
func (t *cmcTB) Fail()                        { t.record("failed") }
func (t *cmcTB) FailNow()                     { t.record("failed"); panic(cmcFatal{}) }
func (t *cmcTB) Fatal(args ...any)            { t.record(fmt.Sprint(args...)); panic(cmcFatal{}) }
func (t *cmcTB) Fatalf(f string, args ...any) { t.record(fmt.Sprintf(f, args...)); panic(cmcFatal{}) }
func (t *cmcTB) Skip(args ...any)             { t.Fatal("skip is not allowed in a required scenario") }
func (t *cmcTB) Skipf(f string, args ...any)  { t.Fatal("skip is not allowed in a required scenario") }
func (t *cmcTB) SkipNow()                     { t.Fatal("skip is not allowed in a required scenario") }
func (t *cmcTB) Skipped() bool                { return false }
func (t *cmcTB) Setenv(k, v string)           { t.Fatal("Setenv is not allowed in a godog scenario") }
func (t *cmcTB) Failed() bool                 { t.mu.Lock(); defer t.mu.Unlock(); return len(t.errs) > 0 }
func (t *cmcTB) record(msg string)            { t.mu.Lock(); defer t.mu.Unlock(); t.errs = append(t.errs, msg) }

func (t *cmcTB) err() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(t.errs, "; "))
}

func (t *cmcTB) close() {
	t.mu.Lock()
	cs := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(cs) - 1; i >= 0; i-- {
		cs[i]()
	}
}

func cmcMust[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// ---------------------------------------------------------------------------
// Driven agent whose request pipeline compacts with the basic engine over a
// fake 8000-token window and a one-token-per-rune counter.
// ---------------------------------------------------------------------------

func cmcRunes(m vocab.Message) int {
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

// cmcRecorder keeps every step request the driver streamed.
type cmcRecorder struct {
	driver.Models
	mu   sync.Mutex
	sent []session.Request
}

func (r *cmcRecorder) Prepare(ctx context.Context, rt vocab.RouteID, model string, c vocab.Controls) (llm.Prepared, error) {
	p, err := r.Models.Prepare(ctx, rt, model, c)
	if err != nil {
		return nil, err
	}
	return cmcRecorded{Prepared: p, r: r}, nil
}

func (r *cmcRecorder) requests() []session.Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sent)
}

type cmcRecorded struct {
	llm.Prepared
	r *cmcRecorder
}

func (p cmcRecorded) Stream(ctx context.Context, req session.Request, sink llm.AttemptSink) iter.Seq[vocab.Chunk] {
	p.r.mu.Lock()
	p.r.sent = append(p.r.sent, req)
	p.r.mu.Unlock()
	return p.Prepared.Stream(ctx, req, sink)
}

type cmcAgent struct {
	agent.Agent
	ref agent.Ref
}

func (a cmcAgent) Ref() agent.Ref      { return a.ref }
func (a cmcAgent) ScopeKey() scope.Key { return scope.Key{} }

type cmcRig struct {
	t     *cmcTB
	sess  session.Handle
	inbox *agent.Inbox
	drv   *driver.Driver
	sent  *cmcRecorder
	turns int
}

func cmcNewRig(t *cmcTB, st store.Store, turns ...fakemodel.Turn) *cmcRig {
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		cmcMust(0, cmcMust(root.Use(c, cordis.None{})).Wait())
	}
	var (
		svc tools.Service
		tab scope.Table
	)
	g := cmcMust(root.Inject([]string{tools.Key.Name(), scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		if svc, err = tools.Key.Get(c); err != nil {
			return err
		}
		tab, err = scope.TableKey.Get(c)
		return err
	}))
	cmcMust(0, g.Wait())

	sess := cmcMust(session.NewService(root, st, session.Config{}).Create(cmcBG, nil, session.CreateOptions{Header: session.Header{ID: cmcSessID}}))
	rt := llm.New()
	fakemodel.Register(t, rt, cmcRoute, fakemodel.NewTransport(t, turns...))
	eng := cmcMust(basic.New(basic.Options{
		Config:      compact.Default(),
		Sessions:    func(agent.Ref) (session.Session, error) { return sess, nil },
		Window:      func(agent.ModelSelection) (int, int, error) { return cmcWindow, 0, nil },
		Model:       basic.RuntimeModel(rt),
		Count:       cmcRunes,
		CountHeader: func(surface.RequestHeader) int { return 0 },
	}))
	if _, _, err := request.New(root, request.Options{
		Table: tab, Compact: eng,
		Sessions: func(agent.Ref) (request.Log, error) { return sess, nil },
		Scopes:   func(agent.Ref) (scope.Key, error) { return scope.Key{}, nil },
	}); err != nil {
		t.Fatal(err)
	}
	r := &cmcRig{t: t, sess: sess, sent: &cmcRecorder{Models: rt}}
	r.inbox = cmcMust(agent.OpenInbox(cmcBG, sess))
	model := cmcMust(agent.OpenModel(cmcBG, sess, agent.ModelOptions{Initial: agent.ModelSelection{Route: cmcRoute}}))
	ps := cmcMust(prompt.New(root, tab, prompt.Config{}))
	r.drv = cmcMust(driver.Start(driver.Options{
		Context: root, Agent: cmcAgent{ref: agent.Ref{Session: session.ID(cmcSessID), Incarnation: 1}},
		Session: sess, Inbox: r.inbox, Model: model, Models: r.sent, Tools: svc, Prompt: ps,
	}))
	t.Cleanup(r.close)
	return r
}

// close stops the driver and releases the session; it may run twice.
func (r *cmcRig) close() {
	if r.drv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(cmcBG, 10*time.Second)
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
func (r *cmcRig) turn(text string) {
	r.turns++
	cmcMust(r.inbox.Send(cmcBG, agent.ListNextTurn, agent.InboxMessage{ID: "m-" + string(rune('0'+r.turns)), Source: agent.SourceUser, Text: text}))
	ctx, cancel := context.WithTimeout(cmcBG, 10*time.Second)
	defer cancel()
	if err := r.drv.WaitIdle(ctx); err != nil {
		r.t.Fatalf("wait idle: %v", err)
	}
}

func (r *cmcRig) count(typ string) int {
	n := 0
	for _, e := range cmcMust(r.sess.Read(cmcBG, 0, 0)) {
		if e.Type() == typ {
			n++
		}
	}
	return n
}

func cmcRecords(st store.Store) []event.Record {
	rd := cmcMust(st.OpenRead(cmcBG, cmcSessID))
	defer func() { _ = rd.Close(cmcBG) }()
	return cmcMust(rd.Read(cmcBG, 0, 0, store.ReadOptions{WithAux: true}))
}

var cmcCompactionTypes = []string{
	compact.StartType.Name(), compact.RequestType.Name(), compact.AttemptType.Name(),
	compact.SummaryType.Name(), compact.EndType.Name(),
}

// ---------------------------------------------------------------------------
// Query fake for the mention scenario: a principal sees only its own sessions.
// ---------------------------------------------------------------------------

type cmcQueryFake struct {
	owner    map[session.ID]string
	sessions map[session.ID]sessionref.Captured
	reads    []session.ID
}

func (q *cmcQueryFake) Capture(_ context.Context, principal string, id session.ID) (sessionref.Captured, error) {
	if q.owner[id] != principal {
		return sessionref.Captured{}, herr.Newf(sessionref.CodeNotVisible, "session %s is not visible", id)
	}
	q.reads = append(q.reads, id)
	return q.sessions[id], nil
}

func cmcUserMsg(id, by, text string) vocab.Message {
	return cmcMust(agent.InboxMessage{ID: id, Source: agent.SourceUser, By: by, Text: text}.Message())
}

func cmcSessionOf(principal string) session.ID { return session.ID("s-" + strings.ToLower(principal)) }

func cmcSecretOf(principal string) string { return principal + "-PRIVATE-CONTENT-7f3a" }

// ---------------------------------------------------------------------------
// Scenario state and steps.
// ---------------------------------------------------------------------------

type cmcState struct {
	t *cmcTB

	dbPath string
	st     *sqlite.Store
	rig    *cmcRig
	before []event.Record
	after  []event.Record
	sum    compact.Summary

	fake *cmcQueryFake
	mres struct {
		out request.Output
		err error
	}
}

// guard runs a step body and turns a Fatal or panic into the step's error.
func (s *cmcState) guard(f func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			switch x := r.(type) {
			case cmcFatal:
				err = s.t.err()
			case error:
				err = x
			default:
				err = fmt.Errorf("panic: %v", r)
			}
			return
		}
		if err == nil {
			err = s.t.err()
		}
	}()
	f()
	return nil
}

func (s *cmcState) closeStore() error {
	if s.st == nil {
		return nil
	}
	err := s.st.Close(cmcBG)
	s.st = nil
	return err
}

func (s *cmcState) recordedSQLiteSession() error {
	return s.guard(func() {
		s.dbPath = filepath.Join(s.t.TempDir(), "sessions.db")
		s.st = cmcMust(sqlite.Open(cmcBG, s.dbPath))
		// First answer, the summary and the answer of the compacted turn.
		s.rig = cmcNewRig(s.t, s.st, fakemodel.Reply(cmcBigAnswer), fakemodel.Reply(cmcSummary), fakemodel.Reply("second"))
	})
}

func (s *cmcState) scriptedSession() error {
	return s.guard(func() {
		// The script is exact: a second summary would ask for a turn that is
		// not there, and an unused turn fails the scenario.
		s.rig = cmcNewRig(s.t, memstore.New(),
			fakemodel.Reply(cmcBigAnswer),
			fakemodel.Reply(cmcSummary), fakemodel.Reply("second"),
			fakemodel.Reply("third"))
	})
}

func (s *cmcState) firstTurnAt7600() error {
	return s.guard(func() {
		s.rig.turn(cmcBigPrompt)
		if n := s.rig.count(compact.RequestType.Name()); n != 0 {
			s.t.Fatalf("%d compactions at 7600 of 8000 tokens before the next turn, want 0", n)
		}
	})
}

func (s *cmcState) rowsDumped() error {
	return s.guard(func() {
		s.before = cmcRecords(s.st)
		if len(s.before) == 0 {
			s.t.Fatal("the recorded session stored no rows")
		}
		for _, rec := range s.before {
			if strings.HasPrefix(rec.Type, "compaction/") {
				s.t.Fatalf("row %d is %s before compaction ran", rec.Seq, rec.Type)
			}
		}
	})
}

func (s *cmcState) compactionRunsOnNextTurn() error {
	return s.guard(func() {
		s.rig.turn("next")
		if n := s.rig.count(compact.SummaryType.Name()); n != 1 {
			s.t.Fatalf("%d compaction summaries after the next turn, want 1", n)
		}
	})
}

func (s *cmcState) storeClosedAndReopened() error {
	return s.guard(func() {
		s.rig.close()
		if err := s.closeStore(); err != nil {
			s.t.Fatalf("close the store: %v", err)
		}
		s.st = cmcMust(sqlite.Open(cmcBG, s.dbPath))
		s.after = cmcRecords(s.st)
	})
}

func (s *cmcState) preRowsByteIdentical() error {
	return s.guard(func() {
		if len(s.after) < len(s.before) {
			s.t.Fatalf("%d rows after reopening, %d before: rows were lost", len(s.after), len(s.before))
		}
		for i, rec := range s.before {
			if !rec.Equal(s.after[i]) {
				s.t.Fatalf("row %d changed:\nbefore %+v\nafter  %+v", rec.Seq, rec, s.after[i])
			}
			if rec.Payload != s.after[i].Payload {
				s.t.Fatalf("row %d payload is not byte-identical", rec.Seq)
			}
		}
	})
}

func (s *cmcState) onlyCompactionGroupAdded() error {
	return s.guard(func() {
		added := s.after[len(s.before):]
		if len(added) == 0 {
			s.t.Fatal("compaction added no rows")
		}
		last := s.before[len(s.before)-1].Seq
		listing := cmcListing(added)
		for i, rec := range added {
			if rec.Seq <= last {
				s.t.Fatalf("row %d (%s) was written inside the pre-compaction log", rec.Seq, rec.Type)
			}
			if i > 0 && rec.Seq != added[i-1].Seq+1 {
				s.t.Fatalf("added rows are not contiguous at %d:\n%s", rec.Seq, listing)
			}
		}

		// Isolate the compaction delta: the bracket from its one start to its
		// one end. The rest of the delta is the next turn's own rows.
		first, end := -1, -1
		for i, rec := range added {
			switch rec.Type {
			case compact.StartType.Name():
				if first >= 0 {
					s.t.Fatalf("two compaction/start rows:\n%s", listing)
				}
				first = i
			case compact.EndType.Name():
				if end >= 0 {
					s.t.Fatalf("two compaction/end rows:\n%s", listing)
				}
				end = i
			}
		}
		if first < 0 || end < first {
			s.t.Fatalf("no closed compaction bracket in the added rows:\n%s", listing)
		}
		group := added[first : end+1]

		// The complete allowed row set of the compaction group, in order:
		// start, request, attempt, then the one committed group of summary,
		// checkpoint and end on consecutive seqs. Any other row inside the
		// bracket fails.
		want := []string{
			compact.StartType.Name(), compact.RequestType.Name(), compact.AttemptType.Name(),
			compact.SummaryType.Name(), event.UserMessage.Name(), compact.EndType.Name(),
		}
		got := make([]string, len(group))
		for i, rec := range group {
			got[i] = rec.Type
		}
		if !slices.Equal(got, want) {
			s.t.Fatalf("the compaction group holds %v, want exactly %v:\n%s", got, want, listing)
		}
		start := cmcMust(compact.StartType.Decode(group[0]))
		req := cmcMust(compact.RequestType.Decode(group[1]))
		att := cmcMust(compact.AttemptType.Decode(group[2]))
		s.sum = cmcMust(compact.SummaryType.Decode(group[3]))
		cp := group[4]
		fin := cmcMust(compact.EndType.Decode(group[5]))
		id := start.ID
		for name, other := range map[string]string{"request": req.ID, "attempt": att.ID, "summary": s.sum.ID, "end": fin.ID} {
			if other != id {
				s.t.Errorf("compaction/%s belongs to %q, want the group's %q", name, other, id)
			}
		}
		if att.RequestSeq != group[1].Seq {
			s.t.Errorf("the attempt answers request %d, want %d", att.RequestSeq, group[1].Seq)
		}
		if fin.Outcome != compact.OutcomeSummarized {
			s.t.Errorf("the group ends %q, want %q", fin.Outcome, compact.OutcomeSummarized)
		}
		for _, rec := range []event.Record{group[0], group[1], group[2], group[3], group[5]} {
			if !rec.Ignorable || len(rec.Sources) != 0 || rec.Op == event.OpReplace {
				s.t.Errorf("%s row %d is not a log-only compaction row: %+v", rec.Type, rec.Seq, rec)
			}
		}

		// The checkpoint is the only surface row of the group: it replaces the
		// shadowed span by reference and rewrites none of it.
		if len(s.sum.Shadowed) == 0 {
			s.t.Fatal("the compaction summary shadows no node")
		}
		for _, sh := range s.sum.Shadowed {
			if sh > last {
				s.t.Errorf("shadowed node %d is not a pre-compaction row", sh)
			}
		}
		if !slices.Equal(req.Span, s.sum.Shadowed) {
			s.t.Errorf("the summary shadows %v, the request summarised %v", s.sum.Shadowed, req.Span)
		}
		sh := s.sum.Shadowed
		if cp.Op != event.OpReplace || cp.Start != sh[0] || cp.End != sh[len(sh)-1] || !slices.Equal(cp.Sources, sh) {
			s.t.Errorf("checkpoint row %d is op %d over [%d,%d] from %v, want a replace of the shadowed %v", cp.Seq, cp.Op, cp.Start, cp.End, cp.Sources, sh)
		}
		if p := cmcMust(event.UserMessage.Decode(cp)); !compact.IsCheckpoint(p.Message) || p.Message.ID() != id+"-checkpoint" {
			s.t.Errorf("row %d is not the checkpoint of %s", cp.Seq, id)
		}

		// Outside the bracket only the next turn's own appends remain: no
		// compaction row, no replace and no reference to a pre-compaction row.
		for _, rec := range append(slices.Clone(added[:first]), added[end+1:]...) {
			if strings.HasPrefix(rec.Type, "compaction/") {
				s.t.Errorf("compaction row %d (%s) outside the compaction group:\n%s", rec.Seq, rec.Type, listing)
			}
			if rec.Op == event.OpReplace {
				s.t.Errorf("turn row %d (%s) replaces [%d,%d]:\n%s", rec.Seq, rec.Type, rec.Start, rec.End, listing)
			}
			for _, src := range rec.Sources {
				if src <= last {
					s.t.Errorf("turn row %d (%s) derives from pre-compaction row %d:\n%s", rec.Seq, rec.Type, src, listing)
				}
			}
		}
	})
}

func cmcListing(rs []event.Record) string {
	var b strings.Builder
	for _, r := range rs {
		fmt.Fprintf(&b, "  %d %s op=%d [%d,%d] sources=%v\n", r.Seq, r.Type, r.Op, r.Start, r.End, r.Sources)
	}
	return b.String()
}

func (s *cmcState) reopenedView() (visible []event.Seq, logged map[event.Seq]bool) {
	rs, release, err := session.NewService(cordis.New(), s.st, session.Config{}).OpenRead(cmcBG, cmcSessID)
	if err != nil {
		s.t.Fatalf("open the reopened session: %v", err)
	}
	defer release()
	visible = rs.History().Seqs()
	logged = map[event.Seq]bool{}
	for _, e := range cmcMust(rs.Read(cmcBG, 0, 0)) {
		logged[e.Seq()] = true
	}
	return visible, logged
}

func (s *cmcState) surfaceHidesShadowed() error {
	return s.guard(func() {
		visible, _ := s.reopenedView()
		for _, sh := range s.sum.Shadowed {
			if slices.Contains(visible, sh) {
				s.t.Errorf("shadowed node %d is still on the surface", sh)
			}
		}
	})
}

func (s *cmcState) fullLogKeepsShadowed() error {
	return s.guard(func() {
		_, logged := s.reopenedView()
		for _, sh := range s.sum.Shadowed {
			if !logged[sh] {
				s.t.Errorf("shadowed node %d left the full log", sh)
			}
		}
	})
}

func (s *cmcState) requestEqualsGolden(rel string) error {
	return s.guard(func() {
		sent := s.rig.sent.requests()
		if len(sent) != 2 {
			s.t.Fatalf("%d step requests, want 2", len(sent))
		}
		got := sent[len(sent)-1].Canonical()
		if !compact.IsCheckpoint(cmcMust(sent[len(sent)-1].Messages())[0]) {
			s.t.Error("the request after compaction does not open with the checkpoint")
		}
		want, err := os.ReadFile(filepath.Join(cmcGoldenDir, filepath.FromSlash(rel)))
		if err != nil {
			s.t.Fatalf("read the committed golden: %v", err)
		}
		if got != string(want) {
			s.t.Fatalf("the request after compaction differs from %s\n%s", rel, golden.Diff(string(want), got))
		}
	})
}

func (s *cmcState) twoMoreTurns() error {
	return s.guard(func() {
		s.rig.turn("next")
		s.rig.turn("again")
	})
}

func (s *cmcState) exactlyOneCompactionCall() error {
	return s.guard(func() {
		for _, typ := range cmcCompactionTypes {
			if n := s.rig.count(typ); n != 1 {
				s.t.Errorf("%d %s, want exactly 1", n, typ)
			}
		}
		if n := len(s.rig.sent.requests()); n != 3 {
			s.t.Errorf("%d step requests, want 3 (the summary is the only extra model call)", n)
		}
	})
}

func (s *cmcState) secondTurnWithoutAnother() error {
	return s.guard(func() {
		sent := s.rig.sent.requests()
		if len(sent) != 3 {
			s.t.Fatalf("%d step requests, want 3", len(sent))
		}
		for i, req := range sent[1:] {
			msgs := cmcMust(req.Messages())
			if !compact.IsCheckpoint(msgs[0]) {
				s.t.Errorf("turn %d: first message is not the checkpoint", i+2)
			}
			if strings.Contains(req.Canonical(), cmcBigAnswer) {
				s.t.Errorf("turn %d: the summarised answer is still sent", i+2)
			}
		}
	})
}

func (s *cmcState) sessionsOfPrincipals(a, b string) error {
	return s.guard(func() {
		s.fake = &cmcQueryFake{owner: map[session.ID]string{}, sessions: map[session.ID]sessionref.Captured{}}
		for _, p := range []string{a, b} {
			id := cmcSessionOf(p)
			s.fake.owner[id] = p
			s.fake.sessions[id] = sessionref.Captured{ID: id, Title: p + "'s session", Through: 3, Messages: []vocab.Message{
				cmcUserMsg(p+"1", p, cmcSecretOf(p)),
			}}
		}
	})
}

func (s *cmcState) mention(by, owner string) (request.Output, error) {
	c := sessionref.Contributor{Config: sessionref.Default(), Source: s.fake}
	in := request.Input{Claimed: []vocab.Message{
		cmcUserMsg("m1", by, "compare with dsh-session:"+string(cmcSessionOf(owner))+" please"),
	}}
	return c.Contribute(cmcBG, in)
}

func (s *cmcState) principalMentions(by, owner string) error {
	return s.guard(func() {
		s.mres.out, s.mres.err = s.mention(by, owner)
	})
}

func (s *cmcState) resolutionFails(code string) error {
	return s.guard(func() {
		if !strings.HasSuffix(string(sessionref.CodeNotVisible), "/"+code) {
			s.t.Fatalf("the feature expects %q, the impl refuses with %s", code, sessionref.CodeNotVisible)
		}
		if !herr.Has(s.mres.err, sessionref.CodeNotVisible) {
			s.t.Fatalf("err = %v, want %s", s.mres.err, sessionref.CodeNotVisible)
		}
		if !(sessionref.Contributor{}).Required() {
			s.t.Fatal("the contributor is optional, so a refusal would not reject the step")
		}
	})
}

func (s *cmcState) nothingOfEntersRequest(owner string) error {
	return s.guard(func() {
		out := s.mres.out
		if len(out.Messages) != 0 || len(out.After) != 0 || len(out.Reword) != 0 {
			s.t.Fatalf("a refused mention returned output %+v", out)
		}
		if slices.Contains(s.fake.reads, cmcSessionOf(owner)) {
			s.t.Fatalf("%s's session was read: %v", owner, s.fake.reads)
		}
		if strings.Contains(s.mres.err.Error(), cmcSecretOf(owner)) {
			s.t.Fatalf("the refusal carries %s's content", owner)
		}
	})
}

func (s *cmcState) ownMentionResolves(p string) error {
	return s.guard(func() {
		out, err := s.mention(p, p)
		if err != nil {
			s.t.Fatalf("%s mentioning its own session: %v", p, err)
		}
		if !slices.Contains(s.fake.reads, cmcSessionOf(p)) {
			s.t.Fatalf("%s's own session was not captured", p)
		}
		enc := string(cmcMust(json.Marshal(out)))
		if !strings.Contains(enc, cmcSecretOf(p)) {
			s.t.Fatalf("%s's own session content did not enter the request: %s", p, enc)
		}
	})
}

func InitializeScenario_core_session_and_context_parity_clock_mentions_compaction_and_pruning(ctx *godog.ScenarioContext) {
	s := &cmcState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if cmcOuterT == nil {
			return c, errors.New("the suite must run from TestE2E_core_session_and_context_parity_clock_mentions_compaction_and_pruning")
		}
		*s = cmcState{t: &cmcTB{TB: cmcOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, stepErr error) (context.Context, error) {
		if s.rig != nil {
			s.rig.close()
		}
		cerr := s.closeStore()
		s.t.close()
		if stepErr != nil {
			return c, nil
		}
		if err := s.t.err(); err != nil {
			return c, err
		}
		return c, cerr
	})

	ctx.Step(`^a recorded session on a temp home SQLite store over a fake window of 8000 tokens$`, s.recordedSQLiteSession)
	ctx.Step(`^a scripted session over a fake window of 8000 tokens$`, s.scriptedSession)
	ctx.Step(`^the session holds a first turn of 7600 tokens$`, s.firstTurnAt7600)
	ctx.Step(`^the stored event rows are dumped$`, s.rowsDumped)
	ctx.Step(`^compaction runs on the next turn$`, s.compactionRunsOnNextTurn)
	ctx.Step(`^the store is closed and reopened$`, s.storeClosedAndReopened)
	ctx.Step(`^every pre-compaction row is present byte-identical$`, s.preRowsByteIdentical)
	ctx.Step(`^only new compaction group rows were added$`, s.onlyCompactionGroupAdded)
	ctx.Step(`^the surface view hides the shadowed nodes$`, s.surfaceHidesShadowed)
	ctx.Step(`^the full log view keeps the shadowed nodes$`, s.fullLogKeepsShadowed)
	ctx.Step(`^the request built after compaction equals the committed golden "([^"]+)"$`, s.requestEqualsGolden)
	ctx.Step(`^two more turns run$`, s.twoMoreTurns)
	ctx.Step(`^exactly one compaction model call occurred$`, s.exactlyOneCompactionCall)
	ctx.Step(`^the second turn proceeded on the checkpoint without another compaction$`, s.secondTurnWithoutAnother)
	ctx.Step(`^sessions of principals "([^"]+)" and "([^"]+)" in a query fake$`, s.sessionsOfPrincipals)
	ctx.Step(`^"([^"]+)" mentions the session of "([^"]+)"$`, s.principalMentions)
	ctx.Step(`^resolution fails with "([^"]+)"$`, s.resolutionFails)
	ctx.Step(`^nothing of "([^"]+)"'s content enters the request$`, s.nothingOfEntersRequest)
	ctx.Step(`^"([^"]+)" mentioning its own session resolves into the request$`, s.ownMentionResolves)
}

func TestE2E_core_session_and_context_parity_clock_mentions_compaction_and_pruning(t *testing.T) {
	cmcOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_core_session_and_context_parity_clock_mentions_compaction_and_pruning,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"core_session_and_context_parity_clock_mentions_compaction_and_pruning.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
