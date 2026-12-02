package access_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

type stored struct {
	st  *sqlite.Store
	q   *query.Service
	ws  *workspace.Registry
	ids map[string]string // session id -> workspace id
}

// storedSessions is a sqlite store in a temp home holding s1, s2 in one
// workspace and s3 in another.
func storedSessions(t *testing.T) stored {
	t.Helper()
	ctx := context.Background()
	home := temphome.Dir(t)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.Open(ctx, filepath.Join(home, "dsh.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	ws, err := workspace.Open(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	reg := views.New()
	if _, err := views.RegisterBuiltins(reg); err != nil {
		t.Fatal(err)
	}
	svc := session.NewService(root, st, session.Config{Folder: reg})
	out := stored{st: st, ws: ws, ids: map[string]string{}}
	for name, sids := range map[string][]string{"alpha": {"s1", "s2"}, "beta": {"s3"}} {
		dir := filepath.Join(home, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		w, err := ws.Add(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range sids {
			h, err := svc.Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: id, Cwd: w.Path}})
			if err != nil {
				t.Fatal(err)
			}
			d, err := event.RequestContext.Draft(event.RequestContextPayload{Key: "k", Value: id})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.AppendGroup(ctx, []event.Draft{d}); err != nil {
				t.Fatal(err)
			}
			if err := h.Close(ctx); err != nil {
				t.Fatal(err)
			}
			if err := ws.Attach(ctx, w.ID, session.ID(id)); err != nil {
				t.Fatal(err)
			}
			out.ids[id] = w.ID
		}
	}
	out.q = query.New(st, query.WithWorkspaces(ws))
	return out
}

// Filter applied to query.List over a stored list of three sessions in two
// workspaces keeps all three for the owner and none for a non-owner (TC-03s).
//
//dsh:test DH-T-API-13
func TestFilterOverStoredSessionList(t *testing.T) {
	s := storedSessions(t)
	svc, _ := service(t)
	ctx := context.Background()
	page, err := s.q.List(ctx, query.ListOptions{IncludeBlank: true})
	if err != nil {
		t.Fatal(err)
	}
	id := func(e query.Entry) string { return string(e.ID) }
	keep := func(p access.Principal) []string {
		var ids []string
		for _, e := range access.Keep(svc.Filter(ctx, p, access.ResourceSession), page.Entries, id) {
			ids = append(ids, id(e))
		}
		slices.Sort(ids)
		return ids
	}
	if got := keep(access.OwnerPrincipal()); !slices.Equal(got, []string{"s1", "s2", "s3"}) {
		t.Fatalf("owner sees %v", got)
	}
	if got := keep(access.Principal{Kind: "share", ID: "p1"}); len(got) != 0 {
		t.Fatalf("share principal sees %v", got)
	}
}

// The store resolver resolves a stored session with its workspace and a
// registered workspace; an unknown one of either is ErrUnknown; an Opaque From
// resolves nothing and an On rule with none decides on global.
func TestStoresResolve(t *testing.T) {
	s := storedSessions(t)
	ctx := context.Background()
	res := access.Stores{Sessions: s.q, Workspaces: s.ws}
	params := map[string]string{"sid": "s3", "wid": s.ids["s1"], "mid": "anything"}
	value := func(p string) string { return params[p] }

	rs, err := access.Resolve(ctx, res, access.On(access.Session("sid"), access.Workspace("wid"), access.Opaque("mid")), value)
	// The session's own workspace names the session it was derived from, so a
	// binding on that session covers it; the workspace From's does not.
	want := []access.Resource{{Kind: access.ResourceSession, ID: "s3"}, {Kind: access.ResourceWorkspace, ID: s.ids["s3"], Session: "s3"},
		{Kind: access.ResourceWorkspace, ID: s.ids["s1"]}}
	if err != nil || !slices.Equal(rs, want) {
		t.Fatalf("resolved %v, %v; want %v", rs, err, want)
	}
	for _, r := range []access.Rule{access.On(), access.On(access.Opaque("mid"))} {
		if rs, err := access.Resolve(ctx, res, r, value); err != nil || !slices.Equal(rs, []access.Resource{{Kind: access.ResourceGlobal}}) {
			t.Fatalf("global: %v, %v", rs, err)
		}
	}
	if rs, err := access.Resolve(ctx, res, access.Owner(), value); err != nil || rs != nil {
		t.Fatalf("owner rule: %v, %v", rs, err)
	}
	for name, p := range map[string]map[string]string{
		"unknown session":   {"sid": "s9"},
		"unknown workspace": {"wid": "ws_0000000000000000"},
		"empty parameter":   {},
	} {
		v := func(k string) string { return p[k] }
		rule := access.On(access.Session("sid"))
		if _, ok := p["wid"]; ok {
			rule = access.On(access.Workspace("wid"))
		}
		if _, err := access.Resolve(ctx, res, rule, v); !errors.Is(err, access.ErrUnknown) {
			t.Errorf("%s: %v, want ErrUnknown", name, err)
		}
	}
	if _, err := access.Resolve(ctx, access.Stores{}, access.On(access.Session("sid")), value); !errors.Is(err, access.ErrNoResolver) {
		t.Fatalf("no session reader: %v", err)
	}
	if _, err := access.Resolve(ctx, nil, access.On(access.Workspace("wid")), value); !errors.Is(err, access.ErrNoResolver) {
		t.Fatalf("nil resolver: %v", err)
	}
}

// A session the caller may not see resolves as an unknown one, before any
// decision: archived, in a workspace the caller is not limited to, or deleted.
func TestStoresResolveHidesWhatTheCallerMayNotSee(t *testing.T) {
	s := storedSessions(t)
	ctx := context.Background()
	rule := access.On(access.Session("sid"))
	resolve := func(q *query.Service, id string) error {
		_, err := access.Resolve(ctx, access.Stores{Sessions: q, Workspaces: s.ws}, rule, func(string) string { return id })
		return err
	}
	if err := s.ws.SetArchive(ctx, "s2", workspace.ArchiveArchived); err != nil {
		t.Fatal(err)
	}
	if err := resolve(s.q, "s2"); !errors.Is(err, access.ErrUnknown) {
		t.Errorf("archived session: %v, want ErrUnknown", err)
	}
	limited := query.New(s.st, query.WithWorkspaces(s.ws), query.WithCaller(query.Caller{Projects: []string{s.ids["s1"]}}))
	if err := resolve(limited, "s3"); !errors.Is(err, access.ErrUnknown) {
		t.Errorf("session of another workspace: %v, want ErrUnknown", err)
	}
	if err := resolve(limited, "s1"); err != nil {
		t.Errorf("session of the caller's workspace: %v", err)
	}
	if err := s.st.Delete(ctx, "s1", store.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := resolve(s.q, "s1"); !errors.Is(err, access.ErrUnknown) {
		t.Errorf("deleted session: %v, want ErrUnknown", err)
	}
}
