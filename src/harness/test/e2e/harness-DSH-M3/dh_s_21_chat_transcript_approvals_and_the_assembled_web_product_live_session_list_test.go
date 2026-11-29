//go:build e2e

package e2e

// Step definitions of
// dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_live_session_list.feature:
// C82, ui/nav -- the live session list (Stage 4.9; TC-13a, TC-13s, TC-08g).
// Proofs: in-process (nav.StatusOf and the rendered #nav-list rows),
// service:sqlite-embedded (a real SQLite storage.db in a testkit/temphome home
// holding a real session log and the ui.reading kv namespace, closed and
// reopened), and the committed golden internal/ui/nav/testdata/list.golden.
// Nothing is skipped.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav/reading"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// lslOuterT is the suite's *testing.T: temphome and t.TempDir need a
// testing.TB, which godog's step context does not provide.
var lslOuterT *testing.T

// lslOwner is the owner's reading-record key.
var lslOwner = reading.Principal(access.KindOwner, "")

// lslList is an in-memory session list whose facts a step changes.
type lslList struct {
	mu      sync.Mutex
	listing query.Listing
	running map[session.ID]bool
	pending []session.ID
}

func (l *lslList) ListByProject(context.Context, query.ListOptions) (query.Listing, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.listing, nil
}

func (l *lslList) isRunning(sid session.ID) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.running[sid]
}

func (l *lslList) pendingAll() []session.ID {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]session.ID(nil), l.pending...)
}

// lslReads are in-memory reading records with reading.Store's semantics.
type lslReads struct {
	mu  sync.Mutex
	seq map[string]event.Seq
}

func (r *lslReads) Unread(who string, sid session.ID, head event.Seq) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.seq[who+"\n"+string(sid)]
	return head > 0 && (!ok || head-1 > s)
}

func (r *lslReads) Opened(_ context.Context, who string, sid session.ID, seq event.Seq) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq[who+"\n"+string(sid)] = seq
	return nil
}

func (r *lslReads) Subscribe(func()) func() { return func() {} }

func lslEntry(id, ws, preview string, events event.Seq) query.Entry {
	return query.Entry{ID: session.ID(id), Workspace: ws, Events: events, Summary: views.ListSummary{Preview: preview}}
}

type lslState struct {
	ctx context.Context
	t   *testing.T

	// Status precedence.
	sid    session.ID
	facts  nav.Facts
	list   *lslList
	reads  nav.Reads
	status nav.Status

	// Reading records persist.
	layout home.Layout
	st     *sqlite.Store
	q      *query.Service
	rs     *reading.Store
	h      session.Handle

	// List markup pinned.
	markup string

	closers []func()
}

// newNav is the list over the scenario's lister and reads, request ids
// numbered from 1 as the golden records them.
func (s *lslState) newNav(lister nav.Lister, reads nav.Reads, running func(session.ID) bool, pending func() []session.ID) *nav.Nav {
	var mu sync.Mutex
	n := 0
	return nav.New(nav.Deps{
		Sessions:  func() (nav.Lister, bool) { return lister, lister != nil },
		Access:    func() (access.Service, bool) { return access.NewService(nil), true },
		Running:   running,
		Pending:   pending,
		Reads:     reads,
		RequestID: func() string { mu.Lock(); defer mu.Unlock(); n++; return fmt.Sprintf("req-%d", n) },
	})
}

func (s *lslState) render(n *nav.Nav, lang string, sc shell.Scope, token string) (string, error) {
	h, err := n.Render(s.ctx, ui.Req{Lang: lang, Principal: ui.Principal{Kind: access.KindOwner}, FormToken: token}, sc, ui.SafeHTML{})
	if err != nil {
		return "", err
	}
	out := string(h.HTML())
	if err := kit.Lint(out); err != nil {
		return "", fmt.Errorf("%s markup fails the kit lint: %w", lang, err)
	}
	return out, nil
}

// --- Status precedence (TC-13a) ---

func (s *lslState) runningPendingUnread(sid string) error {
	s.sid = session.ID(sid)
	s.facts = nav.Facts{Pending: true, Running: true, Unread: true}
	s.list = &lslList{
		listing: query.Listing{Groups: []query.Group{{
			Workspace: workspace.Workspace{ID: "w1", Path: "/src/alpha", Title: "alpha"},
			Sessions:  []query.Entry{lslEntry(sid, "w1", "fix the build", 5)},
		}}},
		running: map[session.ID]bool{s.sid: true},
		pending: []session.ID{s.sid},
	}
	// Never opened: its five records are unread.
	s.reads = &lslReads{seq: map[string]event.Seq{}}
	return nil
}

