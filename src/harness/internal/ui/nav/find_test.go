package nav_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/search"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav"
)

// The session page's column carries the find field outside #nav-list (a list
// redraw keeps what is typed), aimed at nav.find with the 250 ms delay.
func TestTheColumnCarriesTheFindField(t *testing.T) {
	s := serveSite(t)
	page := s.get(t, "/sessions/s1")
	form := `<form class="nav-find" id="nav-find" role="search" action="/nav/find" hx-get="/nav/find" hx-target="#nav-found" hx-trigger="input changed delay:250ms, search, submit">`
	find, list := strings.Index(page, form), strings.Index(page, `id="nav-list"`)
	if find < 0 || list < 0 || find > list || !strings.Contains(page, `<div class="nav-found" id="nav-found" aria-live="polite"></div>`) {
		t.Fatalf("no find field before #nav-list:\n%s", page)
	}
	if strings.Contains(page[strings.Index(page, `id="nav-list"`):], `id="nav-find"`) {
		t.Fatal("the find field is inside #nav-list, so a list redraw would clear it")
	}
}

// find answers the sessions whose title, workspace or id holds the query,
// case folded, at most nav.FindResults flat rows with a "more" marker past
// them; no match says so; an empty query draws nothing.
func TestFindListsMatchingSessionsUpToTheCap(t *testing.T) {
	s := serveSite(t)
	bg := context.Background()
	for i := 0; i < nav.FindResults+1; i++ {
		h, err := s.svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: fmt.Sprintf("f%02d", i), Cwd: s.ws.Path}})
		if err != nil {
			t.Fatal(err)
		}
		appendRecord(t, h, i)
		if i < 3 {
			if err := s.reg.Attach(bg, s.ws.ID, h.ID()); err != nil {
				t.Fatal(err)
			}
		}
		_ = h.Close(bg)
	}
	// The list's snapshot is refreshed every second.
	var got string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if got = s.get(t, "/nav/find?q=HELLO"); strings.Contains(got, "nav-truncated") {
			break
		}
	}
	if n := strings.Count(got, `<li class="k-row" id="found-sess-`); n != nav.FindResults || !strings.Contains(got, "More sessions match") {
		t.Fatalf("a title query over %d sessions drew %d rows (want %d and the more marker):\n%s", nav.FindResults+2, n, nav.FindResults, got)
	}
	one := s.get(t, "/nav/find?q=f07")
	if !strings.Contains(one, `<a id="found-sess-f07-link" href="/sessions/f07">hello</a>`) ||
		strings.Count(one, `class="k-row"`) != 1 || strings.Contains(one, "nav-truncated") {
		t.Fatalf("an id query drew:\n%s", one)
	}
	ws := s.get(t, "/nav/find?q="+strings.ToUpper(s.wsTitle()))
	if !strings.Contains(ws, `id="found-sess-f00"`) || !strings.Contains(ws, `id="found-sess-f02"`) || strings.Contains(ws, `id="found-sess-f03"`) {
		t.Fatalf("a workspace query drew:\n%s", ws)
	}
	if none := s.get(t, "/nav/find?q=nothing-matches"); !strings.Contains(none, "No session matches.") || strings.Contains(none, "k-row") {
		t.Fatalf("a query with no match drew:\n%s", none)
	}
	if empty := s.get(t, "/nav/find?q=+"); strings.TrimSpace(empty) != "" {
		t.Fatalf("an empty query drew %q", empty)
	}
	if err := kit.Lint(one + `<section id="nav-found"></section>`); err != nil {
		t.Fatal(err)
	}
}

