package dirpick_test

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/workspaces"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/dirpick"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

var bg = context.Background()

type owner struct{}

func (owner) ID() string                  { return "p1" }
func (owner) Principal() access.Principal { return access.OwnerPrincipal() }
func (owner) Context() context.Context    { return bg }
func (owner) FormToken() string           { return "form-p1" }

// threeLevels is a window of /srv/proj/app: two ancestors above it, two of its
// folders (one hidden) and more past them.
var threeLevels = dirbrowse.Listing{
	Path:      "/srv/proj/app",
	Parent:    "/srv/proj",
	Ancestors: []string{"/srv", "/srv/proj"},
	Entries: []dirbrowse.Entry{
		{Name: ".cache", Path: "/srv/proj/app/.cache", Hidden: true},
		{Name: "cmd", Path: "/srv/proj/app/cmd"},
	},
	Window: dirbrowse.Window{Limit: 2},
	More:   true,
}

// Without script the chooser at a three-level path, in en and zh, equals the
// committed testdata/chooser.golden: a link per breadcrumb, a plain path form
// and the add and new-folder forms (TC-08g).
func TestChooserGolden(t *testing.T) {
	var b strings.Builder
	for _, lang := range ui.Langs {
		h, err := dirpick.HTML(ui.Req{Lang: lang, Principal: ui.Principal{Kind: "owner", ID: "p1"}, FormToken: "form-p1"},
			dirpick.Chooser{Token: "form-p1", Listing: threeLevels})
		if err != nil {
			t.Fatal(err)
		}
		if err := kit.Lint(string(h.HTML())); err != nil {
			t.Errorf("%s: %v", lang, err)
		}
		fmt.Fprintf(&b, "-- %s --\n%s\n", lang, h.HTML())
	}
	golden.Assert(t, "chooser", []byte(b.String()))
}

// The breadcrumbs are a link per folder from the root down, the listed folder
// marked current; at the roots there is only the roots link and no add form.
func TestCrumbsAndRoots(t *testing.T) {
	c := dirpick.Chooser{Listing: threeLevels}
	var got []string
	for _, cr := range c.Crumbs() {
		got = append(got, fmt.Sprintf("%s=%s:%v", cr.Name, c.Href(cr.Path), cr.Current))
	}
	want := "srv=/directories/choose?path=%2Fsrv:false proj=/directories/choose?path=%2Fsrv%2Fproj:false app=/directories/choose?path=%2Fsrv%2Fproj%2Fapp:true"
	if strings.Join(got, " ") != want {
		t.Fatalf("crumbs = %v, want %s", got, want)
	}
	if h := c.MoreHref(); h != "/directories/choose?offset=2&path=%2Fsrv%2Fproj%2Fapp" {
		t.Fatalf("more = %s", h)
	}
	roots := dirpick.Chooser{Listing: dirbrowse.Listing{Entries: []dirbrowse.Entry{{Name: "srv", Path: "/srv"}}}}
	h, err := dirpick.HTML(ui.Req{Lang: "en"}, roots)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(h.HTML()); len(roots.Crumbs()) != 0 || strings.Contains(s, "dirpick-add") || !strings.Contains(s, `aria-current="location"`) {
		t.Fatalf("roots chooser = %s", s)
	}
}

// env is the chooser, inside its island, and the workspace routes on one table over a temp tree
// under a configured root and a temp home's registry.
type env struct {
	srv  *httptest.Server
	reg  *workspace.Registry
	root string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	tree := t.TempDir()
	if err := os.Mkdir(filepath.Join(tree, "proj"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, "notes.txt"), []byte("notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(tree)
	if err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.Open(bg, temphome.New(t).DB())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(bg) })
	reg, err := workspace.Open(bg, st)
	if err != nil {
		t.Fatal(err)
	}
	b, err := local.New(local.Options{Config: dirbrowse.Config{Roots: []string{resolved}}})
	if err != nil {
		t.Fatal(err)
	}
	browser := func() (dirbrowse.Browser, bool) { return b, true }
	e := &env{reg: reg, root: resolved}
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return e.srv.URL },
		Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true }})
	sh := shell.New(shell.WithRoutes(routes))
	f, err := testkit.Tree(t).Apply("routes", func(ctx *cordis.Context) error {
		if _, err := routes.Handle(ctx, workspaces.Routes(workspaces.Deps{
			Workspaces: func(context.Context) (*workspace.Registry, error) { return reg, nil },
			Browser:    browser,
		})...); err != nil {
			return err
		}
		if err := sh.AddIsland(ctx, dirpick.Island()); err != nil {
			return err
		}
		_, err := routes.Handle(ctx, dirpick.Routes(browser, sh, t.Logf)...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Dispose)
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	e.srv = httptest.NewServer(routes)
	t.Cleanup(e.srv.Close)
	return e
}

func (e *env) get(t *testing.T, path string) (int, string) {
	t.Helper()
	resp, err := http.Get(e.srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func (e *env) add(t *testing.T, path string) (int, string) {
	t.Helper()
	form := url.Values{"path": {path}, web.TokenField: {owner{}.FormToken()}}
	req, err := http.NewRequest(http.MethodPost, e.srv.URL+"/workspaces", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", e.srv.URL)
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// The owner browses from the root to proj and adds it with workspace.add: the
// workspace is stored and listed. The file beside it is no folder to open
// (directory.browse's 404) and adding it is refused 422 with no row stored
// (TC-06s).
func TestAddRealDirectory(t *testing.T) {
	e := newEnv(t)
	proj := filepath.Join(e.root, "proj")
	notes := filepath.Join(e.root, "notes.txt")

	status, body := e.get(t, dirpick.ViewPath+"?path="+url.QueryEscape(e.root))
	if status != http.StatusOK || !strings.Contains(body, "<"+dirpick.Tag) || !strings.Contains(body, url.QueryEscape(proj)) || strings.Contains(body, "notes.txt") {
		t.Fatalf("chooser at the root = %d %s, want 200 listing proj only", status, body)
	}
	status, body = e.get(t, dirpick.ViewPath+"?path="+url.QueryEscape(proj))
	if status != http.StatusOK || !strings.Contains(body, `name="path" value="`+proj+`"`) {
		t.Fatalf("chooser at proj = %d %s, want 200 with proj in the add form", status, body)
	}
	if status, body := e.add(t, proj); status != http.StatusOK {
		t.Fatalf("workspace.add proj = %d %s", status, body)
	}
	list, err := e.reg.List(bg)
	if err != nil || len(list) != 1 || list[0].Path != proj {
		t.Fatalf("after adding proj the registry lists %+v (%v), want %s", list, err, proj)
	}

	if status, body := e.get(t, dirpick.ViewPath+"?path="+url.QueryEscape(notes)); status != http.StatusNotFound || !strings.Contains(body, html.EscapeString(ui.Req{Lang: "en"}.T(msg.WorkspacesDirectoryNotFound))) {
		t.Fatalf("chooser at the file = %d %s, want 404 with the catalogued refusal", status, body)
	}
	if status, body := e.add(t, notes); status != http.StatusUnprocessableEntity {
		t.Fatalf("workspace.add of the file = %d %s, want 422", status, body)
	}
	if list, err := e.reg.List(bg); err != nil || len(list) != 1 {
		t.Fatalf("after the refused file the registry lists %+v (%v), want proj only", list, err)
	}
	if status, body := e.get(t, dirpick.ModulePath); status != http.StatusOK || !strings.Contains(body, "extends HTMLElement") {
		t.Fatalf("island module = %d %q", status, body)
	}
}
