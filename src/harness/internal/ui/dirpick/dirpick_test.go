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
	"regexp"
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
	sh   shell.Shell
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
	e.sh = sh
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
		if err := sh.Declare(ctx, shell.Region{Name: shell.RegionNav, Kind: shell.List}); err != nil {
			return err
		}
		if err := sh.Contribute(ctx, dirpick.Entry()); err != nil {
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
	resp, body := e.post(t, "/workspaces", url.Values{"path": {path}}, map[string]string{"Accept": "application/json"})
	return resp.StatusCode, body
}

// post sends form, with the owner's token, as a browser on e's origin would; a
// redirect is answered, not followed.
func (e *env) post(t *testing.T, path string, form url.Values, header map[string]string) (*http.Response, string) {
	t.Helper()
	form.Set(web.TokenField, owner{}.FormToken())
	req, err := http.NewRequest(http.MethodPost, e.srv.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", e.srv.URL)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

// formFields reads the hidden fields of the form with id in page.
func formFields(t *testing.T, page, id string) url.Values {
	t.Helper()
	at := strings.Index(page, `id="`+id+`"`)
	if at < 0 {
		t.Fatalf("no form #%s in %s", id, page)
	}
	form := page[at:]
	form = form[:strings.Index(form, "</form>")]
	v := url.Values{}
	for _, m := range regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`).FindAllStringSubmatch(form, -1) {
		if m[1] != web.TokenField {
			v.Set(m[1], html.UnescapeString(m[2]))
		}
	}
	return v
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

// With no workspace at all the owner's sidebar offers the chooser
// (ui-sidebar-workspace.md §6.2) and its link opens it; a guest's has no entry.
func TestEntryOpensTheChooser(t *testing.T) {
	e := newEnv(t)
	if list, err := e.reg.List(bg); err != nil || len(list) != 0 {
		t.Fatalf("registry lists %+v (%v), want none", list, err)
	}
	nav := e.sh.RenderRegion(bg, ui.Req{Lang: "en", Principal: ui.Principal{Kind: access.KindOwner}}, shell.RegionNav, shell.Scope{}, ui.SafeHTML{}).String()
	m := regexp.MustCompile(`<a id="dirpick-open"[^>]* href="([^"]+)"`).FindStringSubmatch(nav)
	if m == nil || !strings.Contains(nav, "Add a workspace") {
		t.Fatalf("owner's shell.nav = %q, want the chooser entry", nav)
	}
	if status, body := e.get(t, html.UnescapeString(m[1])); status != http.StatusOK || !strings.Contains(body, "<"+dirpick.Tag) || !strings.Contains(body, `data-path="`+html.EscapeString(e.root)+`"`) {
		t.Fatalf("GET %s = %d %s, want the chooser at the configured root", m[1], status, body)
	}
	if nav := e.sh.RenderRegion(bg, ui.Req{Lang: "en", Principal: ui.Principal{Kind: "guest"}}, shell.RegionNav, shell.Scope{}, ui.SafeHTML{}).String(); strings.Contains(nav, "dirpick-open") {
		t.Fatalf("guest's shell.nav = %q, want no chooser entry", nav)
	}
}

// The chooser's own forms, posted as a browser without script: creating a
// folder lands on the chooser opened at it, ready to add; adding it lands on
// the home page with the row stored. Under htmx the add answers HX-Location,
// and a next off this origin is refused before anything is stored.
func TestFormsReturnToTheProduct(t *testing.T) {
	e := newEnv(t)
	browser := map[string]string{"Accept": "text/html,application/xhtml+xml"}
	_, page := e.get(t, dirpick.ViewPath+"?path="+url.QueryEscape(e.root))

	create := formFields(t, page, "dirpick-new")
	create.Set("name", "fresh")
	resp, body := e.post(t, "/directories", create, browser)
	fresh := filepath.Join(e.root, "fresh")
	want := dirpick.ViewPath + "?path=" + url.QueryEscape(fresh)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != want {
		t.Fatalf("directory.create from the chooser = %d %q %s, want 303 to %s", resp.StatusCode, resp.Header.Get("Location"), body, want)
	}
	if fi, err := os.Stat(fresh); err != nil || !fi.IsDir() {
		t.Fatalf("fresh not made: %v", err)
	}
	status, page := e.get(t, resp.Header.Get("Location"))
	add := formFields(t, page, "dirpick-add")
	if status != http.StatusOK || add.Get("path") != fresh {
		t.Fatalf("chooser after create = %d, add form %v, want fresh selectable", status, add)
	}

	bad := url.Values{"path": {fresh}, "next": {"//evil.example/"}}
	if resp, body := e.post(t, "/workspaces", bad, browser); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("workspace.add with an off-origin next = %d %s, want 400", resp.StatusCode, body)
	}
	if list, _ := e.reg.List(bg); len(list) != 0 {
		t.Fatalf("refused next stored %+v", list)
	}

	resp, body = e.post(t, "/workspaces", add, browser)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("workspace.add without script = %d %q %s, want 303 to /", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	if list, err := e.reg.List(bg); err != nil || len(list) != 1 || list[0].Path != fresh {
		t.Fatalf("registry lists %+v (%v), want fresh", list, err)
	}

	add.Set("path", filepath.Join(e.root, "proj"))
	resp, body = e.post(t, "/workspaces", add, map[string]string{"HX-Request": "true"})
	if resp.StatusCode != http.StatusNoContent || resp.Header.Get("HX-Location") != "/" {
		t.Fatalf("workspace.add under htmx = %d HX-Location %q %s, want home", resp.StatusCode, resp.Header.Get("HX-Location"), body)
	}
	if status, body := e.add(t, filepath.Join(e.root, "notes.txt")); status != http.StatusUnprocessableEntity || !strings.HasPrefix(strings.TrimSpace(body), "{") {
		t.Fatalf("JSON workspace.add of the file = %d %s, want the JSON problem", status, body)
	}
}
