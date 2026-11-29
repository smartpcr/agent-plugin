//go:build scenario

package dock_test

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/dock"
)

// region is one region as the browser drew it.
type region struct {
	Width float64 `json:"w"`
	Shown bool    `json:"shown"`
	Fixed bool    `json:"fixed"`
}

type drawn struct {
	Nav, Main, Aside region
}

// measure loads the frame regions under the real stylesheet in an iframe w
// pixels wide, the aside holding content when it is requested open and the
// navigation targeted when the drawer is.
func measure(t *testing.T, b *browser.Browser, w int, s dock.State) drawn {
	t.Helper()
	aside, hash := 0, ""
	if s.AsideOpen {
		aside = 1
	}
	if s.NavOpen {
		hash = "#nav"
	}
	got, err := browser.Eval[drawn](b, fmt.Sprintf(`(async () => {
  const f = document.createElement('iframe');
  f.style.cssText = 'border:0;display:block;width:%dpx;height:600px';
  const loaded = new Promise((r) => { f.onload = r; });
  f.src = '/frame?aside=%d%s';
  document.body.replaceChildren(f);
  await loaded;
  const d = f.contentDocument;
  const one = (id) => {
    const e = d.getElementById(id);
    const cs = f.contentWindow.getComputedStyle(e);
    return { w: e.getBoundingClientRect().width, shown: cs.display !== 'none', fixed: cs.position === 'fixed' };
  };
  return { Nav: one('nav'), Main: one('main'), Aside: one('aside') };
})()`, w, aside, hash))
	if err != nil {
		t.Fatalf("measure %d: %v", w, err)
	}
	return got
}

func near(got float64, want int) bool { return math.Abs(got-float64(want)) <= 1 }

// The stylesheet draws the frame ui/dock arranges: at every width the
// navigation's form and width, the side panel open, folded or in front, and
// #main's width are those of Arrange, with #main never under CentreMin where it
// is drawn beside other regions.
//
//dsh:test DH-T-UIKIT-12
func TestStylesheetDrawsArrangeInABrowser(t *testing.T) {
	browser.Require(t)
	mux := http.NewServeMux()
	mux.Handle(assets.Mount, http.StripPrefix(assets.Mount, http.FileServerFS(assets.Served())))
	mux.HandleFunc("/frame", func(w http.ResponseWriter, r *http.Request) {
		aside := ""
		if r.URL.Query().Get("aside") == "1" {
			aside = "Panel"
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>frame</title><link rel="icon" href="data:,">`+
			`<link rel="stylesheet" href="%s"></head><body><div id="notices"></div><nav id="nav">Nav</nav>`+
			`<header id="header">Header</header><main id="main">Main</main><aside id="aside">%s</aside></body></html>`,
			assets.URL(assets.Style), aside)
	})
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>host</title><link rel="icon" href="data:,"></head><body></body></html>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	b, err := browser.New(ctx, filepath.Join(t.TempDir(), "profile"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if errs := b.Evidence().ConsoleErrors; len(errs) != 0 {
			t.Errorf("console errors: %q", errs)
		}
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := b.Navigate(srv.URL + "/"); err != nil {
		t.Fatal(err)
	}

	states := map[string]dock.State{
		"aside open":  {AsideOpen: true},
		"aside shut":  {},
		"drawer open": {NavOpen: true, AsideOpen: true},
	}
	for _, w := range []int{360, 767, 800, 900, 1024, 1240, 1280, 1920} {
		for name, s := range states {
			if s.NavOpen && w >= dock.Narrow {
				continue
			}
			l := dock.Arrange(s, w)
			got := measure(t, b, w, s)
			at := fmt.Sprintf("%d px, %s", w, name)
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
