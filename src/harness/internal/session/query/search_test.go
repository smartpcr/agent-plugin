package query_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/search"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
)

// DH-D-VIEW-6 through the query service: a search answers within what the
// caller may see. A hidden session and one outside the caller's scope never
// appear, also when named in Sessions, and never take a place on a page;
// an operator sees them all; a store without an index says so.
//
//dsh:test DH-T-VIEW-16
func TestSearchSeesOnlyWhatTheCallerMay(t *testing.T) {
	st := must(sqlite.Open(bg, filepath.Join(t.TempDir(), "dsh.db")))
	t.Cleanup(func() { _ = st.Close(bg) })
	e := newEnvOn(t, st)
	for _, id := range []string{"v1", "hid", "v2"} {
		h := must(e.svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: id}}))
		if err := h.Close(bg); err != nil {
			t.Fatal(err)
		}
		if err := e.appendTo(id, promptDraft(t, "the rollback plan of "+id)); err != nil {
			t.Fatal(err)
		}
	}
	marks := workspace.NewMemoryMarks()
	if err := marks.SetArchive(bg, "hid", workspace.ArchiveArchived); err != nil {
		t.Fatal(err)
	}
	q := query.New(st, query.WithMarks(marks))
	sessions := func(c query.Caller, sq search.Query) []string {
		t.Helper()
		var out []string
		for {
			p, err := q.As(c).Search(bg, sq)
			if err != nil {
				t.Fatal(err)
			}
			for _, h := range p.Hits {
				out = append(out, h.Session)
			}
			if p.Next == "" {
				break
			}
			sq.Cursor = p.Next
		}
		slices.Sort(out)
		return out
	}
	for _, tc := range []struct {
		name   string
		caller query.Caller
		q      search.Query
		want   string
	}{
		{"viewer", query.Viewer(), search.Query{Text: "rollback plan", Limit: 1}, "[v1 v2]"},
		{"viewer literal", query.Viewer(), search.Query{Text: "ROLLBACK", Mode: search.Literal, Limit: 1}, "[v1 v2]"},
		{"viewer naming the hidden", query.Viewer(), search.Query{Text: "rollback", Sessions: []string{"hid"}}, "[]"},
		{"out of scope", query.Caller{Projects: []string{"p"}}, search.Query{Text: "rollback"}, "[]"},
		{"operator", query.Operator(), search.Query{Text: "rollback", Limit: 2}, "[hid v1 v2]"},
	} {
		if got := fmt.Sprint(sessions(tc.caller, tc.q)); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}

	if _, err := query.New(memstore.New()).Search(bg, search.Query{Text: "x"}); !errors.Is(err, &store.Error{Code: search.CodeUnsupported}) {
		t.Fatalf("search on the memory store = %v, want %s", err, search.CodeUnsupported)
	}
}

// The candidate cut counts only what the caller may see: more than
// search.MaxCandidates newer matches in a hidden session neither push an older
// visible match off the page nor mark the page truncated, in either mode.
//
//dsh:test DH-T-VIEW-16
func TestSearchCutCountsOnlyVisibleMatches(t *testing.T) {
	st := must(sqlite.Open(bg, filepath.Join(t.TempDir(), "dsh.db")))
	t.Cleanup(func() { _ = st.Close(bg) })
	e := newEnvOn(t, st)
	for _, id := range []string{"v1", "hid"} {
		h := must(e.svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: id}}))
		if err := h.Close(bg); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.appendTo("v1", promptDraft(t, "the rollback plan")); err != nil {
		t.Fatal(err)
	}
	var drafts []event.Draft
	for range search.MaxCandidates + 1 {
		drafts = append(drafts, promptDraft(t, "rollback plan again"))
	}
	if err := e.appendTo("hid", drafts...); err != nil {
		t.Fatal(err)
	}
	marks := workspace.NewMemoryMarks()
	if err := marks.SetArchive(bg, "hid", workspace.ArchiveArchived); err != nil {
		t.Fatal(err)
	}
	q := query.New(st, query.WithMarks(marks))
	for _, sq := range []search.Query{
		{Text: "rollback plan"},
		{Text: "ROLLBACK PLAN", Mode: search.Literal},
	} {
		p, err := q.As(query.Viewer()).Search(bg, sq)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Hits) != 1 || p.Hits[0].Session != "v1" || p.Truncated {
			t.Errorf("%+v: hits %+v, truncated %v; want v1 only, not truncated", sq, p.Hits, p.Truncated)
		}
		if p, err = q.As(query.Operator()).Search(bg, sq); err != nil || !p.Truncated {
			t.Errorf("%+v as operator: truncated %v, err %v; want truncated", sq, p.Truncated, err)
		}
	}
}

