//go:build e2e

package e2e

// Step definitions of
// dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_transcript_nodes_and_projection.feature:
// C79, ui.transcript -- the node registry, the projection on storage.db and its
// renderings (TC-12g, TC-13s, TC-11g/H-8). Proofs: the committed golden
// internal/ui/transcript/testdata/transcript.golden, and service:sqlite-embedded
// (a real SQLite storage.db in a testkit/temphome home, closed and reopened).
// Nothing is skipped.

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cucumber/godog"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// tnpOuterT is the suite's *testing.T: temphome and t.TempDir need a
// testing.TB, which godog's step context does not provide.
var tnpOuterT *testing.T

// tnpRow is one transcript_node row as stored on storage.db.
type tnpRow struct {
	Session, NodeKey, Kind string
	Seq, Last, Turn        int64
	Body                   string
}

// tnpFold is the session's transcript_fold row.
type tnpFold struct {
	Next, Turn int64
	Defs       string
}

type tnpState struct {
	ctx context.Context
	t   *testing.T

	layout home.Layout
	st     *sqlite.Store
	q      *query.Service
	h      session.Handle
	sid    string
	warns  []string

	lastSeq   event.Seq
	live      *transcript.Service
	emptyHTML string

	pagedHTML, streamedHTML string
	streamCursor            string
	pagedCursor             string

	beforeRows []tnpRow
	beforeFold tnpFold
	storedRows []tnpRow
	afterRows  []tnpRow
	afterFold  tnpFold
	page       transcript.Page
	rendered   string

	closers []func()
}

// open opens storage.db in the scenario's home (a new temp home the first time).
func (s *tnpState) open() error {
	if s.layout == (home.Layout{}) {
		s.layout = temphome.New(s.t)
	}
	st, err := sqlite.OpenHome(s.ctx, s.layout)
	if err != nil {
		return fmt.Errorf("open storage.db: %w", err)
	}
	s.st, s.q = st, query.New(st)
	s.closers = append(s.closers, func() { _ = st.Close(s.ctx) })
	return nil
}

func (s *tnpState) closeStore() error {
	if s.st == nil {
		return errors.New("no store is open")
	}
	err := s.st.Close(s.ctx)
	s.st, s.q = nil, nil
	return err
}

func (s *tnpState) createSession(sid string) error {
	if err := s.open(); err != nil {
		return err
	}
	r := cordis.New()
	r.Loggers().ClearExporters()
	s.closers = append(s.closers, r.Dispose)
	h, err := session.NewService(r, s.st, session.Config{}).Create(s.ctx, nil,
		session.CreateOptions{Header: session.Header{ID: sid, Cwd: s.t.TempDir()}})
	if err != nil {
		return fmt.Errorf("create session %s: %w", sid, err)
	}
	s.h, s.sid = h, sid
	return nil
}

func (s *tnpState) appendDraft(d event.Draft, err error) error {
	if err != nil {
		return err
	}
	_, err = s.h.Append(s.ctx, d)
	return err
}

func (s *tnpState) user(id, text string) error {
	m, err := vocab.RestoreMessage(id, vocab.RoleUser, nil, vocab.TextBlock(text))
	if err != nil {
		return err
	}
	return s.appendDraft(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m}))
}

func (s *tnpState) assistant(id, text string) error {
	m, err := vocab.RestoreMessage(id, vocab.RoleAssistant, nil, vocab.TextBlock(text))
	if err != nil {
		return err
	}
	return s.appendDraft(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m}))
}

// svc is a transcript Service over the open store's log; with db it keeps the
// projection on storage.db.
func (s *tnpState) svc(db bool) *transcript.Service {
	q, st := s.q, s.st
	o := transcript.Options{
		Query: func() (*query.Service, bool) { return q, q != nil },
		Warn:  func(format string, args ...any) { s.warns = append(s.warns, fmt.Sprintf(format, args...)) },
	}
	if db {
		o.DB = func() (kv.DB, bool) { return st, st != nil }
	}
	return transcript.New(o)
}

func (s *tnpState) records() ([]event.Record, error) {
	obs, err := s.q.Observe(s.ctx, session.ID(s.sid), query.Window{})
	if err != nil {
		return nil, err
	}
	if len(obs.Events) == 0 {
		return nil, errors.New("the recorded session has no events")
	}
	return obs.Events, nil
}

// --- the htmx swap model the stream drives ---

type tnpDOM struct{ root *html.Node }

func tnpParse(h string) ([]*html.Node, error) {
	body := &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body}
	return html.ParseFragment(strings.NewReader(h), body)
}

func tnpNewDOM(h string) (*tnpDOM, error) {
	ns, err := tnpParse(h)
	if err != nil {
		return nil, err
	}
	d := &tnpDOM{root: &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body}}
	for _, n := range ns {
		d.root.AppendChild(n)
	}
	return d, nil
}

