//go:build scenario

package product_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/access builds the access service and owner principal that gate the product routes the browser opens
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/assets mounts the host's asset component so the page loads the real stream script and htmx
	hostassets "github.com/smartpcr/agent-plugin/src/harness/internal/host/assets"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/diag records the explained unclean exit, the status fact this scenario changes under an open page
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/diag"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/listen listen.Peer is the type the in-process host/web server's peer resolver returns to name the scenario's owner
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/stream mounts the hub whose shell stream carries the product source's replacement to the page
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/web serves the product pages through the product's own web server and layout
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/product is the component under test, loaded as the profile loads it
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/product"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/shell draws the page and its notices region the product status lives in
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

type scenarioOwner struct{}

func (scenarioOwner) ID() string                  { return "p1" }
func (scenarioOwner) Principal() access.Principal { return access.OwnerPrincipal() }
func (scenarioOwner) Context() context.Context    { return context.Background() }
func (scenarioOwner) FormToken() string           { return "form-p1" }

// TestProductInABrowser loads ui.product as the profile does (routes, shell
// notices, the "product" stream source) in a real Chromium on /about. It
// proves product.Changed replaces the displayed #product-status in the DOM, and
// that the page's stop entry loads the confirmation, posts it, answers
// "stopping", and then, the stop having failed (no host.launch is loaded),
// draws the failure and the form again. Last, the unload of ui.product in this
// host, which keeps running, takes the host-gone notice out of the DOM.
func TestProductInABrowser(t *testing.T) {
	root := scenario.Tree(t)
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return scenarioOwner{}, true }})
	sh := shell.New(shell.WithRoutes(routes))
	f, err := root.Apply("deps", func(ctx *cordis.Context) error {
		if _, err := web.Key.Provide(ctx, routes); err != nil {
			return err
		}
		if _, err := access.Key.Provide(ctx, access.NewService(ctx)); err != nil {
			return err
		}
		if _, err := shell.Key.Provide(ctx, sh); err != nil {
			return err
		}
		for _, name := range []string{shell.RegionNotices, shell.RegionNav, shell.RegionHeader} {
			if err := sh.Declare(ctx, shell.Region{Name: name, Kind: shell.List}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	for _, c := range []func() (*cordis.Fiber, error){
		func() (*cordis.Fiber, error) { return root.Use(hostassets.Component, cordis.None{}) },
		func() (*cordis.Fiber, error) { return root.Use(stream.Component, stream.Config{}) },
	} {
		if cf, err := c(); err != nil || cf.Wait() != nil {
			t.Fatal(err, cf.Wait())
		}
	}
	hub, _ := stream.Key.Lookup(root)
	sf, err := root.Apply("shell.source", func(ctx *cordis.Context) error { return hub.Register(ctx, shell.Source(sh, nil)) })
	if err != nil || sf.Wait() != nil {
		t.Fatal(err, sf.Wait())
	}
	pf, err := root.Use(product.Component, product.Config{})
	if err != nil || pf.Wait() != nil {
		t.Fatal(err, pf.Wait())
	}
	s, ok := product.Key.Lookup(root)
	if !ok {
		t.Fatal("ui.product provides no service")
	}
	routes.SetLayout(sh.Render)
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	origin = srv.URL

	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute)
	if err := b.Navigate(srv.URL + product.AboutPath); err != nil {
		t.Fatal(err)
	}
	is := func(expr string) func() bool {
		return func() bool { v, err := scenario.Eval[bool](b, expr); return err == nil && v }
	}
	await := func(what string, cond func() bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		if scenario.Poll(ctx, cond) != nil {
			html, _ := scenario.Eval[string](b, `document.body.outerHTML`)
			t.Fatalf("timed out waiting for %s; page: %s", what, html)
		}
	}
	await("the status in the page", is(`!!document.querySelector('#product-status') && !document.querySelector('[data-product-row]')`))

	// Raise product.Changed on each poll until the open stream carries it (the
	// stream may still be connecting): the element in the page must change in
	// place.
	t.Cleanup(func() { diag.NoteExplained("") })
	diag.NoteExplained("/h/reports/dsh-report-scenario.txt")
	await("#product-status replaced by product.Changed", func() bool {
		s.Notify()
		return is(`(document.querySelector('#product-status [data-product-row="unclean"]')?.textContent || '').includes('dsh-report-scenario.txt')`)()
	})
	if n, _ := scenario.Eval[float64](b, `document.querySelectorAll('#product-status').length`); n != 1 {
		t.Fatalf("%v #product-status elements after the replacement, want 1", n)
	}

	if err := b.Click("#host-stop-open"); err != nil {
		t.Fatal(err)
	}
	// Settled: htmx has wired the form it swapped in.
	await("the stop confirmation", is(`!!document.querySelector('#host-stop-slot #host-stop-confirm') && !document.querySelector('.htmx-settling, .htmx-request, .htmx-swapping')`))
	if err := b.Click("#host-stop-confirm"); err != nil {
		t.Fatal(err)
	}
	await("the stopping notice", is(`!!document.querySelector('#host-stopping')`))
	await("the failed stop, offered again", is(`!!document.querySelector('#host-stop-failed') && !!document.querySelector('#host-stop-confirm')`))

	if !is(`!!document.querySelector('#shell-notices #product-gone')`)() {
		t.Fatal("the page has no host-gone notice before the unload")
	}
	pf.Dispose()
	await("the host-gone notice to leave the page with ui.product", is(`!!document.querySelector('#shell-notices') && !document.querySelector('#product-gone')`))
}
