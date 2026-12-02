//go:build scenario

package dock_test

import (
	"bytes"
	"fmt"
	"html"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/chromedp/kb"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui ui.Req renders the dock and menu views on the page under test
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/assets serves the real kit stylesheet and scripts (KitDock, KitMenu) the layout is drawn with
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/dock the component under test: its arrangement, drawer, intents and prefs are driven in the browser
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/dock"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/kit kit.Verbatim wraps the fixture markup the dock page embeds
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/menu the menu placed in the dock's drawer, whose Escape handling the drawer test checks
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/menu"
)

// drawerMenu is the menu the drawer holds on /frame?menu=1.
var drawerMenu = menu.Menu{ID: "nav-menu", Label: kit.Verbatim("More"), Items: []menu.Item{
	{ID: "nav-rename", Label: kit.Verbatim("Rename"), Href: "/rename"},
	{ID: "nav-share", Label: kit.Verbatim("Share"), Href: "/share", Reason: kit.Verbatim("Sharing is off.")},
}}

// region is one region as the browser drew it.
type region struct {
	Width float64 `json:"w"`
	Shown bool    `json:"shown"`
	Fixed bool    `json:"fixed"`
}

type drawn struct {
	Nav, Main, Aside region
}

// frameStates are the states the frame page draws, by name: the defaults, and
// those Intent.Apply leaves after a collapse, a resize and a narrow swap.
func frameStates(t *testing.T) map[string]dock.State {
	t.Helper()
	apply := func(in dock.Intent, s dock.State, frame int) dock.State {
		out, _, err := in.Apply(s, frame)
		if err != nil {
			t.Fatalf("%+v at %d: %v", in, frame, err)
		}
		return out
	}
	open := dock.State{AsideOpen: true}
	s := map[string]dock.State{
		"aside-open":  open,
		"aside-shut":  {},
		"drawer-open": {NavOpen: true, AsideOpen: true},
		"collapsed":   apply(dock.Intent{Op: dock.Collapse, Region: dock.Nav}, open, 1280),
		"nav-300":     apply(dock.Intent{Op: dock.Resize, Region: dock.Nav, Width: 300}, open, 1280),
		"nav-420":     apply(dock.Intent{Op: dock.Resize, Region: dock.Nav, Width: 420}, open, 1920),
		"aside-700":   apply(dock.Intent{Op: dock.Resize, Region: dock.Aside, Width: 700}, open, 1920),
		// Stored at a wide frame, it folds the panel once the frame narrows.
		"aside-900":  {Prefs: dock.Prefs{AsideWidth: 900}, AsideOpen: true},
		"main-front": apply(dock.Intent{Op: dock.Swap, Region: dock.Aside}, open, 360),
	}
	if !s["collapsed"].NavCollapsed || s["nav-300"].NavWidth != 300 || s["nav-420"].NavWidth != 420 ||
		s["aside-700"].AsideWidth != 700 || !s["main-front"].MainFront {
		t.Fatalf("the intents left %+v", s)
	}
	return s
}

