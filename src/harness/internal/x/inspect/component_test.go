package inspect_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/inspect"
)

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

// app is the two components over a route table whose requests come from who.
type app struct {
	root   *cordis.Context
	srv    *httptest.Server
	out    *egress.Service
	fibers []*cordis.Fiber
	who    access.Principal
}

func start(t *testing.T) *app {
	t.Helper()
	a := &app{root: cordis.New(), who: access.OwnerPrincipal(), out: egress.New(egress.Config{})}
	a.root.Loggers().ClearExporters()
	t.Cleanup(a.root.Dispose)
	t.Cleanup(a.out.CloseIdleConnections)
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return a.srv.URL },
		Peer: func(*http.Request) (listen.Peer, bool) { return peer{a.who}, true }})
	a.srv = httptest.NewServer(routes)
	t.Cleanup(a.srv.Close)
	mount := func(f *cordis.Fiber, err error) {
		t.Helper()
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
		a.fibers = append(a.fibers, f)
	}
	mount(a.root.Apply("services", func(ctx *cordis.Context) error {
		if _, err := web.Key.Provide(ctx, routes); err != nil {
			return err
		}
		if _, err := egress.Key.Provide(ctx, a.out); err != nil {
			return err
		}
		_, err := secret.Key.Provide(ctx, secret.NewStore())
		return err
	}))
	mount(a.root.Use(inspect.TreeComponent, inspect.TreeConfig{}))
	mount(a.root.Use(inspect.HTTPComponent, inspect.HTTPConfig{}))
	return a
}

func (a *app) do(t *testing.T, method, path, accept string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, a.srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("Origin", a.srv.URL)
	req.Header.Set(web.HeaderToken, peer{a.who}.FormToken())
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestInspectorIsTheOwnersAlone(t *testing.T) {
	a := start(t)
	requests := [][2]string{{http.MethodGet, inspect.IndexPath}, {http.MethodGet, inspect.TreePath}, {http.MethodGet, inspect.HTTPPath}, {http.MethodPost, inspect.ClearPath}}
	for _, who := range []access.Principal{{Kind: access.KindShareViewer, ID: "v1"}, {Kind: "guest", ID: "g1"}} {
		a.who = who
		for _, r := range requests {
			if status, body := a.do(t, r[0], r[1], "text/html"); status != http.StatusForbidden || strings.Contains(body, "data-fiber") {
				t.Errorf("%s %s as %s = %d", r[0], r[1], who.Kind, status)
			}
		}
	}
	a.who = access.OwnerPrincipal()
	for _, r := range requests {
		if status, body := a.do(t, r[0], r[1], "text/html"); status >= http.StatusBadRequest {
			t.Errorf("%s %s as the owner = %d %s", r[0], r[1], status, body)
		}
	}
}

// The pages show the running tree and what egress's clients sent, masked, until the
// action clears it; unloading the component stops the capture and takes its page.
func TestPagesShowTheTreeAndTheMaskedTraffic(t *testing.T) {
	a := start(t)
	far := echo(t, "ok")
	rec := inspect.NewRecorder(inspect.Options{}) // a second observer beside the component's
	t.Cleanup(a.out.Attach(rec.Observe))
	c := client(t, a.out, far.URL)
	send(t, c, http.MethodGet, far.URL+"/v1?api_key=cred-page-1&page=7", "", http.Header{"Authorization": {"Bearer cred-page-2"}})

	if _, body := a.do(t, http.MethodGet, inspect.TreePath, "text/html"); !strings.Contains(body, "<code>"+inspect.HTTPName+"</code>") || !strings.Contains(body, "host.web") {
		t.Errorf("the tree page lacks the component:\n%s", body)
	}
	if _, body := a.do(t, http.MethodGet, inspect.IndexPath, "text/html"); !strings.Contains(body, "debug-http-link") || strings.Contains(body, "debug-profile") {
		t.Errorf("the index must link the HTTP page and draw no profile form:\n%s", body)
	}
	for _, path := range []string{inspect.TreePath, inspect.HTTPPath} {
		if _, body := a.do(t, http.MethodGet, path, "text/html"); !strings.Contains(body, `hx-trigger="every 5s" `+web.RefreshAttr) {
			t.Errorf("%s does not mark its polls as timed:\n%s", path, body)
		}
	}
	for _, path := range []string{inspect.HTTPPath, inspect.HTTPPath + "?id=1"} {
		status, body := a.do(t, http.MethodGet, path, "text/html")
		if status != http.StatusOK || !strings.Contains(body, "api_key=***") || !strings.Contains(body, "page=7") || strings.Contains(body, "cred-page") {
			t.Errorf("%s = %d:\n%s", path, status, body)
		}
	}
	if status, _ := a.do(t, http.MethodGet, inspect.HTTPPath+"?id=99", "text/html"); status != http.StatusNotFound {
		t.Errorf("an unknown exchange = %d, want 404", status)
	}
	a.do(t, http.MethodPost, inspect.ClearPath, "text/html")
	if _, body := a.do(t, http.MethodGet, inspect.HTTPPath, "application/json"); !strings.Contains(body, `"exchanges":[]`) {
		t.Errorf("after the clear: %s", body)
	}
	a.fibers[2].Dispose()
	if status, _ := a.do(t, http.MethodGet, inspect.HTTPPath, "text/html"); status != http.StatusNotFound {
		t.Errorf("the page after the unload = %d, want 404", status)
	}
}

func TestSnapshotHoldsTheTreeWithinItsBound(t *testing.T) {
	a := start(t)
	tree, truncated := inspect.Snapshot(a.root, 0)
	if truncated {
		t.Error("a small tree is truncated")
	}
	byName := map[string]inspect.Node{}
	count := 0
	var walk func(inspect.Node)
	walk = func(n inspect.Node) {
		count++
		byName[n.Name] = n
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(tree)
	if n := byName["services"]; !strings.Contains(strings.Join(n.Provides, " "), web.Key.Name()) || len(n.Effects) == 0 || n.State == "" {
		t.Errorf("services = %+v", n)
	}
	if n := byName[inspect.HTTPName]; !strings.Contains(strings.Join(n.Injects, " "), egress.Key.Name()) {
		t.Errorf("%s = %+v", inspect.HTTPName, n)
	}
	total := count
	count = 0
	cut, truncated := inspect.Snapshot(a.root, total-1)
	walk(cut)
	if !truncated || count != total-1 {
		t.Errorf("bounded to %d: %d nodes, truncated %v", total-1, count, truncated)
	}
	if _, truncated := inspect.Snapshot(a.root, total); truncated {
		t.Error("a bound of the tree's own size truncates it")
	}
}
