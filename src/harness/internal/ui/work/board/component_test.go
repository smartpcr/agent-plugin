package board_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/team"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/board"
)

const origin = "http://dsh.test"

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

type resolver struct{}

func (resolver) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	if v != "lead" && v != "rev" {
		return nil, fmt.Errorf("%w: session %q", access.ErrUnknown, v)
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// tree is a runtime whose one tree is lead (root), rev and, when ghost is
// set, a member whose log does not exist.
type tree struct {
	subagent.Runtime
	ghost bool
}

func (t tree) Tree(context.Context, session.ID) ([]subagent.Member, error) {
	ms := []subagent.Member{{Session: "lead", Name: "Lead"}, {Session: "rev", Name: "Reviewer", Creator: "lead", Depth: 1}}
	if t.ghost {
		ms = append(ms, subagent.Member{Session: "ghost", Name: "Ghost", Creator: "lead", Depth: 1})
	}
	return ms, nil
}

type app struct {
	routes *web.Routes
	deps   board.Deps
	held   map[session.ID]session.Session
	who    access.Principal
}

func mount(t *testing.T, rt tree) *app {
	t.Helper()
	c := cordis.New()
	c.Loggers().ClearExporters()
	t.Cleanup(c.Dispose)
	sess := session.NewService(c, memstore.New(), session.Config{})
	a := &app{held: map[session.ID]session.Session{}, who: access.OwnerPrincipal()}
	for _, id := range []session.ID{"lead", "rev"} {
		h, err := sess.Create(t.Context(), nil, session.CreateOptions{Header: session.Header{ID: string(id)}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close(context.Background()) })
		a.held[id] = h
	}
	b := team.NewBoard(sess, func(ctx context.Context, root session.ID) ([]subagent.Member, error) { return rt.Tree(ctx, root) })
	a.deps = board.Deps{
		Sessions: func() (session.Service, bool) { return sess, true },
		Board:    func() (*team.Board, bool) { return b, true },
		Tree:     func() (subagent.Runtime, bool) { return rt, true },
		Mask:     func(s string) string { return strings.ReplaceAll(s, "hunter2", "******") },
	}
	a.routes = web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: resolver{},
		Peer: func(*http.Request) (listen.Peer, bool) { return peer{a.who}, true }})
	reg := cordis.New()
	reg.Loggers().ClearExporters()
	t.Cleanup(reg.Dispose)
	root := reg.Root()
	if _, err := a.routes.Handle(root, board.Routes(a.deps, t.Logf)...); err != nil {
		t.Fatal(err)
	}
	return a
}

func (a *app) send(method, path string, form url.Values) *httptest.ResponseRecorder {
	form.Set("_token", peer{a.who}.FormToken())
	req := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	a.routes.ServeHTTP(rec, req)
	return rec
}

func (a *app) get(path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, origin+path, nil)
	rec := httptest.NewRecorder()
	a.routes.ServeHTTP(rec, req)
	return rec
}

func (a *app) draw(t *testing.T, sid session.ID) string {
	t.Helper()
	s, err := a.deps.Load(t.Context(), sid, "tok")
	if err != nil {
		t.Fatal(err)
	}
	h, err := board.SectionHTML(ui.Req{Lang: "en"}, s)
	if err != nil {
		t.Fatal(err)
	}
	return h.String()
}

