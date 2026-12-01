package tools_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

var bg = context.Background()

// fake is an in-memory query that answers with every session, whoever asks,
// keyset-paged by index: the tool alone must keep a caller to its principal.
type fake struct {
	entries []query.Entry
	asked   []int
}

func (f *fake) list(_ context.Context, _ query.Caller, o query.ListOptions) (query.Page, error) {
	from := 0
	if o.Cursor != "" {
		from, _ = strconv.Atoi(o.Cursor)
	}
	f.asked = append(f.asked, o.Limit)
	to := min(from+o.Limit, len(f.entries))
	p := query.Page{Entries: f.entries[from:to]}
	if to < len(f.entries) {
		p.Next = strconv.Itoa(to)
	}
	return p, nil
}

// principals: agent "a" sees workspace wsA, agent "b" wsB, any other nothing.
func principals(_ context.Context, run htools.Run) (query.Caller, error) {
	switch run.Agent.Session {
	case "a":
		return query.Caller{Projects: []string{"wsA"}}, nil
	case "b":
		return query.Caller{Projects: []string{"wsB"}}, nil
	}
	return query.Caller{}, nil
}

func as(id string) htools.Run { return htools.Run{Agent: agent.Ref{Session: session.ID(id)}} }

func clock() time.Time { return time.Unix(1_700_000_000, 0) }

// Scenario "Listing is bounded and scoped" (Stage 2.3): 300 sessions of two
// principals; list_session for A with page size 50 returns 50 of A's sessions
// and a cursor, none of B's, and paging on lists all 150 of A's once.
//
//dsh:test DH-T-VIEW-18
func TestListSessionIsBoundedAndScoped(t *testing.T) {
	f := &fake{}
	for i := range 300 {
		ws := []string{"wsA", "wsB"}[i%2]
		f.entries = append(f.entries, query.Entry{ID: session.ID(fmt.Sprintf("%s-%03d", ws, i)), Workspace: ws,
			Summary: views.ListSummary{Preview: "p"}})
	}
	seen := map[session.ID]bool{}
	in := tools.SessionIn{Limit: 50}
	var asOf time.Time
	for page := 0; ; page++ {
		out, err := tools.RunSessions(bg, f.list, principals, clock, in, as("a"))
		if err != nil {
			t.Fatal(err)
		}
		if page == 0 && (len(out.Items) != 50 || out.NextCursor == "") {
			t.Fatalf("first page: %d items, cursor %q; want 50 and a cursor", len(out.Items), out.NextCursor)
		}
		if page > 0 && !out.AsOf.Equal(asOf) {
			t.Fatalf("page %d as of %v, want the first page's %v", page, out.AsOf, asOf)
		}
		asOf = out.AsOf
		for _, it := range out.Items {
			if it.WorkspaceID != "wsA" || seen[session.ID(it.ID)] {
				t.Fatalf("page %d listed %s of %s", page, it.ID, it.WorkspaceID)
			}
			seen[session.ID(it.ID)] = true
		}
		if out.NextCursor == "" {
			break
		}
		in.Cursor = out.NextCursor
	}
	if len(seen) != 150 {
		t.Fatalf("listed %d of A's 150 sessions", len(seen))
	}
	for _, n := range f.asked {
		if n > 50 {
			t.Fatalf("asked the query for %d, more than the page", n)
		}
	}

	for name, tc := range map[string]struct {
		in   tools.SessionIn
		as   string
		want int
	}{
		"limit clamped":       {tools.SessionIn{Limit: 500}, "b", query.MaxLimit},
		"default limit":       {tools.SessionIn{}, "b", query.DefaultLimit},
		"no principal":        {tools.SessionIn{}, "x", 0},
		"other's workspace":   {tools.SessionIn{WorkspaceID: "wsB"}, "a", 0},
		"archived only":       {tools.SessionIn{Archived: true}, "a", 0},
		"own workspace named": {tools.SessionIn{WorkspaceID: "wsA", Limit: 3}, "a", 3},
	} {
		out, err := tools.RunSessions(bg, f.list, principals, clock, tc.in, as(tc.as))
		if err != nil || len(out.Items) != tc.want {
			t.Errorf("%s: %d items, err %v; want %d", name, len(out.Items), err, tc.want)
		}
	}
	if _, err := tools.RunSessions(bg, f.list, principals, clock, tools.SessionIn{Cursor: "junk"}, as("a")); !errors.Is(err, &htools.Error{Code: htools.CodeInvalidArguments}) {
		t.Fatalf("bad cursor = %v", err)
	}
}

