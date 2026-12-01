//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/logonlyrole"
)

// mpfOuterT is the test running the suite; scenario-scoped TBs wrap it.
var mpfOuterT *testing.T

var mpfBG = context.Background()

// ---------------------------------------------------------------------------
// Scenario-scoped testing.TB: the testkit helpers (launcher, temphome) take a
// testing.TB and register cleanups; this TB runs them when the scenario ends
// and turns a Fatal into the failing step's error.
// ---------------------------------------------------------------------------

type mpfFatal struct{}

type mpfTB struct {
	testing.TB

	mu       sync.Mutex
	cleanups []func()
	errs     []string
}

func (t *mpfTB) Helper() {}

func (t *mpfTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

func (t *mpfTB) TempDir() string {
	dir, err := os.MkdirTemp("", "mpf-e2e-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func (t *mpfTB) Error(args ...any)            { t.record(fmt.Sprint(args...)) }
func (t *mpfTB) Errorf(f string, args ...any) { t.record(fmt.Sprintf(f, args...)) }
func (t *mpfTB) Fail()                        { t.record("failed") }
func (t *mpfTB) FailNow()                     { t.record("failed"); panic(mpfFatal{}) }
func (t *mpfTB) Fatal(args ...any)            { t.record(fmt.Sprint(args...)); panic(mpfFatal{}) }
func (t *mpfTB) Fatalf(f string, args ...any) { t.record(fmt.Sprintf(f, args...)); panic(mpfFatal{}) }
func (t *mpfTB) Skip(args ...any)             { t.Fatal("skip is not allowed in a required scenario") }
func (t *mpfTB) Skipf(f string, args ...any)  { t.Fatal("skip is not allowed in a required scenario") }
func (t *mpfTB) SkipNow()                     { t.Fatal("skip is not allowed in a required scenario") }
func (t *mpfTB) Skipped() bool                { return false }
func (t *mpfTB) Setenv(k, v string)           { t.Fatal("Setenv is not allowed in a godog scenario") }
func (t *mpfTB) Failed() bool                 { t.mu.Lock(); defer t.mu.Unlock(); return len(t.errs) > 0 }
func (t *mpfTB) record(msg string)            { t.mu.Lock(); defer t.mu.Unlock(); t.errs = append(t.errs, msg) }

func (t *mpfTB) err() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(t.errs, "; "))
}

func (t *mpfTB) close() {
	t.mu.Lock()
	cs := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(cs) - 1; i >= 0; i-- {
		cs[i]()
	}
}

// mpfMust panics with err; guard turns the panic into the step's error.
func mpfMust[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

type mpfState struct {
	t *mpfTB

	// Fork scenario.
	dbPath      string
	st          *sqlite.Store
	root        *cordis.Context
	svc         session.Service
	parentRows  []event.Record
	child       session.Handle
	childHeader session.Header
	forkRep     session.ForkReport
	childRows   []event.Record

	// Log-only scenario.
	dsh    string
	shared *launcher.Shared
	holder *launcher.Host
	sub    *launcher.Host

	// Projection scenario.
	fake        *mpfWriteCounter
	v1a, v1b    string
	v2          string
	projections []string
}

func (s *mpfState) guard(f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			switch x := r.(type) {
			case mpfFatal:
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
	return f()
}

func (s *mpfState) closeDB() error {
	if s.st == nil {
		return nil
	}
	err := s.st.Close(mpfBG)
	s.st = nil
	return err
}

// ---------------------------------------------------------------------------
// Scenario: Fork keeps the parent prefix byte-identical
// ---------------------------------------------------------------------------

func mpfMsg(id string, role vocab.Role, blocks ...vocab.Block) vocab.Message {
	return mpfMust(vocab.RestoreMessage(id, role, nil, blocks...))
}

// mpfFortyEvents is the impl's 40-event fixture: a header, three request
// contexts and six closed turns of six events each. Seq 16 (event 17) is
// turn 3's turn/start, so a cut there leaves that turn open.
func mpfFortyEvents() []event.Draft {
	ctxd := func(v string) event.Draft {
		return mpfMust(event.RequestContext.Draft(event.RequestContextPayload{Key: "k", Value: v}))
	}
	ds := []event.Draft{
		mpfMust(event.RequestHeader.Draft(event.RequestHeaderPayload{Route: vocab.RouteID("vendor/model-a")})),
		ctxd("a"), ctxd("b"), ctxd("c"),
	}
	for n := 1; n <= 6; n++ {
		ds = append(ds,
			mpfMust(event.TurnStartType.Draft(event.TurnStart{Turn: n})),
			mpfMust(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: mpfMsg(fmt.Sprintf("u%d", n), vocab.RoleUser, vocab.TextBlock(fmt.Sprintf("prompt %d", n)))})),
			mpfMust(event.StepStartType.Draft(event.StepStart{Turn: n, Step: 1})),
			mpfMust(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: mpfMsg(fmt.Sprintf("a%d", n), vocab.RoleAssistant, vocab.TextBlock(fmt.Sprintf("answer %d", n)))})),
			mpfMust(event.StepEndType.Draft(event.StepEnd{Turn: n, Step: 1})),
			mpfMust(event.TurnEndType.Draft(event.TurnEnd{Turn: n, Reason: event.Reason{Kind: event.ReasonCompleted}})),
		)
	}
	return ds
}