func tnpAttr(n *html.Node, key string) (string, int) {
	for i, a := range n.Attr {
		if a.Key == key {
			return a.Val, i
		}
	}
	return "", -1
}

func (d *tnpDOM) byID(id string) *html.Node {
	var find func(*html.Node) *html.Node
	find = func(n *html.Node) *html.Node {
		if v, i := tnpAttr(n, "id"); i >= 0 && v == id {
			return n
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if f := find(c); f != nil {
				return f
			}
		}
		return nil
	}
	return find(d.root)
}

// swap applies one stream fragment: every top-level element must be out of
// band, either appended into a target ("beforeend:#id") or replacing its id.
func (d *tnpDOM) swap(h string) error {
	ns, err := tnpParse(h)
	if err != nil {
		return err
	}
	for _, n := range ns {
		if n.Type != html.ElementNode {
			continue
		}
		how, i := tnpAttr(n, "hx-swap-oob")
		if i < 0 {
			return fmt.Errorf("a stream fragment is not out of band: %s", h)
		}
		n.Attr = append(n.Attr[:i], n.Attr[i+1:]...)
		if sel, ok := strings.CutPrefix(how, "beforeend:#"); ok {
			target := d.byID(sel)
			if target == nil {
				return fmt.Errorf("no #%s for %s", sel, h)
			}
			for c := n.FirstChild; c != nil; c = n.FirstChild {
				n.RemoveChild(c)
				target.AppendChild(c)
			}
			continue
		}
		id, _ := tnpAttr(n, "id")
		old := d.byID(id)
		if how != "true" || old == nil {
			return fmt.Errorf("cannot swap %q into #%s", how, id)
		}
		old.Parent.InsertBefore(n, old)
		old.Parent.RemoveChild(old)
	}
	return nil
}

func (d *tnpDOM) render(id string) (string, error) {
	n := d.byID(id)
	if n == nil {
		return "", fmt.Errorf("no #%s", id)
	}
	var b bytes.Buffer
	if err := html.Render(&b, n); err != nil {
		return "", err
	}
	return b.String(), nil
}

// --- Scenario: Page and stream agree ---

func (s *tnpState) recordedTwoTurns(sid string) error {
	if err := s.createSession(sid); err != nil {
		return err
	}
	// The page a tab loaded before any event, drawn by the service whose
	// fragments the stream will send.
	s.live = s.svc(false)
	p, err := s.live.Page(s.ctx, ui.Req{}, session.ID(sid))
	if err != nil {
		return err
	}
	if p.Cursor != 0 {
		return fmt.Errorf("empty session cursor %d, want 0", p.Cursor)
	}
	s.emptyHTML = p.Main.String()
	steps := []func() error{
		func() error { return s.appendDraft(event.TurnStartType.Draft(event.TurnStart{Turn: 1})) },
		func() error { return s.user("u1", "**hi** <script>x</script>") },
		func() error {
			return s.assistant("a1", "# Reply\n\nSome *markdown*.\n\n<script>alert(1)</script>")
		},
		func() error {
			return s.appendDraft(event.TurnEndType.Draft(event.TurnEnd{Turn: 1, Reason: event.Reason{Kind: event.ReasonCompleted}}))
		},
		func() error { return s.appendDraft(event.TurnStartType.Draft(event.TurnStart{Turn: 2})) },
		func() error { return s.user("u2", "again") },
	}
	for _, st := range steps {
		if err := st(); err != nil {
			return fmt.Errorf("record session %s: %w", sid, err)
		}
	}
	return nil
}

// renderPageAndReplay replays every recorded event as a "session" stream event through the
// stream.Renderer into the empty page, and draws the page after the log.
func (s *tnpState) renderPageAndReplay(name string) error {
	recs, err := s.records()
	if err != nil {
		return err
	}
	s.lastSeq = recs[len(recs)-1].Seq

	var live stream.Renderer = s.live
	streamed, err := tnpNewDOM(s.emptyHTML)
	if err != nil {
		return err
	}
	for _, rec := range recs {
		frag := live.Events(ui.Req{}, []stream.Event{{Name: name, ID: fmt.Sprintf("%s:%d", s.sid, rec.Seq), Record: rec}})
		if err := streamed.swap(frag.String()); err != nil {
			return fmt.Errorf("seq %d: %w", rec.Seq, err)
		}
	}
	final, err := s.svc(false).Page(s.ctx, ui.Req{}, session.ID(s.sid))
	if err != nil {
		return err
	}
	paged, err := tnpNewDOM(final.Main.String())
	if err != nil {
		return err
	}
	if s.pagedHTML, err = paged.render("transcript"); err != nil {
		return err
	}
	if s.streamedHTML, err = streamed.render("transcript"); err != nil {
		return err
	}
	if s.pagedCursor, err = paged.render("stream-cursor"); err != nil {
		return err
	}
	s.streamCursor, err = streamed.render("stream-cursor")
	return err
}