// frameServer serves the stylesheet, the kit and /frame?s=<state>&js=1: the
// shell's frame (ui/shell's page: dock.Attrs on <body>, the k-dock drawer
// controls, then the regions) for a state of frameStates, with the k-dock
// module defined when js is 1.
func frameServer(t *testing.T, states map[string]dock.State) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(assets.Mount, http.StripPrefix(assets.Mount, http.FileServerFS(assets.Served())))
	mux.HandleFunc("/frame", func(w http.ResponseWriter, r *http.Request) {
		s, ok := states[r.URL.Query().Get("s")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		attrs, aside, script := "", "", ""
		for _, a := range dock.Attrs(s) {
			attrs += fmt.Sprintf(` %s="%s"`, a.Name, html.EscapeString(a.Value))
		}
		if s.AsideOpen {
			aside = `<button id="a1" type="button">Panel</button>`
		}
		if r.URL.Query().Get("js") == "1" {
			script = fmt.Sprintf(`<script type="module">import D from %q; customElements.define("k-dock", D);</script>`, assets.URL(assets.KitDock))
		}
		// With menu=1 the drawer holds a real ui/menu menu and its k-menu module.
		navMenu := ""
		if r.URL.Query().Get("menu") == "1" {
			var b bytes.Buffer
			if err := menu.Views.Menu.Render(&b, ui.Req{Lang: "en"}, drawerMenu); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			navMenu = b.String()
			script += fmt.Sprintf(`<script type="module">import M from %q; customElements.define(%q, M);</script>`, assets.URL(assets.KitMenu), menu.TagMenu)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>frame</title><link rel="icon" href="data:,">`+
			`<link rel="stylesheet" href="%s">%s</head><body%s><a class="skip" href="#main">Skip</a>`+
			`<k-dock class="frame-dock" data-island><a class="frame-drawer-open" href="#nav" aria-controls="nav" aria-expanded="false">Navigation</a><a class="frame-drawer-close" href="#main">Close</a></k-dock>`+
			`<div id="notices"></div><nav id="nav"><a id="n1" href="/one">One</a> <a id="n2" href="/two">Two</a>%s</nav>`+
			`<header id="header"><button id="h1" type="button">Header</button></header><main id="main">Main <a id="m1" href="/m">more</a></main><aside id="aside">%s</aside></body></html>`,
			assets.URL(assets.Style), script, attrs, navMenu, aside)
	})
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>host</title><link rel="icon" href="data:,"></head><body></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func openBrowser(t *testing.T, srv *httptest.Server) *scenario.Browser {
	t.Helper()
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 3*time.Minute)
	t.Cleanup(func() {
		if errs := b.Evidence().ConsoleErrors; len(errs) != 0 {
			t.Errorf("console errors: %q", errs)
		}
	})
	if err := b.Navigate(srv.URL + "/"); err != nil {
		t.Fatal(err)
	}
	return b
}

// load puts the frame page for state name in an iframe w pixels wide, the
// navigation targeted when the drawer is open, and waits for k-dock with js.
func load(t *testing.T, b *scenario.Browser, w int, name string, s dock.State, js bool) {
	t.Helper()
	q := url.Values{"s": {name}}
	if js {
		q.Set("js", "1")
	}
	hash := ""
	if s.NavOpen {
		hash = "#nav"
	}
	loadQuery(t, b, w, q, hash, js)
}

func loadQuery(t *testing.T, b *scenario.Browser, w int, q url.Values, hash string, js bool) {
	t.Helper()
	name := q.Get("s")
	if _, err := scenario.Eval[bool](b, fmt.Sprintf(`(async () => {
  const f = document.createElement('iframe');
  f.style.cssText = 'border:0;display:block;width:%dpx;height:600px';
  const loaded = new Promise((r) => { f.onload = r; });
  f.src = %q;
  document.body.replaceChildren(f);
  await loaded;
  if (%v) {
    await f.contentWindow.customElements.whenDefined('k-dock');
  }
  await new Promise((r) => f.contentWindow.requestAnimationFrame(() => r()));
  return true;
})()`, w, "/frame?"+q.Encode()+hash, js)); err != nil {
		t.Fatalf("load %d %s: %v", w, name, err)
	}
}

// measure is the frame's regions as the browser drew them.
func measure(t *testing.T, b *scenario.Browser) drawn {
	t.Helper()
	return inFrame[drawn](t, b, `(() => {
  const one = (id) => {
    const e = d.getElementById(id);
    const cs = w.getComputedStyle(e);
    return { w: e.getBoundingClientRect().width, shown: cs.display !== 'none', fixed: cs.position === 'fixed' };
  };
  return { Nav: one('nav'), Main: one('main'), Aside: one('aside') };
})()`)
}

// inFrame evaluates expr in the iframe's window w and document d.
func inFrame[T any](t *testing.T, b *scenario.Browser, expr string) T {
	t.Helper()
	got, err := scenario.Eval[T](b, `(() => { const f = document.querySelector('iframe'); const w = f.contentWindow, d = f.contentDocument; return `+expr+`; })()`)
	if err != nil {
		t.Fatalf("eval %s: %v", expr, err)
	}
	return got
}

func near(got float64, want int) bool { return math.Abs(got-float64(want)) <= 1 }

// The stylesheet, and k-dock over it, draw the frame ui/dock arranges: at every
// width and for the defaults, a collapse, a resize and a narrow swap, the
// navigation's form and width, the side panel open, folded or in front, and
// #main's width are those of Arrange, with #main never under CentreMin where it
// is drawn beside other regions. Without script the rail and the swap are
// drawn and the stored widths give way to the defaults.
//
//dsh:test DH-T-UIKIT-12
func TestStylesheetDrawsArrangeInABrowser(t *testing.T) {
	states := frameStates(t)
	b := openBrowser(t, frameServer(t, states))
	for _, js := range []bool{false, true} {
		for _, w := range []int{360, 767, 800, 900, 1024, 1240, 1280, 1920} {
			for name, s := range states {
				if s.NavOpen && w >= dock.Narrow {
					continue
				}
				want := s
				if !js {
					want.NavWidth, want.AsideWidth = 0, 0
				}
				l := dock.Arrange(want, w)
				load(t, b, w, name, s, js)
				got := measure(t, b)
				at := fmt.Sprintf("%d px, %s, script %v", w, name, js)
				switch l.Nav {
				case dock.Drawer:
					if got.Nav.Shown != l.DrawerOpen || (got.Nav.Shown && !got.Nav.Fixed) {
						t.Errorf("%s: drawer drawn %+v, want shown=%v over the page", at, got.Nav, l.DrawerOpen)
					}
				default:
					if !got.Nav.Shown || got.Nav.Fixed || !near(got.Nav.Width, l.NavWidth) {
						t.Errorf("%s: nav drawn %+v, want a %s column of %d px", at, got.Nav, l.Nav, l.NavWidth)
					}
				}
				if l.Aside {
					if !got.Aside.Shown || !near(got.Aside.Width, l.AsideWidth) {
						t.Errorf("%s: aside drawn %+v, want %d px", at, got.Aside, l.AsideWidth)
					}
				} else if got.Aside.Shown && got.Aside.Width >= 1 {
					t.Errorf("%s: aside drawn %+v, want closed (folded=%v)", at, got.Aside, l.AsideFolded)
				}
				if l.MainHidden {
					if got.Main.Shown {
						t.Errorf("%s: #main drawn %+v, want behind the side panel", at, got.Main)
					}
				} else if !got.Main.Shown || !near(got.Main.Width, l.Main) {
					t.Errorf("%s: #main drawn %+v, want %d px", at, got.Main, l.Main)
				} else if w >= dock.Narrow && got.Main.Width < float64(dock.CentreMin) {
					t.Errorf("%s: #main %.1f px is under %d", at, got.Main.Width, dock.CentreMin)
				}
			}
		}
	}
}

// drawer is the narrow frame's drawer as the browser has it.
type drawer struct {
	Hash     string `json:"hash"`
	Shown    bool   `json:"shown"`
	Focus    string `json:"focus"`
	Expanded string `json:"expanded"`
	// Inert is each region behind the drawer that is inert.
	Inert []string `json:"inert"`
}

const drawerState = `(() => ({
  hash: w.location.hash,
  shown: w.getComputedStyle(d.getElementById('nav')).display !== 'none',
  focus: d.activeElement ? (d.activeElement.id || d.activeElement.className) : '',
  expanded: d.querySelector('.frame-drawer-open').getAttribute('aria-expanded'),
  inert: ['notices', 'header', 'main', 'aside'].filter((id) => d.getElementById(id).inert),
}))()`

// Below Narrow k-dock makes #nav a modal drawer: opened from its control, the
// page behind is inert and focus starts inside; Tab cycles through the drawer
// and its close link without leaving; Escape closes it, and focus returns to
// the control; the close link does the same.
//
//dsh:test DH-T-UIKIT-12
func TestNavDrawerIsModalInABrowser(t *testing.T) {
	b := openBrowser(t, frameServer(t, frameStates(t)))
	load(t, b, 360, "aside-shut", dock.State{}, true)
	// A headless page has no focus until a real click.
	if err := b.Click("iframe"); err != nil {
		t.Fatal(err)
	}
	press := func(k string) {
		t.Helper()
		if err := b.Press(k); err != nil {
			t.Fatal(err)
		}
		// Let the key's events (a navigation's hashchange among them) run.
		inFrame[bool](t, b, `new Promise((r) => w.setTimeout(() => w.requestAnimationFrame(() => r(true)), 50))`)
	}
	open := func() {
		t.Helper()
		inFrame[bool](t, b, `(d.querySelector('.frame-drawer-open').focus(), true)`)
		press(kb.Enter)

		got := inFrame[drawer](t, b, drawerState)
		if got.Hash != "#nav" || !got.Shown || got.Focus != "n1" || got.Expanded != "true" || len(got.Inert) != 4 {
			t.Fatalf("opened: %+v, want the drawer shown, focus on n1 and the page behind inert", got)
		}
	}
	open()
	for i, want := range []string{"n2", "frame-drawer-close", "n1", "n2", "frame-drawer-close", "n1"} {
		press(kb.Tab)
		if got := inFrame[drawer](t, b, drawerState); got.Focus != want {
			t.Fatalf("Tab %d: focus on %q, want %q", i+1, got.Focus, want)
		}
	}
	press(kb.Escape)
	if got := inFrame[drawer](t, b, drawerState); got.Hash != "" || got.Shown || got.Focus != "frame-drawer-open" || got.Expanded != "false" || len(got.Inert) != 0 {
		t.Fatalf("after Escape: %+v, want the drawer closed and focus back on its control", got)
	}
	open()
	press(kb.Tab)
	press(kb.Tab)
	press(kb.Enter)
	if got := inFrame[drawer](t, b, drawerState); got.Hash != "#main" || got.Shown || got.Focus != "frame-drawer-open" || len(got.Inert) != 0 {
		t.Fatalf("after the close link: %+v, want the drawer closed and focus back on its control", got)
	}
}

// A widget inside the drawer owns the keys it handles: with a ui/menu menu open
// in the drawer, the first Escape closes only the menu and returns focus to its
// opener, the drawer still open over an inert page; the second closes the
// drawer and returns focus to its control.
//
//dsh:test DH-T-UIKIT-12
func TestMenuInDrawerOwnsEscapeInABrowser(t *testing.T) {
	b := openBrowser(t, frameServer(t, frameStates(t)))
	loadQuery(t, b, 360, url.Values{"s": {"aside-shut"}, "js": {"1"}, "menu": {"1"}}, "", true)
	inFrame[bool](t, b, `w.customElements.whenDefined('k-menu').then(() => true)`)
	if err := b.Click("iframe"); err != nil {
		t.Fatal(err)
	}
	press := func(k string) {
		t.Helper()
		if err := b.Press(k); err != nil {
			t.Fatal(err)
		}
		inFrame[bool](t, b, `new Promise((r) => w.setTimeout(() => w.requestAnimationFrame(() => r(true)), 50))`)
	}
	type state struct {
		drawer
		Menu bool `json:"menu"`
	}
	now := func() state {
		t.Helper()
		var s state
		s.drawer = inFrame[drawer](t, b, drawerState)
		s.Menu = inFrame[bool](t, b, `d.getElementById('nav-menu').matches(':popover-open')`)
		return s
	}
	inFrame[bool](t, b, `(d.querySelector('.frame-drawer-open').focus(), true)`)
	press(kb.Enter)
	inFrame[bool](t, b, `(d.getElementById('nav-menu-open').focus(), true)`)
	press(kb.ArrowDown)
	if got := now(); got.Hash != "#nav" || !got.Shown || !got.Menu || got.Focus != "nav-rename" || len(got.Inert) != 4 {
		t.Fatalf("menu opened in the drawer: %+v, want both open and focus on nav-rename", got)
	}
	press(kb.Escape)
	if got := now(); got.Hash != "#nav" || !got.Shown || got.Menu || got.Focus != "nav-menu-open" || got.Expanded != "true" || len(got.Inert) != 4 {
		t.Fatalf("first Escape: %+v, want only the menu closed and focus on its opener", got)
	}
	press(kb.Escape)
	if got := now(); got.Hash != "" || got.Shown || got.Menu || got.Focus != "frame-drawer-open" || got.Expanded != "false" || len(got.Inert) != 0 {
		t.Fatalf("second Escape: %+v, want the drawer closed and focus on its control", got)
	}
}