func (s *lslState) computeStatus() error {
	s.status = nav.StatusOf(s.facts)
	return nil
}

func (s *lslState) readsStatus(want string) error {
	if string(s.status) != want {
		return fmt.Errorf("StatusOf(%+v) = %q, want %q", s.facts, s.status, want)
	}
	return nil
}

func (s *lslState) approvalAnswered() error {
	s.facts.Pending = false
	s.list.mu.Lock()
	s.list.pending = nil
	s.list.mu.Unlock()
	return nil
}

func (s *lslState) turnEnds() error {
	s.facts.Running = false
	s.list.mu.Lock()
	delete(s.list.running, s.sid)
	s.list.mu.Unlock()
	return nil
}

// rowStatus is the data-status of sid's row in markup, "" when it has none.
func lslRowStatus(markup string, sid session.ID) (string, error) {
	re := regexp.MustCompile(`<li class="k-row nav-row" id="sess-` + regexp.QuoteMeta(string(sid)) + `"(?: data-status="([a-z]*)")?`)
	m := re.FindStringSubmatch(markup)
	if m == nil {
		return "", fmt.Errorf("no row for session %s in #nav-list:\n%s", sid, markup)
	}
	return m[1], nil
}

func (s *lslState) drawnList() (string, error) {
	if s.st != nil {
		q := s.q
		return s.render(s.newNav(q, s.rs, nil, nil), "en", shell.Scope{}, "")
	}
	if s.list == nil {
		return "", errors.New("no session list in this scenario")
	}
	return s.render(s.newNav(s.list, s.reads, s.list.isRunning, s.list.pendingAll), "en", shell.Scope{}, "")
}

func (s *lslState) rowDrawnWith(id, want string) error {
	if id != "#nav-list" {
		return fmt.Errorf("unknown element %q", id)
	}
	markup, err := s.drawnList()
	if err != nil {
		return err
	}
	if !strings.HasPrefix(markup, `<div class="nav-list" id="nav-list"`) {
		return fmt.Errorf("the list is not #nav-list:\n%s", markup)
	}
	got, err := lslRowStatus(markup, s.sid)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("session %s's row has data-status %q, want %q:\n%s", s.sid, got, want, markup)
	}
	return nil
}

func (s *lslState) rowDrawnWithNoStatus(id string) error { return s.rowDrawnWith(id, "") }

// --- Reading records persist (TC-13s) ---

func (s *lslState) open() error {
	if s.layout == (home.Layout{}) {
		s.layout = temphome.New(s.t)
	}
	st, err := sqlite.OpenHome(s.ctx, s.layout)
	if err != nil {
		return fmt.Errorf("open storage.db: %w", err)
	}
	s.closers = append(s.closers, func() { _ = st.Close(s.ctx) })
	rs, err := reading.Open(s.ctx, st)
	if err != nil {
		return fmt.Errorf("open the reading records: %w", err)
	}
	s.st, s.q, s.rs = st, query.New(st), rs
	return nil
}

func (s *lslState) attach(sid session.ID) error {
	r := cordis.New()
	r.Loggers().ClearExporters()
	s.closers = append(s.closers, r.Dispose)
	svc := session.NewService(r, s.st, session.Config{})
	if s.h == nil {
		h, err := svc.Create(s.ctx, nil, session.CreateOptions{Header: session.Header{ID: string(sid), Cwd: s.t.TempDir()}})
		if err != nil {
			return fmt.Errorf("create session %s: %w", sid, err)
		}
		s.h = h
		return nil
	}
	h, _, err := svc.Open(s.ctx, nil, sid, session.OpenOptions{})
	if err != nil {
		return fmt.Errorf("reopen session %s: %w", sid, err)
	}
	s.h = h
	return nil
}

// head is sid's next seq as the session list reports it.
func (s *lslState) head(sid session.ID) (event.Seq, error) {
	l, err := s.q.ListByProject(s.ctx, query.ListOptions{IncludeBlank: true})
	if err != nil {
		return 0, err
	}
	for _, g := range l.Groups {
		for _, e := range g.Sessions {
			if e.ID == sid {
				return e.Events, nil
			}
		}
	}
	return 0, fmt.Errorf("session %s is not listed", sid)
}

