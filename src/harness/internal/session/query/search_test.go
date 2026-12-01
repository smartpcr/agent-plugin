package query_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/search"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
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