func (s *mpfState) rows(id string) ([]event.Record, error) {
	r, err := s.st.OpenRead(mpfBG, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close(mpfBG) }()
	return r.Read(mpfBG, 0, 1000, store.ReadOptions{WithAux: true})
}

func (s *mpfState) aTempHomeWithSQLite() error {
	return s.guard(func() error {
		s.dbPath = filepath.Join(s.t.TempDir(), "sessions.db")
		st, err := sqlite.Open(mpfBG, s.dbPath)
		if err != nil {
			return err
		}
		s.st = st
		s.root = cordis.New()
		s.root.Loggers().ClearExporters()
		s.t.Cleanup(s.root.Dispose)
		s.svc = session.NewService(s.root, s.st, session.Config{})
		return nil
	})
}

func (s *mpfState) aRecordedSessionClosed(n int, id string) error {
	return s.guard(func() error {
		ds := mpfFortyEvents()
		if len(ds) != n {
			return fmt.Errorf("the fixture has %d events, want %d", len(ds), n)
		}
		h, err := s.svc.Create(mpfBG, nil, session.CreateOptions{Header: session.Header{ID: id}})
		if err != nil {
			return err
		}
		if _, err := h.AppendGroup(mpfBG, ds); err != nil {
			return err
		}
		if _, err := h.Flush(mpfBG); err != nil {
			return err
		}
		if err := h.Close(mpfBG); err != nil {
			return err
		}
		rows, err := s.rows(id)
		if err != nil {
			return err
		}
		if len(rows) != n {
			return fmt.Errorf("%q has %d stored rows, want %d", id, len(rows), n)
		}
		s.parentRows = rows
		return nil
	})
}

func (s *mpfState) forkedAtEventInto(src string, ev int, child string) error {
	return s.guard(func() error {
		h, rep, err := s.svc.Fork(mpfBG, nil, session.ForkOptions{Source: session.ID(src), Through: event.Seq(ev - 1), Header: session.Header{ID: child}})
		if err != nil {
			return fmt.Errorf("fork %s at event %d: %w", src, ev, err)
		}
		s.child, s.forkRep, s.childHeader = h, rep, h.Header()
		return nil
	})
}

func (s *mpfState) childAppendsAndCloses() error {
	return s.guard(func() error {
		ds := []event.Draft{
			mpfMust(event.TurnStartType.Draft(event.TurnStart{Turn: 9})),
			mpfMust(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: mpfMsg("u9", vocab.RoleUser, vocab.TextBlock("child only"))})),
			mpfMust(event.TurnEndType.Draft(event.TurnEnd{Turn: 9, Reason: event.Reason{Kind: event.ReasonCompleted}})),
		}
		if _, err := s.child.AppendGroup(mpfBG, ds); err != nil {
			return err
		}
		if err := s.child.Close(mpfBG); err != nil {
			return err
		}
		rows, err := s.rows(string(s.child.ID()))
		if err != nil {
			return err
		}
		s.childRows = rows
		return nil
	})
}