// wsTitle is the site workspace's group title: its directory's name.
func (s *site) wsTitle() string {
	return s.ws.Path[strings.LastIndexAny(s.ws.Path, `/\`)+1:]
}

// The real session reader carries the index find searches.
var _ nav.Searcher = (*query.Service)(nil)

// A session whose title, workspace and id miss the query but whose later
// message holds it is found by its message: the row links to that event with
// its snippet, and no "no match" is drawn (DH-T-UISIDE-5).
func TestFindReachesASessionByItsMessagesOnly(t *testing.T) {
	s := serveSite(t)
	bg := context.Background()
	h, err := s.svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "c1", Cwd: s.ws.Path}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(bg) })
	appendRecord(t, h, 0)
	for i, text := range []string{"nothing here", "meet at the Zebra crossing"} {
		m, err := vocab.RestoreMessage(fmt.Sprint("c", i), vocab.RoleUser, nil, vocab.TextBlock(text))
		if err != nil {
			t.Fatal(err)
		}
		d, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.Append(bg, d); err != nil {
			t.Fatal(err)
		}
	}
	var got string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if got = s.get(t, "/nav/find?q=zebra"); strings.Contains(got, "nav-hit") {
			break
		}
	}
	if !strings.Contains(got, `<li class="k-row nav-hit" id="found-hit-c1"><a id="found-hit-c1-link" href="/sessions/c1?at=`) ||
		!strings.Contains(got, `Zebra crossing</span>`) || strings.Contains(got, "No session matches") || strings.Contains(got, "nav-found-note") {
		t.Fatalf("a message-only query drew:\n%s", got)
	}
	if err := kit.Lint(got + `<section id="nav-found"></section>`); err != nil {
		t.Fatal(err)
	}
}

// indexed is the fake list with a message index.
type indexed struct {
	*list
	hits  []search.Hit
	err   error
	ws    map[session.ID]string
	asked search.Query
}

func (x *indexed) Search(_ context.Context, q search.Query) (search.Page, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.asked = q
	return search.Page{Hits: x.hits}, x.err
}

func (x *indexed) WorkspaceOf(_ context.Context, id session.ID) (string, error) {
	return x.ws[id], nil
}

// peerAs is a peer of any principal.
type peerAs struct{ p access.Principal }

func (x peerAs) ID() string                  { return "p-" + x.p.ID }
func (x peerAs) Principal() access.Principal { return x.p }
func (peerAs) Context() context.Context      { return context.Background() }
func (peerAs) FormToken() string             { return "form" }

// serveFind serves n's find to the principal who.
func serveFind(t *testing.T, n *nav.Nav, acc access.Service, who func() access.Principal) *site {
	t.Helper()
	root := testkit.Tree(t)
	routes := web.New(web.Config{}, web.Options{Access: acc, Peer: func(*http.Request) (listen.Peer, bool) { return peerAs{who()}, true }})
	f, err := root.Apply("find", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, n.Routes()...)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	return &site{srv: srv}
}

// Message matches past the list are kept only when the list was cut (a complete
// list already holds every session the person sees) and only when access allows
// the session and its workspace (x8's workspace w2 is unknown to the list); a cut list says older sessions were matched by
// their messages only, and a store without an index says the messages were not
// searched while the title matches still show.
func TestFindsMessageMatchesKeepWhatThePersonSees(t *testing.T) {
	l, _ := fixture()
	x := &indexed{list: l, ws: map[session.ID]string{"x8": "w2"}, hits: []search.Hit{
		{Session: "a2", Seq: 3, Snippet: "a <zebra> in the docs"}, {Session: "x9", Seq: 1, Snippet: "zebra"},
		{Session: "x8", Seq: 2, Snippet: "zebra"}, {Session: "x7", Seq: 5, Snippet: "zebra"}}}
	acc := access.NewService(nil)
	grants := access.NewGrants(acc)
	if err := acc.RegisterPolicy(nil, "share", grants); err != nil {
		t.Fatal(err)
	}
	guest := access.Principal{Kind: "share", ID: "g1"}
	reader, _ := access.SessionRole("reader")
	for _, sid := range []string{"x9", "x8"} {
		if err := grants.Grant(guest, access.Binding{Role: reader, Resource: access.Resource{Kind: access.ResourceSession, ID: sid}}); err != nil {
			t.Fatal(err)
		}
	}
	who := access.OwnerPrincipal()
	n := nav.New(nav.Deps{Sessions: func() (nav.Lister, bool) { return x, true }, Access: func() (access.Service, bool) { return acc, true }})
	s := serveFind(t, n, acc, func() access.Principal { return who })
	hits := func(got string) []string {
		var out []string
		for _, part := range strings.Split(got, `<li class="k-row nav-hit" id="found-hit-`)[1:] {
			out = append(out, part[:strings.IndexByte(part, '"')])
		}
		return out
	}

	got := s.get(t, "/nav/find?q=zebra")
	if fmt.Sprint(hits(got)) != "[a2]" || !strings.Contains(got, `href="/sessions/a2?at=3">write docs</a> <span class="nav-found-snippet">a &lt;zebra&gt; in the docs</span>`) ||
		strings.Contains(got, "nav-found-note") || x.asked.Mode != search.Literal || x.asked.Text != "zebra" {
		t.Fatalf("a complete list drew %v (asked %+v):\n%s", hits(got), x.asked, got)
	}

	l.mu.Lock()
	l.listing.Truncated = true
	l.mu.Unlock()
	time.Sleep(nav.DefaultInterval + 100*time.Millisecond)
	got = s.get(t, "/nav/find?q=zebra")
	if fmt.Sprint(hits(got)) != "[a2 x9 x8 x7]" || !strings.Contains(got, "older sessions were searched by their messages only") {
		t.Fatalf("a cut list drew %v for the owner:\n%s", hits(got), got)
	}
	// find is the owner's: a guest holding sessions is refused the route.
	who = guest
	if res, err := s.srv.Client().Get(s.srv.URL + "/nav/find?q=zebra"); err != nil || res.StatusCode != http.StatusForbidden {
		t.Fatalf("a guest's find = %v %v, want 403", res, err)
	} else {
		_ = res.Body.Close()
	}

	who = access.OwnerPrincipal()
	x.mu.Lock()
	x.err = store.Errorf(search.CodeUnsupported, "no index")
	x.mu.Unlock()
	if got = s.get(t, "/nav/find?q=docs"); !strings.Contains(got, `id="found-sess-a2"`) || !strings.Contains(got, "Messages were not searched") {
		t.Fatalf("a store without an index drew:\n%s", got)
	}
	if got = s.get(t, "/nav/find?q=zebra"); !strings.Contains(got, "No session matches.") || !strings.Contains(got, "Messages were not searched") ||
		!strings.Contains(got, "older sessions were searched") {
		t.Fatalf("no match without an index on a cut list drew:\n%s", got)
	}
}