// lastSeq is the seq of sid's last record on the log.
func (s *lslState) lastSeq(sid session.ID) (event.Seq, error) {
	obs, err := s.q.Observe(s.ctx, sid, query.Window{})
	if err != nil {
		return 0, err
	}
	if len(obs.Events) == 0 {
		return 0, fmt.Errorf("session %s has no records", sid)
	}
	return obs.Events[len(obs.Events)-1].Seq, nil
}

func (s *lslState) appendUser(n int) error {
	m, err := vocab.RestoreMessage(fmt.Sprintf("u%d", n), vocab.RoleUser, nil, vocab.TextBlock(fmt.Sprintf("message %d", n)))
	if err != nil {
		return err
	}
	d, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})
	if err != nil {
		return err
	}
	_, err = s.h.Append(s.ctx, d)
	return err
}

func (s *lslState) storeWithSessionAt(sid string, last int) error {
	s.sid = session.ID(sid)
	if err := s.open(); err != nil {
		return err
	}
	if err := s.attach(s.sid); err != nil {
		return err
	}
	for i := 0; ; i++ {
		got, err := s.lastSeq(s.sid)
		if err != nil && i > 0 {
			return err
		}
		if err == nil && int(got) == last {
			break
		}
		if err == nil && int(got) > last {
			return fmt.Errorf("session %s already holds seq %d past %d", sid, got, last)
		}
		if err := s.appendUser(i); err != nil {
			return fmt.Errorf("append to %s: %w", sid, err)
		}
	}
	head, err := s.head(s.sid)
	if err != nil {
		return err
	}
	if int(head) != last+1 {
		return fmt.Errorf("session %s's head is %d, want %d", sid, head, last+1)
	}
	return nil
}

func (s *lslState) ownerOpens(sid string, seq int) error {
	if s.rs == nil {
		return errors.New("no reading store is open")
	}
	return s.rs.Opened(s.ctx, lslOwner, session.ID(sid), event.Seq(seq))
}

func (s *lslState) isUnread(sid session.ID) (bool, error) {
	head, err := s.head(sid)
	if err != nil {
		return false, err
	}
	return s.rs.Unread(lslOwner, sid, head), nil
}

func (s *lslState) readsUnread(sid string) error {
	u, err := s.isUnread(session.ID(sid))
	if err != nil {
		return err
	}
	if !u {
		return fmt.Errorf("session %s does not read unread", sid)
	}
	return nil
}

func (s *lslState) readsRead(sid string) error {
	u, err := s.isUnread(session.ID(sid))
	if err != nil {
		return err
	}
	if u {
		return fmt.Errorf("session %s reads unread", sid)
	}
	return nil
}

func (s *lslState) closeAndReopen() error {
	if s.st == nil {
		return errors.New("no store is open")
	}
	if err := s.st.Close(s.ctx); err != nil {
		return fmt.Errorf("close storage.db: %w", err)
	}
	s.st, s.q, s.rs = nil, nil, nil
	if err := s.open(); err != nil {
		return err
	}
	return s.attach(s.sid)
}

func (s *lslState) gainsSeq(sid string, seq int) error {
	if err := s.appendUser(seq); err != nil {
		return err
	}
	got, err := s.lastSeq(session.ID(sid))
	if err != nil {
		return err
	}
	if int(got) != seq {
		return fmt.Errorf("session %s's last record is seq %d, want %d", sid, got, seq)
	}
	return nil
}

func (s *lslState) recordStillAt(sid string, seq int) error {
	r, ok := s.rs.Get(lslOwner, session.ID(sid))
	want := reading.Record{Principal: lslOwner, Session: session.ID(sid), Seq: event.Seq(seq)}
	if !ok || r != want {
		return fmt.Errorf("after reopen the reading record is %+v (found %v), want %+v", r, ok, want)
	}
	return nil
}

// --- List markup pinned (TC-08g) ---