func revision(t *testing.T, body, task string) string {
	t.Helper()
	m := regexp.MustCompile(`data-task="` + task + `" data-revision="(\d+)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("task %s is not drawn:\n%s", task, body)
	}
	return m[1]
}

// TestBoardSwitchesCreatesAndUpdates drives the board through its routes as
// the owner: switching on, creating two tasks, blocking one on the other,
// claiming through reassign, a stale revision answered 409 with the current
// board out of band, completing, and a non-owner refused (DH-T-UIWORK-12).
func TestBoardSwitchesCreatesAndUpdates(t *testing.T) {
	a := mount(t, tree{})
	if body := a.draw(t, "rev"); !strings.Contains(body, `id="board-lead"`) || !strings.Contains(body, "Turn teamwork on") || strings.Contains(body, "wb-create") {
		t.Fatalf("a member's panel does not draw its root's board switched off:\n%s", body)
	}
	if rec := a.send(http.MethodPut, "/sessions/rev/team-mode", url.Values{"on": {"true"}}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "wb-create") {
		t.Fatalf("switching on answered %d:\n%s", rec.Code, rec.Body)
	}
	for _, s := range []string{"write the parser", "review the parser"} {
		if rec := a.send(http.MethodPost, "/sessions/lead/board/tasks", url.Values{"subject": {s}, "description": {""}}); rec.Code != http.StatusOK {
			t.Fatalf("creating %q answered %d:\n%s", s, rec.Code, rec.Body)
		}
	}
	b, _ := a.deps.Board()
	if _, err := b.Update(t.Context(), "lead", team.Actor{Agent: "lead"}, team.Update{ID: "2", Op: team.OpSetDeps, ExpectedRevision: 1, BlockedBy: []string{"1"}}); err != nil {
		t.Fatal(err)
	}
	body := a.draw(t, "lead")
	if !regexp.MustCompile(`data-task="2"[^>]*>.*?wb-blocked`).MatchString(body) || strings.Contains(revisionLine(body, "1"), "wb-blocked") {
		t.Errorf("task 2 is not marked blocked by 1 (or 1 is):\n%s", body)
	}
	rec := a.send(http.MethodPut, "/sessions/lead/board/tasks/1", url.Values{"op": {"reassign"}, "revision": {revision(t, body, "1")}, "owner": {"rev"}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-status="in_progress"`) || !strings.Contains(rec.Body.String(), `>Reviewer</a>`) {
		t.Fatalf("reassigning answered %d:\n%s", rec.Code, rec.Body)
	}
	stale := a.send(http.MethodPut, "/sessions/lead/board/tasks/1", url.Values{"op": {"complete"}, "revision": {"1"}})
	if stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), "revision") ||
		!strings.Contains(stale.Body.String(), `hx-swap-oob="true"`) || !strings.Contains(stale.Body.String(), `data-revision="2"`) {
		t.Fatalf("a stale revision answered %d:\n%s", stale.Code, stale.Body)
	}
	if rec := a.send(http.MethodPut, "/sessions/lead/board/tasks/1", url.Values{"op": {"complete"}, "revision": {"2"}}); rec.Code != http.StatusOK {
		t.Fatalf("completing answered %d:\n%s", rec.Code, rec.Body)
	}
	body = a.draw(t, "lead")
	if strings.Index(body, `data-status="pending"`) > strings.Index(body, `data-status="completed"`) || strings.Contains(revisionLine(body, "2"), "wb-blocked") {
		t.Errorf("the completed task is not last or still blocks task 2:\n%s", body)
	}
	if rec := a.send(http.MethodPut, "/sessions/lead/board/tasks/9", url.Values{"op": {"complete"}, "revision": {"1"}}); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown task answered %d", rec.Code)
	}
	a.who = access.Principal{Kind: "peer", ID: "p2"}
	if rec := a.send(http.MethodPost, "/sessions/lead/board/tasks", url.Values{"subject": {"x"}}); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Errorf("a non-owner's create answered %d", rec.Code)
	}
}

func revisionLine(body, task string) string {
	i := strings.Index(body, `data-task="`+task+`"`)
	if i < 0 {
		return ""
	}
	j := strings.Index(body[i:], "</li>")
	return body[i : i+j]
}

