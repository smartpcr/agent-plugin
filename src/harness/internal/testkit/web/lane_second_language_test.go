//go:build scenario

package web

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/access names the owner whose stored language the lane seeds
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/session/store/sqlite opens the home's embedded SQLite store to seed the owner's language
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/storage/home names the dsh home directory the seeded store and the built dsh web share
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/prefs writes the owner's language as the product stores it
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
)

// seedLanguage stores tag as the owner's language on the home at root. It names
// the preference itself, so that it also compiles on a tree without it.
func seedLanguage(tag string) func(t *testing.T, root, wd string) {
	return func(t *testing.T, root, _ string) {
		t.Helper()
		ctx := context.Background()
		db, err := sqlite.OpenHome(ctx, home.New(root))
		if err != nil {
			t.Fatalf("open storage.db: %v", err)
		}
		defer func() {
			if err := db.Close(ctx); err != nil {
				t.Errorf("close storage.db: %v", err)
			}
		}()
		open := func() prefs.Pref[string] {
			store, err := prefs.Open(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			p, err := prefs.Define(store, "ui.language", "")
			if err != nil {
				t.Fatal(err)
			}
			return p
		}
		if err := open().Set(ctx, access.OwnerPrincipal(), tag); err != nil {
			t.Fatal(err)
		}
		if got := open().Get(ctx, access.OwnerPrincipal()); got != tag {
			t.Fatalf("the seeded language reads %q, want %q", got, tag)
		}
	}
}

// openAsking opens a browser profile of its own that asks for language, and
// checks that against the Accept-Language a server gets from it. The profile
// is not the lane's own, whose language is the machine's.
func openAsking(t *testing.T, language string, life time.Duration) *scenario.Browser {
	t.Helper()
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "asks-"+language), life,
		scenario.BrowserFlag{Name: "accept-lang", Value: language})
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<!doctype html><title>asks</title><p id=asks>"+html.EscapeString(rq.Header.Get("Accept-Language"))+"</p>")
	}))
	t.Cleanup(echo.Close)
	if err := b.Navigate(echo.URL); err != nil {
		t.Fatalf("read the language the browser asks for: %v", err)
	}
	asks, err := scenario.Eval[string](b, `document.querySelector('#asks').textContent`)
	if err != nil {
		t.Fatal(err)
	}
	if first, _, _ := strings.Cut(asks, ","); first != language {
		t.Fatalf("the browser sends Accept-Language: %q, want %s first", asks, language)
	}
	return b
}

// signIn opens the host behind the proxy in the run's browser by a launch link
// of its own.
func (r *laneRun) signIn(t *testing.T) {
	t.Helper()
	if err := r.b.Navigate(r.proxy.URL() + strings.TrimPrefix(r.in.SignInAgain(t), r.in.URL)); err != nil {
		t.Fatalf("sign the browser in: %v", err)
	}
}

// TestLaneSecondBrowserFollowsTheStoredLanguage is P-273 (3): a second browser
// profile, which asks for German, gets the language the owner stored before the
// host started, on its page and in the fragments of its stream. The first asks
// for English.
func TestLaneSecondBrowserFollowsTheStoredLanguage(t *testing.T) {
	lane := startLaneSeeded(t, "", seedLanguage("zh"), laneText("m1", laneAnswer))
	profile := func(asks string) *laneRun {
		r := &laneRun{in: lane.in, b: openAsking(t, asks, scenario.BrowserLife), proxy: lane.proxy, work: lane.work, home: lane.home}
		r.signIn(t)
		r.open(t)
		got, err := scenario.Eval[string](r.b, `document.documentElement.lang`)
		if err != nil {
			t.Fatal(err)
		}
		if got != "zh" {
			t.Errorf(`the page of the browser that asks for %s has <html lang=%q>, want "zh"`, asks, got)
		}
		return r
	}
	first, second := profile("en"), profile("de")

	// Only what the stream adds after this counts; the first browser sends.
	if _, err := scenario.Eval[bool](second.b, `(() => {
  window.laneAdded = '';
  new MutationObserver((ms) => { for (const m of ms) for (const n of m.addedNodes) window.laneAdded += n.outerHTML || n.textContent; })
    .observe(document.querySelector('#transcript'), { childList: true, subtree: true });
  return true;
})()`); err != nil {
		t.Fatal(err)
	}
	first.send(t, "Read the note.")
	second.waitFor(t, "the answer on the second browser's stream", `window.laneAdded.includes('`+laneAnswer+`')`)
	second.waitFor(t, "a Chinese fragment on the second browser's stream", `/\p{Script=Han}/u.test(window.laneAdded)`)
	if w := lane.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