func mpfSameBytes(a, b event.Record) error {
	ja, err := json.Marshal(a)
	if err != nil {
		return err
	}
	jb, err := json.Marshal(b)
	if err != nil {
		return err
	}
	if !a.Equal(b) || string(ja) != string(jb) {
		return fmt.Errorf("\n%s\n%s", ja, jb)
	}
	return nil
}

func (s *mpfState) childPrefixByteIdentical(n int) error {
	if len(s.childRows) < n || len(s.parentRows) < n {
		return fmt.Errorf("the child has %d rows and the parent %d, want at least %d each", len(s.childRows), len(s.parentRows), n)
	}
	for i := range n {
		if err := mpfSameBytes(s.childRows[i], s.parentRows[i]); err != nil {
			return fmt.Errorf("child row %d differs from the parent's: %w", i, err)
		}
	}
	if len(s.childRows) == n {
		return errors.New("the child holds only the inherited prefix; its own events are missing")
	}
	return nil
}

func mpfHeaderNames(src string, ev int, forkSource string, through event.Seq, inherited int) error {
	if forkSource != src || through != event.Seq(ev-1) || inherited != ev {
		return fmt.Errorf("the header names source %q through seq %d inheriting %d, want %q through seq %d (event %d) inheriting %d",
			forkSource, through, inherited, src, ev-1, ev, ev)
	}
	return nil
}

func (s *mpfState) childHeaderNames(src string, ev int) error {
	h := s.childHeader
	if h.Creator != "" || h.Origin != "" {
		return fmt.Errorf("a fork is not a delegation, yet the child header is %+v", h)
	}
	return mpfHeaderNames(src, ev, h.ForkSource, h.ForkThrough, h.InheritedCount)
}

func (s *mpfState) childTailClosesTurn(turn int) error {
	return s.guard(func() error {
		if !s.forkRep.Was.IsOpen() {
			return errors.New("the cut fell inside an open turn, but the fork report has nothing open")
		}
		inherited := s.childHeader.InheritedCount
		tail := s.childRows[inherited:]
		if tail[0].Type != event.EndSeed.Name() {
			return fmt.Errorf("the child's first own event is %s, want the end seed", tail[0].Type)
		}
		seed, err := event.EndSeed.Decode(tail[0])
		if err != nil {
			return err
		}
		if seed.Cause != string(surface.CauseForked) {
			return fmt.Errorf("the end seed cause is %q, want %q", seed.Cause, surface.CauseForked)
		}
		for _, r := range tail[1:] {
			if r.Type != event.TurnEndType.Name() {
				continue
			}
			end, err := event.TurnEndType.Decode(r)
			if err != nil {
				return err
			}
			if end.Turn != turn || end.Reason.Cause != string(surface.CauseForked) {
				return fmt.Errorf("the first turn closer in the child is %+v, want turn %d closed as forked", end, turn)
			}
			return nil
		}
		return fmt.Errorf("the child's own events never close turn %d", turn)
	})
}

func (s *mpfState) dbClosedAndReopened() error {
	return s.guard(func() error {
		if err := s.closeDB(); err != nil {
			return err
		}
		st, err := sqlite.Open(mpfBG, s.dbPath)
		if err != nil {
			return err
		}
		s.st = st
		return nil
	})
}

func (s *mpfState) parentRowsUnchanged(n int) error {
	after, err := s.rows("parent")
	if err != nil {
		return err
	}
	if len(after) != n || len(s.parentRows) != n {
		return fmt.Errorf("the parent has %d rows after reopen (%d before), want %d", len(after), len(s.parentRows), n)
	}
	for i := range after {
		if err := mpfSameBytes(after[i], s.parentRows[i]); err != nil {
			return fmt.Errorf("parent row %d changed after the fork: %w", i, err)
		}
	}
	child, err := s.rows(string(s.child.ID()))
	if err != nil {
		return err
	}
	if len(child) != len(s.childRows) {
		return fmt.Errorf("the child has %d rows after reopen, want %d", len(child), len(s.childRows))
	}
	return nil
}

func (s *mpfState) storedChildHeaderNames(src string, ev int) error {
	sum, err := s.st.Stat(mpfBG, string(s.child.ID()))
	if err != nil {
		return err
	}
	return mpfHeaderNames(src, ev, sum.Header.ForkSource, event.Seq(sum.Header.ForkThrough), sum.Header.InheritedCount)
}

