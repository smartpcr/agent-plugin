//go:build scenario

package shell_test

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// restart stops srv, which f stands before, and serves release on its address.
func restart(t *testing.T, srv *httptest.Server, f *faults, release string) {
	t.Helper()
	addr := srv.Listener.Addr().String()
	f.stop()
	serveRelease(t, addr, release)
}

const releaseHidden = `document.getElementById('release-notice').hidden`

// holds is expr as a condition that a navigation under way does not fail.
func holds(b *scenario.Browser, expr string) func() bool {
	return func() bool {
		ok, err := scenario.Eval[bool](b, expr)
		return err == nil && ok
	}
}

// TestReloadPromptAfterAnotherRelease is P-266 (2): a page one release drew,
// live again on a host of another, offers a reload and never reloads by itself;
// on the same release, or with either release unknown, it offers none.
func TestReloadPromptAfterAnotherRelease(t *testing.T) {
	// Eight attempts take 25 s, so the next host is up well before the page stalls.
	t.Setenv("DSH_TEST_RECONNECT_SCALE", "0.2")

	t.Run("another release", func(t *testing.T) {
		srv, f, _ := serveRelease(t, "", "r1")
		b := open(t, srv)
		await(t, "the page to go live", 20*time.Second, func() bool { return state(t, b) == "live" })
		if !eval[bool](t, b, `(() => { window.__mark = true; return `+releaseHidden+`; })()`) {
			t.Fatal("the page offers a reload on its own release")
		}
		restart(t, srv, f, "r2")
		await(t, "the reload prompt", 40*time.Second, holds(b, `!`+releaseHidden+` && document.getElementById('ui-state').dataset.state === 'live'`))
		if got := eval[string](t, b, `document.getElementById('ui-state').dataset.release`); got != "r1" {
			t.Fatalf("the page's own release reads %q, want r1", got)
		}
		broke(t, 30*time.Second, func() bool { return !eval[bool](t, b, `window.__mark === true`) })
		if !eval[bool](t, b, `window.__mark === true && !`+releaseHidden) {
			t.Fatal("the page reloaded by itself, or took the prompt back, within 30 s")
		}
		if err := b.Click("#release-reload"); err != nil {
			t.Fatal(err)
		}
		await(t, "the reloaded page of r2", 20*time.Second,
			holds(b, `window.__mark === undefined && document.getElementById('ui-state').dataset.release === 'r2' && `+releaseHidden))
	})

	for _, c := range []struct{ name, page, host string }{
		{"same release", "r1", "r1"},
		{"page release unknown", "", "r2"},
		{"host release unknown", "r1", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, f, _ := serveRelease(t, "", c.page)
			b := open(t, srv)
			await(t, "the page to go live", 20*time.Second, func() bool { return state(t, b) == "live" })
			eval[bool](t, b, `document.getElementById('release-notice').__old = true`)
			restart(t, srv, f, c.host)
			await(t, "the redrawn notices region", 40*time.Second, holds(b, `!document.getElementById('release-notice').__old && document.getElementById('ui-state').dataset.state === 'live'`))
			broke(t, time.Second, func() bool { return !eval[bool](t, b, releaseHidden) })
			if !eval[bool](t, b, releaseHidden+` && document.getElementById('release-notice').dataset.release === '`+c.host+`'`) {
				t.Errorf("a page of release %q offers a reload on a host of %q", c.page, c.host)
			}
		})
	}
}
