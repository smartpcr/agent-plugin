package nav_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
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