// TestSwitchAfterARequestNeedsConfirming: once the root recorded a model
// request, switching is 409 team/confirm-needed with the section redrawn to
// offer the confirmation, and goes through confirmed.
func TestSwitchAfterARequestNeedsConfirming(t *testing.T) {
	a := mount(t, tree{})
	d, err := event.RequestHeader.Draft(event.RequestHeaderPayload{Route: "vendor/m"})
	if err == nil {
		_, err = a.held["lead"].Append(t.Context(), d)
	}
	if err != nil {
		t.Fatal(err)
	}
	rec := a.send(http.MethodPut, "/sessions/lead/team-mode", url.Values{"on": {"true"}})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "has made a model request") || !strings.Contains(rec.Body.String(), `name="confirm"`) {
		t.Fatalf("an unconfirmed switch answered %d:\n%s", rec.Code, rec.Body)
	}
	if rec := a.send(http.MethodPut, "/sessions/lead/team-mode", url.Values{"on": {"true"}, "confirm": {"true"}}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Turn teamwork off") {
		t.Fatalf("a confirmed switch answered %d:\n%s", rec.Code, rec.Body)
	}
}

// TestTimelineReadsTheTreesMessages: agent messages spliced into members'
// inboxes are listed newest first, masked, with sender, recipient and a
// trajectory link, paged by cursor; an unreadable member is named
// (DH-T-UIWORK-24).
func TestTimelineReadsTheTreesMessages(t *testing.T) {
	a := mount(t, tree{ghost: true})
	put := func(to session.ID, id, by, text string) {
		d, err := agent.SplicedType.Draft(agent.Splice{List: agent.ListNextStep, Inserted: []agent.InboxMessage{
			{ID: id, Source: subagent.SourceAgentMessage, By: by, Text: "Message from agent " + by + ":\n" + text}}})
		if err == nil {
			_, err = a.held[to].Append(t.Context(), d)
		}
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(3 * time.Millisecond)
	}
	put("rev", "m1", "lead", "please review, token hunter2")
	put("lead", "m2", "rev", "looks good")
	put("rev", "m3", "lead", "thanks")
	if d, err := agent.SplicedType.Draft(agent.Splice{List: agent.ListNextStep, Inserted: []agent.InboxMessage{{ID: "u1", Source: "user", Text: "not an agent"}}}); err != nil {
		t.Fatal(err)
	} else if _, err := a.held["rev"].Append(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	old := board.TimelinePage
	board.TimelinePage = 2
	t.Cleanup(func() { board.TimelinePage = old })

	rec := a.get("/sessions/rev/team/messages")
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("the timeline answered %d:\n%s", rec.Code, body)
	}
	if strings.Contains(body, "not an agent") || strings.Contains(body, "Message from agent") || !strings.Contains(body, "Ghost") {
		t.Errorf("the timeline shows a user message, the prefix, or does not name the unreadable member:\n%s", body)
	}
	thanks, good := strings.Index(body, "thanks"), strings.Index(body, "looks good")
	if thanks < 0 || good < 0 || thanks > good || strings.Contains(body, "please review") {
		t.Errorf("the first page is not the two newest, newest first:\n%s", body)
	}
	if !strings.Contains(body, `href="/sessions/rev/trajectory?at=`) || !strings.Contains(body, `<span class="wt-from">Reviewer</span> → <span class="wt-to">Lead</span>`) {
		t.Errorf("an entry lacks its link or its names:\n%s", body)
	}
	m := regexp.MustCompile(`class="wt-older" href="([^"]+)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no older link:\n%s", body)
	}
	older := a.get(strings.ReplaceAll(m[1], "&amp;", "&")).Body.String()
	if !strings.Contains(older, "please review, token ******") || strings.Contains(older, "hunter2") || strings.Contains(older, "thanks") || strings.Contains(older, "wt-older") {
		t.Errorf("the second page is not the oldest message, masked, alone:\n%s", older)
	}
	if rec := a.get("/sessions/rev/team/messages?before=nope"); rec.Code != http.StatusBadRequest {
		t.Errorf("a bad cursor answered %d", rec.Code)
	}
}
