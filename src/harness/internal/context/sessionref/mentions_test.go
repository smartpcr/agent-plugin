package sessionref_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/sessionref"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/search"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// DH-D-CONTEXT-12 over a temp home's SQLite store and its FTS5 index: a word
// that occurs only in a session's messages finds it, one row per session; a
// session already offered by title is not offered again; a session the caller
// may not see is never offered; a store without an index offers none.
//
//dsh:test DH-T-CONTEXT-26
func TestBodyMatchesFindSessionsByWordsOfTheirMessages(t *testing.T) {
	ctx := context.Background()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	st, err := sqlite.OpenHome(ctx, temphome.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	svc := session.NewService(root, st, session.Config{})
	for id, talk := range map[string][]string{
		"sa":  {"deploy", "done"},
		"sb":  {"check the logs", "we deploy on friday", "the deploy failed"},
		"sc":  {"unrelated", "nothing here"},
		"hid": {"notes", "deploy now"},
	} {
		h, err := svc.Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: id}})
		if err != nil {
			t.Fatal(err)
		}
		var ds []event.Draft
		for i, s := range talk {
			var d event.Draft
			if i%2 == 0 {
				d, err = event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: userMsg(t, fmt.Sprintf("%s-u%d", id, i), "cli", s)})
			} else {
				d, err = event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: assistantMsg(t, s)})
			}
			if err != nil {
				t.Fatal(err)
			}
			ds = append(ds, d)
		}
		if _, err := h.AppendGroup(ctx, ds); err != nil {
			t.Fatal(err)
		}
		if err := h.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	marks := workspace.NewMemoryMarks()
	if err := marks.SetArchive(ctx, "hid", workspace.ArchiveArchived); err != nil {
		t.Fatal(err)
	}
	q := query.New(st, query.WithMarks(marks))
	ids := func(c query.Caller, offered func(session.ID) bool) map[session.ID]string {
		t.Helper()
		ms, err := sessionref.BodyMatches(ctx, q.As(c), "deploy", offered)
		if err != nil {
			t.Fatal(err)
		}
		out := map[session.ID]string{}
		for _, m := range ms {
			if _, dup := out[m.ID]; dup {
				t.Fatalf("%s is offered twice: %+v", m.ID, ms)
			}
			out[m.ID] = m.Title
		}
		return out
	}
	byTitle := func(id session.ID) bool { return id == "sa" }
	if got := ids(query.Viewer(), byTitle); len(got) != 1 || got["sb"] != "check the logs" {
		t.Fatalf("viewer, sa offered by title: %v, want only sb titled by its first prompt", got)
	}
	if got := ids(query.Viewer(), nil); len(got) != 2 || got["sa"] != "deploy" || got["sb"] == "" {
		t.Fatalf("viewer: %v, want sa and sb", got)
	}
	if got := ids(query.Operator(), byTitle); len(got) != 2 || got["hid"] != "notes" {
		t.Fatalf("operator: %v, want sb and the archived session", got)
	}
	if ms, err := sessionref.BodyMatches(ctx, query.New(memstore.New()), "deploy", nil); err != nil || ms != nil {
		t.Fatalf("a store without an index: %v, %v", ms, err)
	}
}

// BodyMatches offers nothing for blank text or without a query service, and at
// most MaxBodyMatches sessions however many match.
//
//dsh:test DH-T-CONTEXT-26
func TestBodyMatchesAreBounded(t *testing.T) {
	ctx := context.Background()
	if got := (sessionref.Contributor{}).Name(); got != request.KindSessionReference {
		t.Fatalf("Name = %q, want %q", got, request.KindSessionReference)
	}
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	st, err := sqlite.OpenHome(ctx, temphome.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	svc := session.NewService(root, st, session.Config{})
	for i := range sessionref.MaxBodyMatches + 2 {
		id := fmt.Sprintf("s%02d", i)
		h, err := svc.Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: id}})
		if err != nil {
			t.Fatal(err)
		}
		d, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: userMsg(t, id+"-u0", "cli", "deploy the build")})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.Append(ctx, d); err != nil {
			t.Fatal(err)
		}
		if err := h.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	q := query.New(st).As(query.Viewer())
	for _, tc := range []struct {
		svc  *query.Service
		text string
	}{{nil, "deploy"}, {q, "  "}} {
		if ms, err := sessionref.BodyMatches(ctx, tc.svc, tc.text, nil); err != nil || ms != nil {
			t.Errorf("BodyMatches(%v, %q) = %v, %v; want none", tc.svc != nil, tc.text, ms, err)
		}
	}
	ms, err := sessionref.BodyMatches(ctx, q, "deploy", nil)
	if err != nil || len(ms) != sessionref.MaxBodyMatches {
		t.Fatalf("%d body matches, %v; want %d of %d", len(ms), err, sessionref.MaxBodyMatches, sessionref.MaxBodyMatches+2)
	}
}

// Sessions the caller skips (offered by title, or refused by the menu's access
// check) never hide an eligible body match: one ranked below a whole search
// page of skipped sessions is still offered, from the next page.
//
//dsh:test DH-T-CONTEXT-26
func TestBodyMatchesFollowPagesPastSkippedSessions(t *testing.T) {
	ctx := context.Background()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	st, err := sqlite.OpenHome(ctx, temphome.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	svc := session.NewService(root, st, session.Config{})
	say := func(id, text string) {
		t.Helper()
		h, err := svc.Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: id}})
		if err != nil {
			t.Fatal(err)
		}
		d, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: userMsg(t, id+"-u0", "cli", text)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.Append(ctx, d); err != nil {
			t.Fatal(err)
		}
		if err := h.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// Two occurrences rank every skipped session above the eligible one.
	const skipped = search.MaxLimit + 1
	for i := range skipped {
		say(fmt.Sprintf("x%03d", i), "deploy deploy")
	}
	say("ok", "deploy once")
	refused := func(id session.ID) bool { return strings.HasPrefix(string(id), "x") }
	ms, err := sessionref.BodyMatches(ctx, query.New(st).As(query.Viewer()), "deploy", refused)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 1 || ms[0].ID != "ok" || ms[0].Title != "deploy once" {
		t.Fatalf("body matches %+v; want only ok, ranked below %d skipped sessions", ms, skipped)
	}
}
