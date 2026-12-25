package workspaces_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/workspaces"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
)

// newComponentEnv is an empty store served by the mounted component over the
// services of its tree; its default workspace is home.
func newComponentEnv(t *testing.T) *env {
	t.Helper()
	home := t.TempDir()
	st := must(sqlite.Open(bg, filepath.Join(home, "dsh.db")))
	t.Cleanup(func() { _ = st.Close(bg) })
	r := root(t)
	e := &env{root: r, reg: must(workspace.Open(bg, st)), home: home, svc: session.NewService(r, st, session.Config{}), token: owner{}.FormToken()}
	e.agents = agent.NewRegistry(r)

	var origin string
	routes := web.New(web.Config{}, web.Options{
		Origin:   func() string { return origin },
		Resolver: access.Stores{Sessions: query.New(st, query.WithWorkspaces(e.reg)), Workspaces: e.reg},
		Peer:     func(*http.Request) (listen.Peer, bool) { return owner{}, true },
	})
	must(web.Key.Provide(r, routes))
	must(kv.DBKey.Provide(r, kv.DB(st)))
	must(session.StoreKey.Provide(r, store.Store(st)))
	must(agent.Agents.Provide(r, e.agents))
	must(0, must(r.Use(workspaces.Component, workspaces.Config{DocumentsDirectory: home})).Wait())
	e.srv = httptest.NewServer(routes)
	t.Cleanup(e.srv.Close)
	origin = e.srv.URL
	return e
}

// The mounted component tells the tree of each archive once it is confirmed, and of
// each unarchive while its mark is pending. A listener that fails keeps the session
// archived and fails the request (DH-D-XFORGE-2).
func TestComponentAnnouncesArchiveAndUnarchive(t *testing.T) {
	e := newComponentEnv(t)
	h := must(e.svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s1", Cwd: e.home}}))
	t.Cleanup(func() { _ = h.Close(bg) })
	var got []string
	var fail error
	note := func(what string, id session.ID) {
		got = append(got, what+" "+string(id)+" "+string(must(e.reg.Flags(bg, id)).Archive))
	}
	must(workspace.Archived.On(e.root, func(_ *cordis.Context, id session.ID) error {
		note("archived", id)
		return nil
	}))
	must(workspace.Unarchived.On(e.root, func(_ *cordis.Context, a workspace.UnarchivedArgs) error {
		if a.Context == nil {
			t.Error("the unarchive has no context")
		}
		note("unarchived", a.Session)
		return fail
	}))

	steps := []struct {
		name, method string
		fail         error
		status       int
		flag         workspace.ArchiveState
		event        string
	}{
		{"archive", http.MethodPost, nil, http.StatusNoContent, workspace.ArchiveArchived, "archived s1 " + string(workspace.ArchiveArchived)},
		{"unarchive whose listener fails", http.MethodDelete, errors.New("the checkout is not back"), http.StatusInternalServerError, workspace.ArchiveArchived, "unarchived s1 " + string(workspace.ArchivePending)},
		{"unarchive", http.MethodDelete, nil, http.StatusNoContent, workspace.ArchiveNone, "unarchived s1 " + string(workspace.ArchivePending)},
	}
	for _, s := range steps {
		got, fail = nil, s.fail
		if status, body := e.do(t, s.method, "/sessions/s1/archive", nil); status != s.status {
			t.Fatalf("%s = %d %s, want %d", s.name, status, body, s.status)
		}
		if f := e.flags(t); f.Archive != s.flag {
			t.Fatalf("%s left the session %q, want %q", s.name, f.Archive, s.flag)
		}
		if !slices.Equal(got, []string{s.event}) {
			t.Fatalf("%s raised %q, want %q", s.name, got, s.event)
		}
	}
}

// The configured documents folder is the default workspace of a new home.
func TestComponentRegistersTheConfiguredDocumentsDirectory(t *testing.T) {
	e := newComponentEnv(t)
	status, body := e.do(t, http.MethodPost, "/workspaces/default", nil)
	var out struct{ Created bool }
	if err := json.Unmarshal([]byte(body), &out); err != nil || status != http.StatusOK || !out.Created {
		t.Fatalf("default workspace = %d %s (%v), want 200 created", status, body, err)
	}
	if ws := must(e.reg.List(bg)); len(ws) != 1 || filepath.Base(ws[0].Path) != filepath.Base(e.home) {
		t.Fatalf("workspaces = %+v, want only %s", ws, e.home)
	}
}
