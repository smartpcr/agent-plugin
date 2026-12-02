//go:build scenario

package shell_test

import (
	"context"
	"html/template"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/access builds the access service and owner key that gate the host/web routes the islands load through; neither scenario nor launcher exposes them
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/assets mounts the host's asset component so the page loads the real served scripts and styles under test
	hostassets "github.com/smartpcr/agent-plugin/src/harness/internal/host/assets"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/listen listen.Peer is the type the in-process host/web server's peer resolver returns to name the scenario's owner
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/web serves the page and routes under test in process through the product's own web server, config and response types
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui ui.Integrity, Req and SafeHTML build the island module tags and page under test
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/assets serves the real frame bootstrap and asset URLs the island loader fetches
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/shell the component under test: its island loader, frame path and page scripts run in the browser
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// lateModule is an island class that marks itself ready when it is connected.
const lateModule = `export default class extends HTMLElement { connectedCallback() { this.dataset.ready = 'yes'; } }`

// framedModule reads its instance's init and also starts a blob: worker, which
// only its frame policy admits.
const framedModule = `export default class extends HTMLElement {
  connectedCallback() {
    this.dataset.key = JSON.parse(this.dataset.init).key;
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

// hits counts the requests the test server answers for an island.
type hits struct {
	late, shakyFrame, shaky, loader atomic.Int32
	// shakyDown fails every request for dsh-shaky's module while set.
	shakyDown atomic.Bool
}

// islandPage serves a page holding the unframed island dsh-late, whose module
// fails its first request; two instances, keys a and b, of the framed island
// dsh-framed with the frame policy "worker-src blob:"; and the framed island
// dsh-shaky, whose first frame request fails and whose module requests fail
// while shakyDown is set. GET /boot
// holds only the framed island dsh-boot; with failLoader the first request for
// the frame loader, frame.js, fails.
func islandPage(t *testing.T, failLoader bool) (*httptest.Server, *hits) {
	root := scenario.Tree(t)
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
	shaky := shell.Island{Tag: "dsh-shaky", Module: shell.Module{URL: "/islands/shaky.js", Integrity: ui.Integrity([]byte(framedModule))},
		Policy: web.FramePolicy{"worker-src blob:"}, Fallback: fallback("shaky")}
	page := web.Route{Name: "test.islands", Method: http.MethodGet, Pattern: "/islands", Access: access.Owner(), Kind: web.Page,
		Handle: func(rq *web.Request) web.Response {
			h := s.RenderIsland(rq.Context(), rq.Env(), late.Tag, shell.Scope{}).String() +
				s.RenderIsland(rq.Context(), rq.Env(), framed.Tag, shell.Scope{Session: "s1", Key: "a"}).String() +
				s.RenderIsland(rq.Context(), rq.Env(), framed.Tag, shell.Scope{Session: "s1", Key: "b"}).String() +
				s.RenderIsland(rq.Context(), rq.Env(), shaky.Tag, shell.Scope{Key: "s"}).String()
			return web.View(markView, template.HTML(h))
		}}
	boot := shell.Island{Tag: "dsh-boot", Module: shell.Module{URL: "/islands/framed.js", Integrity: ui.Integrity([]byte(framedModule))},
		Policy: web.FramePolicy{"worker-src blob:"}, Fallback: fallback("boot")}
	bootPage := web.Route{Name: "test.boot", Method: http.MethodGet, Pattern: "/boot", Access: access.Owner(), Kind: web.Page,
		Handle: func(rq *web.Request) web.Response {
			return web.View(markView, template.HTML(s.RenderIsland(rq.Context(), rq.Env(), boot.Tag, shell.Scope{Key: "k"}).String()))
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
		for _, is := range []shell.Island{late, framed, shaky, boot} {
			if err := s.AddIsland(ctx, is); err != nil {
				return err
			}
		}
		if _, err := routes.Handle(ctx, page); err != nil {
			return err
		}
		_, err := routes.Handle(ctx, bootPage)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	if af, err := root.Use(hostassets.Component, cordis.None{}); err != nil || af.Wait() != nil {
		t.Fatal(err, af.Wait())
	}
	routes.SetLayout(s.Render)
	n := &hits{}
	n.shakyDown.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fail := func(c *atomic.Int32) bool {
			if c.Add(1) == 1 {
				http.Error(w, "not yet", http.StatusServiceUnavailable)
				return true
			}
			return false
		}
		switch r.URL.Path {
		case late.Module.URL:
			if fail(&n.late) {
				return
			}
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(lateModule))
		case shaky.Module.URL:
			n.shaky.Add(1)
			if n.shakyDown.Load() {
				http.Error(w, "not yet", http.StatusServiceUnavailable)
				return
			}
			fallthrough
		case framed.Module.URL:
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(framedModule))
		case assets.URL(assets.Frame):
			if c := n.loader.Add(1); failLoader && c == 1 {
				http.Error(w, "not yet", http.StatusServiceUnavailable)
				return
			}
			routes.ServeHTTP(w, r)
		case shell.FramePath(shaky.Tag):
			if fail(&n.shakyFrame) {
				return
			}
			routes.ServeHTTP(w, r)
		default:
			routes.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	origin = srv.URL
	return srv, n
}

// The island loader in a real Chromium (DH-D-UICORE-4, ui-core.md §6.3): a failed
// import leaves the fallback and is retried when the element next appears, then
// defines the element. A framed island is mounted as an iframe of its Frame
// route, the same URL for every instance, and runs there under its frame policy,
// which the page's policy does not share; each instance's module gets its own
// init from the page. A framed island whose frame request is refused, or whose
// frame fails its import, keeps its fallback and is framed again when it next
// appears, until it mounts in place of the fallback.
func TestIslandLoaderInABrowser(t *testing.T) {
	srv, n := islandPage(t, false)
	defer func() {
		if t.Failed() {
			t.Logf("requests: late %d, shaky %d, shaky frame %d", n.late.Load(), n.shaky.Load(), n.shakyFrame.Load())
		}
	}()
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute)
	if err := b.Navigate(srv.URL + "/islands"); err != nil {
		t.Fatal(err)
	}
	reshow := func(el string) { toggle(t, b, el, true); toggle(t, b, el, false) }

	await(t, "the first import of dsh-late", 10*time.Second, func() bool { return n.late.Load() >= 1 })
	await(t, "the failed import's response in the page", 10*time.Second, func() bool {
		return eval[bool](t, b, `performance.getEntriesByName(location.origin + '/islands/late.js').length > 0`)
	})
	broke(t, 300*time.Millisecond, func() bool {
		return n.late.Load() != 1 || eval[bool](t, b, `!!customElements.get('dsh-late')`)
	})
	if eval[bool](t, b, `!!customElements.get('dsh-late')`) || n.late.Load() != 1 ||
		eval[string](t, b, `document.querySelector('dsh-late .fallback').textContent`) != "late" {
		t.Fatalf("after a failed import: defined or refetched (%d) or the fallback is gone", n.late.Load())
	}
	toggle(t, b, "dsh-late", true)
	broke(t, 300*time.Millisecond, func() bool { return n.late.Load() != 1 })
	if n.late.Load() != 1 {
		t.Fatalf("hidden island imported again: %d", n.late.Load())
	}
	toggle(t, b, "dsh-late", false)
	await(t, "dsh-late defined on its next appearance", 10*time.Second, func() bool {
		return eval[string](t, b, `document.querySelector('dsh-late').dataset.ready || ''`) == "yes"
	})
	if n.late.Load() != 2 {
		t.Errorf("module requested %d times, want 2", n.late.Load())
	}

	// in is the framed element inside the i-th dsh-framed's iframe.
	in := func(i int, js string) string {
		return `(() => { const f = document.querySelectorAll('dsh-framed > iframe')[` + string(rune('0'+i)) +
			`]; const el = f && !f.hidden && f.contentDocument && f.contentDocument.querySelector('dsh-framed'); return el ? ` + js + ` : ''; })()`
	}
	for i, key := range []string{"a", "b"} {
		await(t, "dsh-framed "+key+" running in its frame", 10*time.Second, func() bool {
			return eval[string](t, b, in(i, `el.dataset.ready || ''`)) == "yes"
		})
		await(t, "the framed island's worker", 10*time.Second, func() bool {
			return eval[string](t, b, in(i, `el.dataset.worker || ''`)) != ""
		})
		if got := eval[string](t, b, in(i, `el.dataset.key + ' ' + el.dataset.worker`)); got != key+" ran" {
			t.Errorf("instance %s in its frame: init key and worker %q", key, got)
		}
	}
	if got := eval[string](t, b, `Array.from(document.querySelectorAll('dsh-framed'), (el) => el.childElementCount + ' ' + el.firstElementChild.getAttribute('src')).join(',')`); got !=
		"1 "+shell.FramePath("dsh-framed")+",1 "+shell.FramePath("dsh-framed") {
		t.Errorf("mounted frames (children, src): %q", got)
	}
	if eval[bool](t, b, `!!customElements.get('dsh-framed')`) {
		t.Error("the framed island's module was defined in the page")
	}

	shaky := `(() => { const el = document.querySelector('dsh-shaky'); const fb = el.querySelector('.fallback'); return (fb ? fb.textContent : '-') + ' ' + el.querySelectorAll('iframe').length; })()`
	await(t, "the refused frame request of dsh-shaky", 10*time.Second, func() bool { return n.shakyFrame.Load() >= 1 })
	await(t, "the refused frame dropped", 10*time.Second, func() bool { return eval[string](t, b, shaky) == "shaky 0" })
	if got := eval[string](t, b, shaky); got != "shaky 0" || n.shaky.Load() != 0 || n.shakyFrame.Load() != 1 {
		t.Fatalf("after a refused frame: fallback and frames %q, %d module and %d frame requests", got, n.shaky.Load(), n.shakyFrame.Load())
	}
	reshow("dsh-shaky")
	await(t, "the failed import in dsh-shaky's frame", 10*time.Second, func() bool { return n.shaky.Load() >= 1 })
	await(t, "the failed frame dropped", 10*time.Second, func() bool { return eval[string](t, b, shaky) == "shaky 0" })
	if got := eval[string](t, b, shaky); got != "shaky 0" || n.shakyFrame.Load() != 2 {
		t.Fatalf("after a failed framed import: fallback and frames %q, %d frame requests", got, n.shakyFrame.Load())
	}
	// The frame's modulepreload and its import may each fetch the failing module.
	failed := n.shaky.Load()
	n.shakyDown.Store(false)
	reshow("dsh-shaky")
	await(t, "dsh-shaky mounted on its next appearance", 10*time.Second, func() bool {
		return eval[string](t, b, `(() => { const f = document.querySelector('dsh-shaky > iframe'); const el = f && !f.hidden && f.contentDocument.querySelector('dsh-shaky'); return el ? el.dataset.key : ''; })()`) == "s"
	})
	if got := eval[string](t, b, shaky); got != "- 1" || n.shaky.Load() != failed+1 || n.shakyFrame.Load() != 3 {
		t.Errorf("mounted dsh-shaky: fallback and frames %q, %d module requests (%d failed), %d frame requests", got, n.shaky.Load(), failed, n.shakyFrame.Load())
	}

	broke(t, 200*time.Millisecond, func() bool { return len(b.Evidence().Violations) != 0 })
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

// A framed island whose frame document loads but whose frame loader, frame.js,
// fails to download never says it is ready: the loader drops that frame at its
// load, the fallback stays, and the island is framed again, and mounts, when it
// next appears (ui-core.md §6.3, M3-C-4).
func TestFramedBootstrapFailureInABrowser(t *testing.T) {
	srv, n := islandPage(t, true)
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute)
	if err := b.Navigate(srv.URL + "/boot"); err != nil {
		t.Fatal(err)
	}
	state := `(() => { const el = document.querySelector('dsh-boot'); const fb = el.querySelector('.fallback'); return (fb ? fb.textContent : '-') + ' ' + el.querySelectorAll('iframe').length; })()`
	await(t, "the failed frame loader request", 10*time.Second, func() bool { return n.loader.Load() >= 1 })
	await(t, "the unready frame dropped", 10*time.Second, func() bool { return eval[string](t, b, state) == "boot 0" })
	if got := eval[string](t, b, state); got != "boot 0" || n.loader.Load() != 1 {
		t.Fatalf("after a failed frame loader: fallback and frames %q, %d loader requests", got, n.loader.Load())
	}
	toggle(t, b, "dsh-boot", true)
	toggle(t, b, "dsh-boot", false)
	await(t, "dsh-boot mounted on its next appearance", 10*time.Second, func() bool {
		return eval[string](t, b, `(() => { const f = document.querySelector('dsh-boot > iframe'); const el = f && !f.hidden && f.contentDocument.querySelector('dsh-boot'); return el ? el.dataset.key : ''; })()`) == "k"
	})
	if got := eval[string](t, b, state); got != "- 1" || n.loader.Load() != 2 {
		t.Errorf("mounted dsh-boot: fallback and frames %q, %d loader requests", got, n.loader.Load())
	}
}

// toggle hides or shows the element matching sel and returns once an
// IntersectionObserver made after the loader's has seen the change: observers
// are told in the order they were made, in the same step, so the loader has seen
// it too.
func toggle(t *testing.T, b *scenario.Browser, sel string, hidden bool) {
	t.Helper()
	h := strconv.FormatBool(hidden)
	eval[bool](t, b, `new Promise((done) => { const el = document.querySelector('`+sel+`'); el.hidden = `+h+
		`; const o = new IntersectionObserver((es) => { if (es[es.length - 1].isIntersecting !== `+h+`) { o.disconnect(); done(true); } }); o.observe(el); })`)
}