// Subagent, blank and hidden sessions stay out unless asked for and allowed.
func TestListSessionFilters(t *testing.T) {
	f := &fake{entries: []query.Entry{
		{ID: "sub", Header: store.Header{Origin: "subagent"}},
		{ID: "blank", Summary: views.ListSummary{Blank: true}},
		{ID: "pending", Summary: views.ListSummary{Blank: true}, SummaryState: views.Pending},
		{ID: "arch", Flags: workspace.Flags{Archive: workspace.ArchiveArchived}},
		{ID: "ok"},
	}}
	ids := func(c query.Caller, in tools.SessionIn) string {
		out, err := tools.RunSessions(bg, f.list, func(context.Context, htools.Run) (query.Caller, error) { return c, nil }, clock, in, as("a"))
		if err != nil {
			t.Fatal(err)
		}
		var s []string
		for _, it := range out.Items {
			s = append(s, it.ID+"/"+it.TitleState)
		}
		return fmt.Sprint(s)
	}
	for _, tc := range []struct {
		c    query.Caller
		in   tools.SessionIn
		want string
	}{
		{query.Viewer(), tools.SessionIn{}, "[pending/pending ok/current]"},
		{query.Viewer(), tools.SessionIn{IncludeBlank: true}, "[blank/current pending/pending ok/current]"},
		{query.Viewer(), tools.SessionIn{Archived: true}, "[]"},
		{query.Operator(), tools.SessionIn{Archived: true}, "[arch/current]"},
	} {
		if got := ids(tc.c, tc.in); got != tc.want {
			t.Errorf("%+v %+v: %s, want %s", tc.c, tc.in, got, tc.want)
		}
	}
}

//dsh:test DH-T-VIEW-18
func TestListWorkspaceIsBoundedAndScoped(t *testing.T) {
	var all []workspace.Workspace
	for i := range 5 {
		all = append(all, workspace.Workspace{ID: fmt.Sprintf("ws%d", i), Position: 4 - i})
	}
	all = append(all, workspace.Workspace{ID: "wsA", Position: 9}, workspace.Workspace{ID: "wsB", Position: 10})
	list := func(context.Context) ([]workspace.Workspace, error) { return all, nil }
	viewer := func(context.Context, htools.Run) (query.Caller, error) { return query.Viewer(), nil }
	var got []string
	in := tools.WorkspaceIn{Limit: 2}
	for {
		out, err := tools.RunWorkspaces(bg, list, viewer, in, as("v"))
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Items) > 2 {
			t.Fatalf("page of %d", len(out.Items))
		}
		for _, w := range out.Items {
			got = append(got, w.ID)
		}
		if out.NextCursor == "" {
			break
		}
		in.Cursor = out.NextCursor
	}
	if fmt.Sprint(got) != "[ws4 ws3 ws2 ws1 ws0 wsA wsB]" {
		t.Fatalf("viewer paged %v", got)
	}
	out, err := tools.RunWorkspaces(bg, list, principals, tools.WorkspaceIn{}, as("a"))
	if err != nil || len(out.Items) != 1 || out.Items[0].ID != "wsA" {
		t.Fatalf("principal A sees %+v, err %v; want wsA only", out.Items, err)
	}
	if out, _ := tools.RunWorkspaces(bg, list, nil, tools.WorkspaceIn{}, as("a")); len(out.Items) != 0 {
		t.Fatalf("no policy sees %+v", out.Items)
	}
}

func TestDeclarationsRegister(t *testing.T) {
	for _, d := range tools.Declare(nil, nil, nil, nil) {
		if err := d.Err(); err != nil {
			t.Fatalf("%s: %v", d.Name(), err)
		}
		if !htools.Known(d.Name()) {
			t.Fatalf("%s is not a known tool name", d.Name())
		}
	}
}
