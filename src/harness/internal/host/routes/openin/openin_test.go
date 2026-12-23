package openin_test

import (
	"context"
	"fmt"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/openpath"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/openin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (peer) FormToken() string             { return "form-1" }

// allowAll is a registered policy that allows every principal everything.
type allowAll struct{ access.Service }

func (allowAll) Decide(context.Context, access.Principal, string, []access.Resource) access.Decision {
	return access.Decision{Allowed: true}
}
func (allowAll) Allows(context.Context, access.Principal, string, access.Resource) bool { return true }

type anyWorkspace struct{}

func (anyWorkspace) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	return []access.Resource{{Kind: "workspace", ID: v}}, nil
}

type running struct{}

func (running) Exited() <-chan struct{} { return nil }
func (running) ExitCode() int           { return -1 }

// host is the component over a real opener whose starter records.
type host struct {
	srv     *httptest.Server
	routes  *web.Routes
	w       string
	started []subprocess.Spec
}

func newHost(t *testing.T, who access.Principal, acc access.Service, local bool) *host {
	t.Helper()
	dir, err := workspace.Resolve(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &host{w: filepath.Join(dir, "w")}
	exe := filepath.Join(dir, "editor.exe")
	if err := os.MkdirAll(filepath.Join(h.w, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	s := openpath.New(openpath.Options{
		Config: openpath.Config{LaunchWatch: 1}, Local: func() bool { return local }, GOOS: "linux", Environ: []string{"DISPLAY=:0"},
		Catalogue: []openpath.Entry{{App: openpath.App{ID: "editor", Label: "Editor", Kind: openpath.Editor}, Files: []string{exe}}},
		Workspaces: func(context.Context) ([]workspace.Workspace, error) {
			return []workspace.Workspace{{ID: "w1", Path: h.w}, {ID: "w2", Path: filepath.Join(h.w, "sub")}}, nil
		},
		Start: func(_ context.Context, s subprocess.Spec) (openpath.Process, error) {
			h.started = append(h.started, s)
			return running{}, nil
		},
	})
	root := testkit.Tree(t)
	var origin string
	h.routes = web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: anyWorkspace{}, Access: acc,
		Peer: func(*http.Request) (listen.Peer, bool) { return peer{who}, true }})
	if _, err := openpath.Key.Provide(root, s); err != nil {
		t.Fatal(err)
	}
	if _, err := web.Key.Provide(root, h.routes); err != nil {
		t.Fatal(err)
	}
	f, err := root.Use(openin.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	h.srv = httptest.NewServer(h.routes)
	t.Cleanup(h.srv.Close)
	origin = h.srv.URL
	return h
}

func (h *host) do(t *testing.T, method, path string, form url.Values) (int, string) {
	t.Helper()
	var body io.Reader
	if form != nil {
		form.Set("_token", "form-1")
		body = strings.NewReader(form.Encode())
	}
	rq, err := http.NewRequest(method, h.srv.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	rq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rq.Header.Set("Origin", h.srv.URL)
	rq.Header.Set("HX-Request", "true")
	resp, err := h.srv.Client().Do(rq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestRoutesGolden(t *testing.T) {
	var b strings.Builder
	for _, in := range newHost(t, access.OwnerPrincipal(), nil, true).routes.List() {
		from := []string{}
		for _, f := range in.Access.From() {
			from = append(from, f.Kind().String()+":"+f.Param())
		}
		fmt.Fprintf(&b, "%s %s %s kind=%s access=%s(%s) guard=owner\n", in.Name, in.Method, in.Pattern, in.Kind, in.Access.Kind(), strings.Join(from, ","))
	}
	golden.Assert(t, "routes", b.String())
}

func TestOwnerListsAndOpens(t *testing.T) {
	h := newHost(t, access.OwnerPrincipal(), nil, true)
	if code, body := h.do(t, http.MethodGet, "/open-in", nil); code != http.StatusOK || body != `[{"id":"editor","label":"Editor","kind":"editor"}]` {
		t.Errorf("list %d %s", code, body)
	}
	code, body := h.do(t, http.MethodPost, "/workspaces/w1/open-in/editor", url.Values{})
	if code != http.StatusOK || !strings.Contains(body, "Editor") {
		t.Fatalf("open %d %s", code, body)
	}
	if len(h.started) != 1 || !h.started[0].Detach || h.started[0].Argv[len(h.started[0].Argv)-1] != h.w {
		t.Errorf("started %+v", h.started)
	}
}

// A refusal names its reason and starts nothing. sub is a workspace of its own,
// so w1's address does not open it.
func TestRefusals(t *testing.T) {
	h := newHost(t, access.OwnerPrincipal(), nil, true)
	for name, c := range map[string]struct {
		path, dir string
		code      int
	}{
		"unregistered path":   {"/workspaces/w1/open-in/editor", filepath.Dir(h.w), http.StatusUnprocessableEntity},
		"another workspace":   {"/workspaces/w1/open-in/editor", filepath.Join(h.w, "sub"), http.StatusUnprocessableEntity},
		"unknown workspace":   {"/workspaces/nope/open-in/editor", "", http.StatusUnprocessableEntity},
		"unknown application": {"/workspaces/w1/open-in/sh", "", http.StatusNotFound},
	} {
		if code, body := h.do(t, http.MethodPost, c.path, url.Values{"path": {c.dir}}); code != c.code {
			t.Errorf("%s: %d %s, want %d", name, code, body, c.code)
		}
	}
	if len(h.started) != 0 {
		t.Errorf("a refused open started %+v", h.started)
	}
}

// A LAN or viewer principal is refused by the default access, and by the
// route's own guard under a policy that allows everything.
func TestLANPrincipalRefused(t *testing.T) {
	for name, acc := range map[string]access.Service{"owner only": nil, "allow all": allowAll{}} {
		for _, kind := range []access.Principal{{Kind: "guest", ID: "lan"}, {Kind: "viewer", ID: "v"}} {
			h := newHost(t, kind, acc, true)
			if code, body := h.do(t, http.MethodPost, "/workspaces/w1/open-in/editor", url.Values{}); code != http.StatusForbidden {
				t.Errorf("%s, %s: open %d %s", name, kind.Kind, code, body)
			}
			if code, _ := h.do(t, http.MethodGet, "/open-in", nil); code != http.StatusForbidden {
				t.Errorf("%s, %s: list %d", name, kind.Kind, code)
			}
			if len(h.started) != 0 {
				t.Errorf("%s, %s: started %+v", name, kind.Kind, h.started)
			}
		}
	}
}

// Away from the machine there is no route, for the owner either.
func TestNoRouteOnAHostThatIsNotLocal(t *testing.T) {
	h := newHost(t, access.OwnerPrincipal(), nil, false)
	if n := len(h.routes.List()); n != 0 {
		t.Errorf("%d routes", n)
	}
	if code, _ := h.do(t, http.MethodPost, "/workspaces/w1/open-in/editor", url.Values{}); code != http.StatusNotFound {
		t.Errorf("open %d", code)
	}
}