// A surface filter reads each session's event index. One with no stored index
// and a log over the catch-up bound, as an import leaves it, is still searched;
// past the budget of one search its matches are left out and the page says so.
// Neither costs the matches of the other sessions.
//
//dsh:test DH-T-VIEW-16
func TestSearchBySurfaceOverTheCatchUpBound(t *testing.T) {
	st := must(sqlite.Open(bg, filepath.Join(t.TempDir(), "dsh.db")))
	t.Cleanup(func() { _ = st.Close(bg) })
	unfolded := views.New()
	for _, s := range []struct {
		id     string
		events int
	}{{"small", 1}, {"long", 11}, {"long2", 60}, {"huge", 101}} {
		writeWith(t, st, unfolded, s.id, append(ctxDrafts(s.id, s.events-1), promptDraft(t, "zebra")))
	}
	q := query.New(st, query.WithMaxCatchUp(10)) // a budget of 100 events
	for _, tc := range []struct {
		name      string
		sessions  []string
		surface   string
		want      string
		truncated bool
	}{
		{"within the budget", []string{"small", "long", "long2"}, views.ClassCurrent, "[long long2 small]", false},
		{"another class", []string{"small", "long", "long2"}, views.ClassShadowed, "[]", false},
		{"past the budget", nil, views.ClassCurrent, "[long long2 small]", true},
		{"only one past the budget", []string{"huge"}, views.ClassCurrent, "[]", true},
	} {
		p, err := q.Search(bg, search.Query{Text: "zebra", Sessions: tc.sessions, Filter: search.Filter{Surfaces: []string{tc.surface}}})
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if got := hitSessions(p); got != tc.want || p.Truncated != tc.truncated {
			t.Errorf("%s: %s, truncated %v; want %s, %v", tc.name, got, p.Truncated, tc.want, tc.truncated)
		}
	}

	// The budget is one search's, over all its sessions: two of 60 events do
	// not both fit, and which one is left out follows from the match order.
	writeWith(t, st, unfolded, "long3", append(ctxDrafts("long3", 59), promptDraft(t, "zebra")))
	p := must(q.Search(bg, search.Query{Text: "zebra", Sessions: []string{"small", "long2", "long3"}, Filter: search.Filter{Surfaces: []string{views.ClassCurrent}}}))
	if len(p.Hits) != 2 || !p.Truncated {
		t.Errorf("two sessions sharing the budget: %s, truncated %v; want small and one other, truncated", hitSessions(p), p.Truncated)
	}
}

func hitSessions(p search.Page) string {
	ids := []string{}
	for _, h := range p.Hits {
		ids = append(ids, h.Session)
	}
	slices.Sort(ids)
	return fmt.Sprint(ids)
}

// deleting deletes session "before" as its reader is about to open and "after"
// once it is open: both were there when the search checked who may see them.
type deleting struct{ *sqlite.Store }

func (s deleting) OpenRead(ctx context.Context, id string) (store.Reader, error) {
	if id == "before" {
		if err := s.Delete(ctx, id, store.DeleteOptions{}); err != nil {
			return nil, err
		}
	}
	r, err := s.Store.OpenRead(ctx, id)
	if err == nil && id == "after" {
		err = s.Delete(ctx, id, store.DeleteOptions{})
	}
	return r, err
}

// A session deleted while a surface-filtered search runs is no match and does
// not fail the search.
//
//dsh:test DH-T-VIEW-16
func TestSearchBySurfaceSkipsADeletedSession(t *testing.T) {
	st := must(sqlite.Open(bg, filepath.Join(t.TempDir(), "dsh.db")))
	t.Cleanup(func() { _ = st.Close(bg) })
	for _, id := range []string{"kept", "before", "after"} {
		writeWith(t, st, views.New(), id, []event.Draft{promptDraft(t, "zebra")})
	}
	p, err := query.New(deleting{st}).Search(bg, search.Query{Text: "zebra", Filter: search.Filter{Surfaces: []string{views.ClassCurrent}}})
	if err != nil || hitSessions(p) != "[kept]" || p.Truncated {
		t.Errorf("hits %s, truncated %v, err %v; want kept only, not truncated", hitSessions(p), p.Truncated, err)
	}
}