// ---------------------------------------------------------------------------
// Scenario: Log-only change applied exactly once across processes
// ---------------------------------------------------------------------------

func (s *mpfState) testhookDshAndSharedHome() error {
	return s.guard(func() error {
		mod, err := dshbin.ModuleDir()
		if err != nil {
			return err
		}
		tags := []string{"testhook"}
		s.dsh = launcher.Build(s.t, mod, dshbin.DshPackage, tags...)
		if err := dshbin.Verify(s.dsh, tags); err != nil {
			return err
		}
		logonlyrole.Feedback()
		s.shared = launcher.SharedHome(s.t)
		return nil
	})
}

func (s *mpfState) program(role string) launcher.Program {
	return launcher.Program{Argv: []string{s.dsh, logonlyrole.Mode, role}}
}

func mpfWaitFor(h *launcher.Host, line string) error {
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for deadline := time.Now().Add(60 * time.Second); !strings.Contains(h.Stdout.String(), line+"\n"); <-tick.C {
		if time.Now().After(deadline) || h.Await(0) {
			return fmt.Errorf("no %q: stdout %q, stderr %q", line, h.Stdout.String(), h.Stderr.String())
		}
	}
	return nil
}

func (s *mpfState) processAHolds(id string) error {
	if id != logonlyrole.SessionID {
		return fmt.Errorf("the holder role holds %q, not %q", logonlyrole.SessionID, id)
	}
	return s.guard(func() error {
		s.holder = s.shared.Spawn(s.t, s.program("holder"))
		return mpfWaitFor(s.holder, "holding")
	})
}

func (s *mpfState) processBRecordsThree(a, b, c, id string) error {
	if id != logonlyrole.SessionID {
		return fmt.Errorf("the submitter records on %q, not %q", logonlyrole.SessionID, id)
	}
	return s.guard(func() error {
		s.sub = s.shared.Spawn(s.t, s.program("submitter"))
		if !s.sub.Await(60*time.Second) || s.sub.Process.ExitCode() != 0 {
			return fmt.Errorf("submitter: exit %d, stdout %q, stderr %q", s.sub.Process.ExitCode(), s.sub.Stdout.String(), s.sub.Stderr.String())
		}
		return nil
	})
}

func (s *mpfState) processBReportsQueued(a, b, c string) error {
	want := fmt.Sprintf("queued %s\nqueued %s\nqueued %s\n", a, b, c)
	if got := s.sub.Stdout.String(); !strings.Contains(got, want) {
		return fmt.Errorf("the submitter printed %q, want %q", got, want)
	}
	return nil
}

func (s *mpfState) processAKilledMidApply() error {
	return s.guard(func() error {
		if err := mpfWaitFor(s.holder, "mid-apply"); err != nil {
			return err
		}
		return s.holder.Stop()
	})
}

func (s *mpfState) openSharedDB() error {
	if s.st != nil {
		return nil
	}
	st, err := sqlite.Open(mpfBG, s.shared.Home.DB())
	if err != nil {
		return err
	}
	s.st = st
	return nil
}

func (s *mpfState) requestStillPending(id string) error {
	if err := s.openSharedDB(); err != nil {
		return err
	}
	r, err := s.st.Request(mpfBG, id)
	if err != nil {
		return err
	}
	if r.State != store.RequestPending {
		return fmt.Errorf("request %s is %+v after the kill, want pending", id, r)
	}
	return nil
}

func (s *mpfState) processARestartedDrains() error {
	return s.guard(func() error {
		re := s.shared.Spawn(s.t, s.program("restart"))
		if !re.Await(60*time.Second) || re.Process.ExitCode() != 0 || !strings.Contains(re.Stdout.String(), "drained") {
			return fmt.Errorf("restart: exit %d, stdout %q, stderr %q", re.Process.ExitCode(), re.Stdout.String(), re.Stderr.String())
		}
		return nil
	})
}

func (s *mpfState) sessionLog(id string) ([]event.Record, error) {
	if err := s.openSharedDB(); err != nil {
		return nil, err
	}
	r, err := s.st.OpenRead(mpfBG, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close(mpfBG) }()
	return r.Read(mpfBG, 0, 1000, store.ReadOptions{})
}