// pinnedFixture is two workspaces with a pending, a running and an unread
// session in each, the unread ones never opened and the others read to their
// last record (internal/ui/nav TestListGolden's fixture).
func (s *lslState) pinnedFixture() error {
	s.list = &lslList{
		listing: query.Listing{Groups: []query.Group{
			{Workspace: workspace.Workspace{ID: "w1", Path: "/src/alpha", Title: "alpha"}, Sessions: []query.Entry{
				lslEntry("a1", "w1", "fix the <build>", 4), lslEntry("a2", "w1", "write docs", 6), lslEntry("a3", "w1", "", 2)}},
			{Workspace: workspace.Workspace{ID: "w2", Path: "/src/beta"}, Sessions: []query.Entry{
				lslEntry("b1", "w2", "review & merge", 3), lslEntry("b2", "w2", "整理日志", 8), lslEntry("b3", "w2", "ship it", 5)}},
		}},
		running: map[session.ID]bool{"a1": true, "a2": true, "b2": true},
		pending: []session.ID{"a1", "b1"},
	}
	r := &lslReads{seq: map[string]event.Seq{}}
	for sid, head := range map[session.ID]event.Seq{"a1": 4, "a2": 6, "b1": 3, "b2": 8} {
		_ = r.Opened(s.ctx, lslOwner, sid, head-1)
	}
	s.reads = r
	return nil
}

func (s *lslState) rendersIn(id, lang1, lang2 string) error {
	if id != "#nav" {
		return fmt.Errorf("unknown element %q", id)
	}
	n := s.newNav(s.list, s.reads, s.list.isRunning, s.list.pendingAll)
	var b strings.Builder
	for _, lang := range []string{lang1, lang2} {
		h, err := s.render(n, lang, shell.Scope{Session: "a2"}, "form-p1")
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "-- %s --\n%s\n", lang, h)
	}
	s.markup = b.String()
	return nil
}

func lslModuleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod above the e2e package")
		}
		dir = parent
	}
}

func (s *lslState) equalsGolden(rel string) error {
	mod, err := lslModuleRoot()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(mod, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("read the committed golden: %w", err)
	}
	want := strings.ReplaceAll(string(b), "\r\n", "\n")
	if s.markup != want {
		return fmt.Errorf("#nav does not equal %s\ngot:\n%s\nwant:\n%s", rel, s.markup, want)
	}
	return nil
}

func (s *lslState) cleanup() {
	for i := len(s.closers) - 1; i >= 0; i-- {
		s.closers[i]()
	}
	s.closers = nil
}

func InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_live_session_list(ctx *godog.ScenarioContext) {
	s := &lslState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if lslOuterT == nil {
			return c, errors.New("run through TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_live_session_list")
		}
		*s = lslState{ctx: context.Background(), t: lslOuterT}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.cleanup()
		return c, nil
	})

	ctx.Step(`^a session "([^"]*)" that is running, has a pending approval and has unread records$`, s.runningPendingUnread)
	ctx.Step(`^its row status is computed$`, s.computeStatus)
	ctx.Step(`^it reads "([^"]*)"$`, s.readsStatus)
	ctx.Step(`^its "([^"]*)" row is drawn with data-status "([^"]*)"$`, s.rowDrawnWith)
	ctx.Step(`^its "([^"]*)" row is drawn with no status$`, s.rowDrawnWithNoStatus)
	ctx.Step(`^the pending approval is answered$`, s.approvalAnswered)
	ctx.Step(`^its turn ends with the records still unread$`, s.turnEnds)

	ctx.Step(`^a SQLite store in a temp home holding session "([^"]*)" whose last record is seq (\d+)$`, s.storeWithSessionAt)
	ctx.Step(`^the owner opens session "([^"]*)" at seq (\d+)$`, s.ownerOpens)
	ctx.Step(`^session "([^"]*)" does not read unread$`, s.readsRead)
	ctx.Step(`^session "([^"]*)" reads unread$`, s.readsUnread)
	ctx.Step(`^the store is closed and reopened$`, s.closeAndReopen)
	ctx.Step(`^session "([^"]*)" gains seq (\d+)$`, s.gainsSeq)
	ctx.Step(`^the reading record of session "([^"]*)" is still at seq (\d+)$`, s.recordStillAt)

	ctx.Step(`^two workspaces with a pending, a running and an unread session in each$`, s.pinnedFixture)
	ctx.Step(`^"([^"]*)" renders in "([^"]*)" and "([^"]*)"$`, s.rendersIn)
	ctx.Step(`^the markup equals the committed golden "([^"]*)"$`, s.equalsGolden)
}

func TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_live_session_list(t *testing.T) {
	lslOuterT = t
	t.Cleanup(func() { lslOuterT = nil })
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_live_session_list,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_live_session_list.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("live session list scenarios failed")
	}
}