func (s *tnpState) streamedEqualsPaged(id string) error {
	if id != "transcript" {
		return fmt.Errorf("unexpected element #%s", id)
	}
	if s.pagedHTML == "" {
		return errors.New("no paged #transcript was rendered")
	}
	if s.streamedHTML != s.pagedHTML {
		return fmt.Errorf("stream and page differ\nstream:\n%s\npage:\n%s", s.streamedHTML, s.pagedHTML)
	}
	return nil
}

func tnpModuleRoot() (string, error) {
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

func (s *tnpState) equalsGolden(id, rel string) error {
	mod, err := tnpModuleRoot()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(mod, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("read the committed golden: %w", err)
	}
	want := strings.TrimRight(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	// The golden puts each node on its own line (internal/ui/transcript
	// TestPageAndStreamAgree); the markup is the same bytes otherwise.
	got := strings.TrimRight(strings.ReplaceAll(s.pagedHTML, "</article>", "</article>\n"), "\n")
	if got != want {
		return fmt.Errorf("#%s does not equal %s\ngot:\n%s\nwant:\n%s", id, rel, got, want)
	}
	return nil
}

func (s *tnpState) cursorsNameLastSeq(id string) error {
	want := fmt.Sprintf(`data-after="%d"`, s.lastSeq)
	for name, c := range map[string]string{"stream": s.streamCursor, "page": s.pagedCursor} {
		if !strings.Contains(c, `id="`+id+`"`) || !strings.Contains(c, want) {
			return fmt.Errorf("%s #%s is %s, want %s", name, id, c, want)
		}
	}
	return nil
}

// --- Scenario: Projection persists and reopens ---

func (s *tnpState) readProjection() ([]tnpRow, tnpFold, error) {
	var rows []tnpRow
	var f tnpFold
	err := s.st.ReadTx(s.ctx, func(tx *sql.Tx) error {
		rs, err := tx.QueryContext(s.ctx, `SELECT session, node_key, kind, seq, last, turn, body FROM transcript_node WHERE session = ? ORDER BY node_key`, s.sid)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var r tnpRow
			if err := rs.Scan(&r.Session, &r.NodeKey, &r.Kind, &r.Seq, &r.Last, &r.Turn, &r.Body); err != nil {
				return err
			}
			rows = append(rows, r)
		}
		if err := rs.Err(); err != nil {
			return err
		}
		err = tx.QueryRowContext(s.ctx, `SELECT next_seq, turn, defs FROM transcript_fold WHERE session = ?`, s.sid).Scan(&f.Next, &f.Turn, &f.Defs)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	return rows, f, err
}

func (s *tnpState) foldedByPage() error {
	if err := s.h.Close(s.ctx); err != nil {
		return fmt.Errorf("close the session: %w", err)
	}
	recs, err := s.records()
	if err != nil {
		return err
	}
	s.lastSeq = recs[len(recs)-1].Seq
	if _, err := s.svc(true).Page(s.ctx, ui.Req{}, session.ID(s.sid)); err != nil {
		return fmt.Errorf("page: %w", err)
	}
	if s.beforeRows, s.beforeFold, err = s.readProjection(); err != nil {
		return err
	}
	if len(s.beforeRows) == 0 {
		return errors.New("page folded no projection rows onto storage.db")
	}
	if s.beforeFold.Next != int64(s.lastSeq)+1 {
		return fmt.Errorf("folded to %d, want %d", s.beforeFold.Next, s.lastSeq+1)
	}
	kinds := map[string]bool{}
	for _, r := range s.beforeRows {
		kinds[r.Kind] = true
	}
	for _, k := range []string{"turn", "user", "assistant"} {
		if !kinds[k] {
			return fmt.Errorf("no %q node among %+v", k, s.beforeRows)
		}
	}
	return nil
}

func (s *tnpState) closeReopenPage() error {
	if err := s.closeStore(); err != nil {
		return fmt.Errorf("close storage.db: %w", err)
	}
	if err := s.open(); err != nil {
		return err
	}
	var err error
	if s.storedRows, _, err = s.readProjection(); err != nil {
		return err
	}
	if s.page, err = s.svc(true).Page(s.ctx, ui.Req{}, session.ID(s.sid)); err != nil {
		return fmt.Errorf("page after reopen: %w", err)
	}
	s.afterRows, s.afterFold, err = s.readProjection()
	return err
}

func (s *tnpState) rowsStoredBeforePage() error {
	if !reflect.DeepEqual(s.storedRows, s.beforeRows) {
		return fmt.Errorf("storage.db after reopen held\n%+v\nwant\n%+v", s.storedRows, s.beforeRows)
	}
	return nil
}

func (s *tnpState) rowsSame() error {
	if !reflect.DeepEqual(s.afterRows, s.beforeRows) {
		return fmt.Errorf("rows after reopen\n%+v\nwant\n%+v", s.afterRows, s.beforeRows)
	}
	return nil
}

func (s *tnpState) foldSame() error {
	if s.afterFold != s.beforeFold {
		return fmt.Errorf("fold after reopen %+v, want %+v", s.afterFold, s.beforeFold)
	}
	return nil
}

func (s *tnpState) cursorNamesLastFolded(id string) error {
	want := fmt.Sprintf(`<div id="%s" hidden data-after="%d">`, id, s.afterFold.Next-1)
	if !strings.Contains(s.page.Main.String(), want) {
		return fmt.Errorf("page does not contain %s: %s", want, s.page.Main)
	}
	if int64(s.page.Cursor) != s.afterFold.Next || s.page.Cursor != s.lastSeq+1 {
		return fmt.Errorf("page cursor %d, fold at %d, last seq %d", s.page.Cursor, s.afterFold.Next, s.lastSeq)
	}
	return nil
}

// --- Scenario: User text stays plain ---

func (s *tnpState) sessionWithUserMessage(sid, text string) error {
	if err := s.createSession(sid); err != nil {
		return err
	}
	return s.user("u1", text)
}

func (s *tnpState) nodeRendered() error {
	p, err := s.svc(true).Page(s.ctx, ui.Req{}, session.ID(s.sid))
	if err != nil {
		return err
	}
	s.rendered = p.Main.String()
	return nil
}

func (s *tnpState) containsEscaped(text string) error {
	want := `<div class="t-user">` + text + `</div>`
	if !strings.Contains(s.rendered, want) {
		return fmt.Errorf("user node %s not found in %s", want, s.rendered)
	}
	return nil
}

func (s *tnpState) containsNo(banned string) error {
	if strings.Contains(s.rendered, banned) {
		return fmt.Errorf("the page draws %q: %s", banned, s.rendered)
	}
	return nil
}

func (s *tnpState) cleanup() {
	for i := len(s.closers) - 1; i >= 0; i-- {
		s.closers[i]()
	}
	s.closers = nil
}

func InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_transcript_nodes_and_projection(ctx *godog.ScenarioContext) {
	s := &tnpState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if tnpOuterT == nil {
			return c, errors.New("run through TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_transcript_nodes_and_projection")
		}
		*s = tnpState{ctx: context.Background(), t: tnpOuterT}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.cleanup()
		return c, nil
	})

	ctx.Step(`^a recorded session "([^"]*)" with two turns on a SQLite store in a temp home$`, s.recordedTwoTurns)
	ctx.Step(`^it is rendered as a page and replayed as "([^"]*)" events through Renderer\.Events into an in-memory DOM model$`, s.renderPageAndReplay)
	ctx.Step(`^the streamed and the paged "([^"]*)" markup are identical$`, s.streamedEqualsPaged)
	ctx.Step(`^the "([^"]*)" markup equals the committed golden "([^"]*)"$`, s.equalsGolden)
	ctx.Step(`^both "([^"]*)" elements name the last recorded seq$`, s.cursorsNameLastSeq)

	ctx.Step(`^the transcript projection on storage\.db is folded over its log by Page$`, s.foldedByPage)
	ctx.Step(`^the store is closed and reopened and Page runs$`, s.closeReopenPage)
	ctx.Step(`^the projection rows for \(session, node key\) were on storage\.db before Page ran again$`, s.rowsStoredBeforePage)
	ctx.Step(`^the projection rows for \(session, node key\) are the same rows as before close$`, s.rowsSame)
	ctx.Step(`^the fold position is the same as before close$`, s.foldSame)
	ctx.Step(`^"([^"]*)" names the last folded seq$`, s.cursorNamesLastFolded)

	ctx.Step(`^a session "([^"]*)" on a SQLite store in a temp home with the user message "([^"]*)"$`, s.sessionWithUserMessage)
	ctx.Step(`^its node is rendered$`, s.nodeRendered)
	ctx.Step(`^the node contains the literal escaped text "([^"]*)"$`, s.containsEscaped)
	ctx.Step(`^the rendered page contains no "([^"]*)"$`, s.containsNo)
}

func TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_transcript_nodes_and_projection(t *testing.T) {
	tnpOuterT = t
	t.Cleanup(func() { tnpOuterT = nil })
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_transcript_nodes_and_projection,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_transcript_nodes_and_projection.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("transcript nodes and projection scenarios failed")
	}
}
