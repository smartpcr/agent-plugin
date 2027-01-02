package web_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

type counted struct {
	mu  sync.Mutex
	got []string
}

func (c *counted) Page(_ context.Context, route string) { c.add("page " + route) }
func (c *counted) Shortcut(_ context.Context, id string) {
	c.add("shortcut " + id)
}
func (c *counted) add(s string) { c.mu.Lock(); c.got = append(c.got, s); c.mu.Unlock() }
func (c *counted) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.got
	c.got = nil
	return out
}

// DH-D-UICORE-9: the usage counter hears of a Page route's answer once it is
// delivered, full or htmx, and of an admitted, unrefused request that names a
// key's command; a timed refresh, a fragment, a failed page, a refused or forged
// request and a request with no command name tell it nothing, nor does anything
// once it is removed.
func TestUsageHearsOfDeliveredPagesAndShortcuts(t *testing.T) {
	routes, r, _ := table(t, web.Config{})
	page := route("test.page", http.MethodGet, "/page", web.Page)
	page.Handle = func(*web.Request) web.Response { return web.PageView(mainView, "p", ui.Page{Title: "T"}) }
	frag := route("test.frag", http.MethodGet, "/frag", web.Fragment)
	frag.Handle = func(*web.Request) web.Response { return web.View(mainView, "f") }
	bad := route("test.bad", http.MethodGet, "/bad", web.Page)
	bad.Handle = func(*web.Request) web.Response { return web.View(halfwayView, "b") }
	act := route("test.act", http.MethodPost, "/act", web.Action)
	act.Handle = func(*web.Request) web.Response { return web.NoContent() }
	no := route("test.no", http.MethodPost, "/no", web.Action)
	no.Handle = func(*web.Request) web.Response {
		return &web.Problem{Status: http.StatusConflict, Code: web.CodeDenied}
	}
	register(t, r, routes, page, frag, bad, act, no)
	routes.SetLayout(func(_ context.Context, w io.Writer, _ ui.Req, p ui.Page) error {
		_, err := io.WriteString(w, "<html>"+p.Main.String()+"</html>")
		return err
	})
	c := &counted{}
	routes.SetUsage(c)
	get := func(path string, htmx bool) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if htmx {
			req.Header.Set("HX-Request", "true")
		}
		serve(routes, req)
	}
	refresh := func(path string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("HX-Request", "true")
		req.Header.Set(web.HeaderRefresh, "1")
		return serve(routes, req).Code
	}
	shortcut := func(path, id, token string) int {
		req := post(path, url.Values{web.TokenField: {token}})
		req.Header.Set(web.HeaderShortcut, id)
		return serve(routes, req).Code
	}
	get("/page", false)
	get("/page", true)
	get("/frag", false)
	get("/bad", false)
	if got := c.take(); !slices.Equal(got, []string{"page test.page", "page test.page"}) {
		t.Errorf("pages counted %v, want test.page twice", got)
	}
	if code := refresh("/page"); code != http.StatusOK {
		t.Fatalf("a timed GET /page: %d", code)
	}
	if got := c.take(); len(got) != 0 {
		t.Errorf("a timed refresh counted %v", got)
	}
	if code := shortcut("/act", "composer.submit", "form-p1"); code != http.StatusNoContent {
		t.Fatalf("POST /act: %d", code)
	}
	shortcut("/no", "composer.submit", "form-p1")
	shortcut("/act", "composer.submit", "forged")
	shortcut("/act", "", "form-p1")
	if got := c.take(); !slices.Equal(got, []string{"shortcut composer.submit"}) {
		t.Errorf("shortcuts counted %v, want one composer.submit", got)
	}
	routes.SetUsage(nil)
	get("/page", false)
	shortcut("/act", "nav.focus", "form-p1")
	if got := c.take(); len(got) != 0 {
		t.Errorf("a removed counter heard of %v", got)
	}
}