func (s *mpfState) logHoldsChangesOnce(id string, a, b, c int) error {
	recs, err := s.sessionLog(id)
	if err != nil {
		return err
	}
	var got []int
	for _, r := range recs {
		if r.Type != logonlyrole.Feedback().Name() {
			continue
		}
		n, err := logonlyrole.Feedback().Decode(r)
		if err != nil {
			return err
		}
		got = append(got, n.N)
	}
	if fmt.Sprint(got) != fmt.Sprint([]int{a, b, c}) {
		return fmt.Errorf("the log of %s holds changes %v, want [%d %d %d] once each", id, got, a, b, c)
	}
	return nil
}

func (s *mpfState) tableShowsThreeApplied(id, a, b, c string) error {
	recs, err := s.sessionLog(id)
	if err != nil {
		return err
	}
	reqs, err := s.st.Requests(mpfBG, id, "")
	if err != nil {
		return err
	}
	want := []string{a, b, c}
	if len(reqs) != len(want) {
		return fmt.Errorf("the request table of %s holds %d rows, want %d: %+v", id, len(reqs), len(want), reqs)
	}
	for i, r := range reqs {
		if r.ID != want[i] || r.State != store.RequestApplied {
			return fmt.Errorf("row %d is %+v, want %s applied", i, r, want[i])
		}
		if int(r.Seq) >= len(recs) || recs[r.Seq].Type != logonlyrole.Feedback().Name() {
			return fmt.Errorf("row %s points at seq %d, which is not its change", r.ID, r.Seq)
		}
		n, err := logonlyrole.Feedback().Decode(recs[r.Seq])
		if err != nil || n.N != i+1 {
			return fmt.Errorf("row %s applied %+v (%v), want change %d", r.ID, n, err, i+1)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Projection is pure and versioned
// ---------------------------------------------------------------------------

// mpfWriteCounter is the store fake: a memstore whose every write is counted.
type mpfWriteCounter struct {
	store.Store
	writes int
}

func (w *mpfWriteCounter) Create(ctx context.Context, h store.Header, o store.CreateOptions) (store.Writer, error) {
	w.writes++
	return w.Store.Create(ctx, h, o)
}

func (w *mpfWriteCounter) OpenWrite(ctx context.Context, id string, o store.OpenOptions) (store.Writer, error) {
	w.writes++
	return w.Store.OpenWrite(ctx, id, o)
}

func (w *mpfWriteCounter) Delete(ctx context.Context, id string, o store.DeleteOptions) error {
	w.writes++
	return w.Store.Delete(ctx, id, o)
}

func (w *mpfWriteCounter) Flush(ctx context.Context) error {
	w.writes++
	return w.Store.Flush(ctx)
}

// mpfProjectionLog is the fixed event list the committed projection goldens
// fold (the impl's views.projectionLog): a header, a turn whose prompt and
// tool result carry images, and a second turn whose prompt carries one more.
func mpfProjectionLog() []event.Draft {
	png := vocab.ImageBlock("image/png", "att_0001")
	return []event.Draft{
		mpfMust(event.RequestHeader.Draft(event.RequestHeaderPayload{Route: "vendor/model-a"})),
		mpfMust(event.TurnStartType.Draft(event.TurnStart{Turn: 1})),
		mpfMust(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: mpfMsg("u1", vocab.RoleUser, vocab.TextBlock("What is on this screen?"), png)})),
		mpfMust(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1})),
		mpfMust(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: mpfMsg("a1", vocab.RoleAssistant, vocab.ToolUseBlock("c1", "screenshot", json.RawMessage(`{}`)))})),
		mpfMust(event.ToolCall.Draft(event.ToolCallPayload{CallID: "c1", Name: "screenshot", Arguments: `{}`})),
		mpfMust(event.ToolResult.Draft(event.Append(), event.ToolResultPayload{CallID: "c1", Message: mpfMsg("r1", vocab.RoleTool,
			vocab.ToolResultBlock("c1", false, vocab.TextPart("captured"), vocab.ImagePart("image/jpeg", "att_0002")))})),
		mpfMust(event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: 1})),
		mpfMust(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 2})),
		mpfMust(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: mpfMsg("a2", vocab.RoleAssistant, vocab.TextBlock("A terminal."))})),
		mpfMust(event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: 2})),
		mpfMust(event.TurnEndType.Draft(event.TurnEnd{Turn: 1, Reason: event.Reason{Kind: event.ReasonCompleted}})),
		mpfMust(event.TurnStartType.Draft(event.TurnStart{Turn: 2})),
		mpfMust(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: mpfMsg("u2", vocab.RoleUser, vocab.TextBlock("And this one?"), vocab.ImageBlock("image/webp", "att_0003"))})),
	}
}

