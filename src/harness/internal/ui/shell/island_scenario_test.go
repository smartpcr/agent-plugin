//go:build scenario

package shell_test

import (
	"context"
	"html/template"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	hostassets "github.com/smartpcr/agent-plugin/src/harness/internal/host/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// lateModule is an island class that marks itself ready when it is connected.
const lateModule = `export default class extends HTMLElement { connectedCallback() { this.dataset.ready = 'yes'; } }`

// framedModule also starts a blob: worker, which only its frame policy admits.
const framedModule = `export default class extends HTMLElement {
  connectedCallback() {
    this.dataset.ready = 'yes';
    ` + workerProbe + `.then((v) => { this.dataset.worker = v; });
  }
}`

// workerProbe is a promise of whether a blob: worker starts and answers ("ran")
// or the document's policy refuses it ("blocked").
const workerProbe = `new Promise((ok) => {
  try {
    const w = new Worker(URL.createObjectURL(new Blob(['postMessage(1)'], { type: 'text/javascript' })));
    w.onmessage = () => ok('ran');
    w.onerror = () => ok('blocked');
  } catch (e) {
    ok('blocked');
  }
})`

// islandPage serves a page holding the unframed island dsh-late, whose module
// fails its first request, and the framed island dsh-framed with the frame
// policy "worker-src blob:"; hits counts the requests for dsh-late's module.
func islandPage(t *testing.T) (srv *httptest.Server, hits *atomic.Int32) {
	root := testkit.Tree(t)
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return scenarioOwner{}, true }})
	s := shell.New(shell.WithRoutes(routes))
	fallback := func(name string) func(context.Context, ui.Req, shell.Scope) (ui.SafeHTML, error) {
		return func(_ context.Context, rq ui.Req, _ shell.Scope) (ui.SafeHTML, error) {
			return markView.HTML(rq, template.HTML(`<p class="fallback">`+name+`</p>`))
		}
	}
	late := shell.Island{Tag: "dsh-late", Module: shell.Module{URL: "/islands/late.js", Integrity: ui.Integrity([]byte(lateModule))},
		Fallback: fallback("late")}
	framed := shell.Island{Tag: "dsh-framed", Module: shell.Module{URL: "/islands/framed.js", Integrity: ui.Integrity([]byte(framedModule))},
		Policy: web.FramePolicy{"worker-src blob:"}, Fallback: fallback("framed")}
	page := web.Route{Name: "test.islands", Method: http.MethodGet, Pattern: "/islands", Access: access.Owner(), Kind: web.Page,
		Handle: func(rq *web.Request) web.Response {
			h := s.RenderIsland(rq.Context(), rq.Env(), late.Tag, shell.Scope{}).String() +
				s.RenderIsland(rq.Context(), rq.Env(), framed.Tag, shell.Scope{}).String()
			return web.View(markView, template.HTML(h))
		}}
	f, err := root.Apply("deps", func(ctx *cordis.Context) error {
		if _, err := web.Key.Provide(ctx, routes); err != nil {
			return err
		}
		if _, err := access.Key.Provide(ctx, access.NewService(ctx)); err != nil {
			return err
		}
		if _, err := routes.Scripts(ctx, shell.PageScripts()...); err != nil {
			return err
		}
		for _, is := range []shell.Island{late, framed} {
			if err := s.AddIsland(ctx, is); err != nil {
				return err
			}
		}
		_, err := routes.Handle(ctx, page)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	if af, err := root.Use(hostassets.Component, cordis.None{}); err != nil || af.Wait() != nil {
		t.Fatal(err, af.Wait())
	}
	routes.SetLayout(s.Render)
	hits = &atomic.Int32{}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case late.Module.URL:
			if hits.Add(1) == 1 {
				http.Error(w, "not yet", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(lateModule))
		case framed.Module.URL:
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(framedModule))
		default:
			routes.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	origin = srv.URL
	return srv, hits
}

// The island loader in a real Chromium (DH-D-UICORE-4, ui-core.md §6.3): a failed
// import leaves the fallback and is retried when the element next appears, then
// defines the element; a framed island is mounted as an iframe of its Frame
// route and runs there under its frame policy, which the page's policy does not
// share, and neither document records a violation.
func TestIslandLoaderInABrowser(t *testing.T) {
	browser.Require(t)
	srv, hits := islandPage(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	b, err := browser.New(ctx, filepath.Join(t.TempDir(), "profile"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	if err := b.Navigate(srv.URL + "/islands"); err != nil {
		t.Fatal(err)
	}

	await(t, "the first import of dsh-late", 10*time.Second, func() bool { return hits.Load() >= 1 })
	time.Sleep(300 * time.Millisecond)
	if eval[bool](t, b, `!!customElements.get('dsh-late')`) || hits.Load() != 1 ||
		eval[string](t, b, `document.querySelector('dsh-late .fallback').textContent`) != "late" {
		t.Fatalf("after a failed import: defined or refetched (%d) or the fallback is gone", hits.Load())
	}
	eval[bool](t, b, `document.querySelector('dsh-late').hidden = true`)
	time.Sleep(300 * time.Millisecond)
	if hits.Load() != 1 {
		t.Fatalf("hidden island imported again: %d", hits.Load())
	}
	eval[bool](t, b, `!(document.querySelector('dsh-late').hidden = false)`)
	await(t, "dsh-late defined on its next appearance", 10*time.Second, func() bool {
		return eval[string](t, b, `document.querySelector('dsh-late').dataset.ready || ''`) == "yes"
	})
	if hits.Load() != 2 {
		t.Errorf("module requested %d times, want 2", hits.Load())
	}

	frame := `document.querySelector('dsh-framed iframe')`
	await(t, "dsh-framed running in its frame", 10*time.Second, func() bool {
		return eval[string](t, b, `(() => { const f = `+frame+`; const el = f && f.contentDocument && f.contentDocument.querySelector('dsh-framed'); return (el && el.dataset.ready) || ''; })()`) == "yes"
	})
	await(t, "the framed island's worker", 10*time.Second, func() bool {
		return eval[string](t, b, frame+`.contentDocument.querySelector('dsh-framed').dataset.worker || ''`) != ""
	})
	if got := eval[string](t, b, frame+`.contentDocument.querySelector('dsh-framed').dataset.worker`); got != "ran" {
		t.Errorf("the framed island's worker %s under its frame policy", got)
	}
	if got := eval[string](t, b, frame+`.getAttribute('src')`); got != shell.FramePath("dsh-framed") {
		t.Errorf("frame src %q", got)
	}
	if eval[bool](t, b, `!!customElements.get('dsh-framed')`) {
		t.Error("the framed island's module was defined in the page")
	}
	time.Sleep(200 * time.Millisecond)
	if v := b.Evidence().Violations; len(v) != 0 {
		t.Errorf("policy violations: %+v", v)
	}
	if got := eval[string](t, b, workerProbe); got != "blocked" {
		t.Errorf("the page's own policy admits a blob: worker: %s", got)
	}
	if v := b.Evidence().Violations; len(v) != 1 || v[0].Directive != "worker-src" || v[0].BlockedURI != "blob" {
		t.Errorf("the page's refused worker recorded %+v", v)
	}
}
