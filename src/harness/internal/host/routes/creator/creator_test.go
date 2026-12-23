package creator_test

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/creator"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
)

const origin = "http://dsh.test"

var bg = context.Background()

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return bg }
func (peer) FormToken() string             { return "form-1" }

type commands struct {
	conversation.Commands
	sessions session.Service
	created  []conversation.CreateRequest
	fail     error
}

func (c *commands) Create(_ context.Context, r conversation.CreateRequest) (conversation.Created, error) {
	c.created = append(c.created, r)
	if c.fail != nil {
		return conversation.Created{}, c.fail
	}
	h, err := c.sessions.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "new-1", Cwd: r.Workspace}})
	if err != nil {
		return conversation.Created{}, err
	}
	return conversation.Created{Session: "new-1"}, h.Close(bg)
}

type env struct {
	root   *cordis.Context
	routes *web.Routes
	cmds   *commands
	reg    *workspace.Registry
	drafts *composer.Store
}

// newEnv is the component on a tree whose preset registry declares presets.
func newEnv(t *testing.T, who access.Principal, presets ...string) *env {
	t.Helper()
	root := testkit.Tree(t)
	st, err := sqlite.Open(bg, filepath.Join(t.TempDir(), "dsh.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(bg) })
	e := &env{root: root, cmds: &commands{sessions: session.NewService(root, st, session.Config{})}, drafts: composer.NewMemory()}
	if e.reg, err = workspace.Open(bg, st); err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Build([]catalog.Item{{Name: "session.scope", Component: scope.Component}})
	if err != nil {
		t.Fatal(err)
	}
	reg, err := agentpreset.New(root, agentpreset.Options{Catalogue: cat, Scopes: scope.NewTable(root), Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	var decls []agentpreset.Declaration
	for _, p := range presets {
		decls = append(decls, agentpreset.Declaration{ID: p})
	}
	if err := reg.Load(agentpreset.Config{Default: presets[0]}, decls); err != nil {
		t.Fatal(err)
	}
	e.routes = web.New(web.Config{}, web.Options{Origin: func() string { return origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return peer{who}, true }})
	for _, err := range []error{
		func() error { _, err := agentpreset.Key.Provide(root, reg); return err }(),
		func() error { _, err := web.Key.Provide(root, e.routes); return err }(),
		func() error { _, err := kv.DBKey.Provide(root, kv.DB(st)); return err }(),
		func() error { _, err := conversation.Key.Provide(root, conversation.Commands(e.cmds)); return err }(),
		func() error { _, err := composer.Key.Provide(root, e.drafts); return err }(),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	f, err := root.Use(creator.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) add(t *testing.T) workspace.Workspace {
	t.Helper()
	w, err := e.reg.Add(bg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func (e *env) post(workspaceID string) *httptest.ResponseRecorder {
	form := url.Values{"_token": {"form-1"}, "workspace": {workspaceID}}
	rq := httptest.NewRequest(http.MethodPost, origin+"/plugins/create", strings.NewReader(form.Encode()))
	rq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rq.Header.Set("Origin", origin)
	rec := httptest.NewRecorder()
	e.routes.ServeHTTP(rec, rq)
	return rec
}

func TestCreateOpensACreatorSessionWithADraft(t *testing.T) {
	e := newEnv(t, access.OwnerPrincipal(), "standard", creator.Preset)
	e.add(t)
	b := e.add(t)
	rec := e.post(b.ID)
	if rec.Code >= 400 || rec.Header().Get("Location") != "/sessions/new-1" {
		t.Fatalf("%d to %q: %s", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	if len(e.cmds.created) != 1 || e.cmds.created[0].Preset != "creator" || e.cmds.created[0].Workspace != b.Path {
		t.Errorf("created %+v, want preset creator in %s", e.cmds.created, b.Path)
	}
	if d, err := e.drafts.Get(bg, access.OwnerPrincipal(), "new-1"); err != nil || d.Text != "Create a plugin that " {
		t.Errorf("draft %+v, %v", d, err)
	}
}

func TestCreateRefusals(t *testing.T) {
	e := newEnv(t, access.OwnerPrincipal(), creator.Preset)
	if rec := e.post(""); rec.Code != http.StatusConflict {
		t.Errorf("with no workspace: %d", rec.Code)
	}
	e.add(t)
	if rec := e.post("nope"); rec.Code != http.StatusConflict {
		t.Errorf("an unknown workspace: %d", rec.Code)
	}
	if len(e.cmds.created) != 0 {
		t.Errorf("a refused create created %+v", e.cmds.created)
	}
	e.cmds.fail = errors.New("no model")
	if rec := e.post(""); rec.Code != http.StatusInternalServerError {
		t.Errorf("a failed create: %d", rec.Code)
	}
	for _, c := range []struct {
		err    error
		status int
	}{
		{fmt.Errorf("create: %w", agentpreset.ErrInvalid), http.StatusUnprocessableEntity},
		{fmt.Errorf("create: %w", &llm.UnknownRouteError{ID: "nope-1"}), http.StatusBadRequest},
	} {
		e.cmds.fail = c.err
		rec, detail := e.post(""), conversation.ProblemOf(c.err, "en").Detail
		if rec.Code != c.status || !strings.Contains(html.UnescapeString(rec.Body.String()), detail) {
			t.Errorf("%v: %d %s, want %d with %q", c.err, rec.Code, rec.Body, c.status, detail)
		}
	}
	lan := newEnv(t, access.Principal{Kind: "guest", ID: "lan"}, creator.Preset)
	lan.add(t)
	if rec := lan.post(""); rec.Code != http.StatusForbidden || len(lan.cmds.created) != 0 {
		t.Errorf("a LAN principal: %d, created %+v", rec.Code, lan.cmds.created)
	}
}

func TestNoRouteWithoutTheCreatorPreset(t *testing.T) {
	e := newEnv(t, access.OwnerPrincipal(), "standard")
	e.add(t)
	if rec := e.post(""); len(e.routes.List()) != 0 || rec.Code != http.StatusNotFound || len(e.cmds.created) != 0 {
		t.Errorf("%d routes, the post answers %d, created %+v", len(e.routes.List()), rec.Code, e.cmds.created)
	}

	// On a host the preset is an entry of its own, declared after this one loaded.
	reg, _ := agentpreset.Key.Lookup(e.root)
	f, err := e.root.Apply("preset.creator", func(ctx *cordis.Context) error {
		return reg.Declare(ctx, agentpreset.Declaration{ID: creator.Preset})
	})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	if rec := e.post(""); len(e.routes.List()) != 1 || rec.Header().Get("Location") != "/sessions/new-1" {
		t.Errorf("with the preset declared later: %d routes, the post answers %d", len(e.routes.List()), rec.Code)
	}
}