func (s *mpfState) projectionListBehindFake() error {
	return s.guard(func() error {
		mem := memstore.New()
		w, err := mem.Create(mpfBG, store.Header{ID: "s"}, store.CreateOptions{})
		if err != nil {
			return err
		}
		var recs []store.Record
		for i, d := range mpfProjectionLog() {
			recs = append(recs, mpfMust(d.Stamp(event.Seq(i), int64(1000*(i+1)))))
		}
		if err := w.Append(mpfBG, store.Batch{First: 0, Records: recs}); err != nil {
			return err
		}
		if err := w.Close(mpfBG); err != nil {
			return err
		}
		s.fake = &mpfWriteCounter{Store: mem}
		return nil
	})
}

func (s *mpfState) project(name string, v int) (string, error) {
	r, err := s.fake.OpenRead(mpfBG, "s")
	if err != nil {
		return "", err
	}
	defer func() { _ = r.Close(mpfBG) }()
	read := func(ctx context.Context, from event.Offset, limit int) ([]event.Record, error) {
		return r.Read(ctx, from, limit, store.ReadOptions{WithAux: true})
	}
	n := len(mpfProjectionLog())
	p, err := views.MessageProjection(v)
	if err != nil {
		return "", err
	}
	if id := p.ID(); id.Name != name || id.Version != v {
		return "", fmt.Errorf("projection version %d is named %s", v, id)
	}
	out, err := views.Project(mpfBG, event.Default(), read, event.Seq(n-1), p)
	if err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b) + "\n", nil
}

func (s *mpfState) projectionRuns(name string, v1, v2 int) error {
	return s.guard(func() error {
		var err error
		if s.v1a, err = s.project(name, v1); err != nil {
			return err
		}
		if s.v1b, err = s.project(name, v1); err != nil {
			return err
		}
		s.v2, err = s.project(name, v2)
		return err
	})
}

// mpfGolden reads a golden committed with the views package, under its
// testdata directory, with line endings normalised.
func mpfGolden(rel string) (string, error) {
	mod, err := dshbin.ModuleDir()
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(mod, "internal", "session", "views", filepath.FromSlash(rel)))
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n"), nil
}

func (s *mpfState) bothV1EqualGolden(rel string) error {
	want, err := mpfGolden(rel)
	if err != nil {
		return err
	}
	if s.v1a != s.v1b {
		return fmt.Errorf("projection v1 is not pure: two runs differ\n%s\n%s", s.v1a, s.v1b)
	}
	if s.v1a != want {
		return fmt.Errorf("projection v1 differs from %s:\ngot\n%s\nwant\n%s", rel, s.v1a, want)
	}
	return nil
}

func (s *mpfState) v2EqualsGolden(rel string) error {
	want, err := mpfGolden(rel)
	if err != nil {
		return err
	}
	if s.v2 != want {
		return fmt.Errorf("projection v2 differs from %s:\ngot\n%s\nwant\n%s", rel, s.v2, want)
	}
	return nil
}

func (s *mpfState) v2ElidesImages(n int, kept string) error {
	if s.v2 == s.v1a {
		return errors.New("projection v2 equals v1")
	}
	if got := strings.Count(s.v2, "elided from context"); got != n {
		return fmt.Errorf("projection v2 elides %d images, want %d:\n%s", got, n, s.v2)
	}
	if !strings.Contains(s.v2, kept) || strings.Contains(s.v2, kept+" (") {
		return fmt.Errorf("projection v2 does not keep %s as an image:\n%s", kept, s.v2)
	}
	return nil
}

func (s *mpfState) noRunWrote() error {
	if s.fake.writes != 0 {
		return fmt.Errorf("the projections wrote to the store fake %d times", s.fake.writes)
	}
	return nil
}

func (s *mpfState) unknownVersionRefused() error {
	if _, err := views.MessageProjection(99); err == nil {
		return errors.New("projection version 99 was returned")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Registration
// ---------------------------------------------------------------------------

func InitializeScenario_core_session_and_context_parity_message_projections_fork_and_log_only_hand_off(ctx *godog.ScenarioContext) {
	s := &mpfState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if mpfOuterT == nil {
			return c, errors.New("the suite must run from TestE2E_core_session_and_context_parity_message_projections_fork_and_log_only_hand_off")
		}
		*s = mpfState{t: &mpfTB{TB: mpfOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, stepErr error) (context.Context, error) {
		if s.child != nil {
			_ = s.child.Close(mpfBG)
		}
		cerr := s.closeDB()
		s.t.close()
		if stepErr != nil {
			return c, nil
		}
		if err := s.t.err(); err != nil {
			return c, err
		}
		return c, cerr
	})

	ctx.Step(`^a temp home whose SQLite session database is opened in-process$`, s.aTempHomeWithSQLite)
	ctx.Step(`^a recorded (\d+)-event session "([^"]*)" closed on that home$`, s.aRecordedSessionClosed)
	ctx.Step(`^"([^"]*)" is forked at its event (\d+) into "([^"]*)"$`, s.forkedAtEventInto)
	ctx.Step(`^the child appends a turn of its own and is closed$`, s.childAppendsAndCloses)
	ctx.Step(`^the child's first (\d+) stored events equal the parent's byte for byte$`, s.childPrefixByteIdentical)
	ctx.Step(`^the child header names parent "([^"]*)" and event (\d+)$`, s.childHeaderNames)
	ctx.Step(`^the child's own events start with the fork end seed and close the open turn (\d+) as forked$`, s.childTailClosesTurn)
	ctx.Step(`^the session database is closed and reopened$`, s.dbClosedAndReopened)
	ctx.Step(`^the parent's (\d+) rows are unchanged$`, s.parentRowsUnchanged)
	ctx.Step(`^the stored child header still names parent "([^"]*)" and event (\d+)$`, s.storedChildHeaderNames)

	ctx.Step(`^a testhook build of dsh and a fresh shared temp home$`, s.testhookDshAndSharedHome)
	ctx.Step(`^dsh process A holds session "([^"]*)" on that home$`, s.processAHolds)
	ctx.Step(`^dsh process B records three log-only changes (\w+), (\w+) and (\w+) on session "([^"]*)"$`, s.processBRecordsThree)
	ctx.Step(`^process B reports (\w+), (\w+) and (\w+) queued in submission order$`, s.processBReportsQueued)
	ctx.Step(`^process A is killed in the middle of applying a change$`, s.processAKilledMidApply)
	ctx.Step(`^request "([^"]*)" is still pending after the kill$`, s.requestStillPending)
	ctx.Step(`^process A is restarted on the same home and drains the pending requests$`, s.processARestartedDrains)
	ctx.Step(`^the log of session "([^"]*)" contains changes (\d+), (\d+) and (\d+) exactly once each in submission order$`, s.logHoldsChangesOnce)
	ctx.Step(`^the request table of session "([^"]*)" shows three applied rows (\w+), (\w+) and (\w+) each pointing at its change$`, s.tableShowsThreeApplied)

	ctx.Step(`^the fixed projection event list stored behind a write-counting store fake$`, s.projectionListBehindFake)
	ctx.Step(`^projection "([^"]*)" version (\d+) runs twice and version (\d+) runs once$`, s.projectionRuns)
	ctx.Step(`^both version 1 outputs equal the committed golden "([^"]*)"$`, s.bothV1EqualGolden)
	ctx.Step(`^the version 2 output equals the committed golden "([^"]*)"$`, s.v2EqualsGolden)
	ctx.Step(`^the version 2 output elides the (\d+) images before the last prompt and keeps "([^"]*)"$`, s.v2ElidesImages)
	ctx.Step(`^no projection run wrote to the store fake$`, s.noRunWrote)
	ctx.Step(`^an unknown projection version is refused$`, s.unknownVersionRefused)
}

func TestE2E_core_session_and_context_parity_message_projections_fork_and_log_only_hand_off(t *testing.T) {
	mpfOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_core_session_and_context_parity_message_projections_fork_and_log_only_hand_off,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"core_session_and_context_parity_message_projections_fork_and_log_only_hand_off.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}
