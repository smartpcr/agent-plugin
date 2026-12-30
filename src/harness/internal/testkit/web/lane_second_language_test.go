//go:build scenario

package web

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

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

// TestLaneSecondBrowserFollowsTheStoredLanguage is P-273 (3): a second browser
// profile, which asks for German, gets the language the owner stored before the
// host started, on its page and in the fragments of its stream.
func TestLaneSecondBrowserFollowsTheStoredLanguage(t *testing.T) {
	r := startLaneSeeded(t, "", seedLanguage("zh"), laneText("m1", laneAnswer))
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "second"), scenario.BrowserLife,
		scenario.BrowserFlag{Name: "accept-lang", Value: "de"})
	second := &laneRun{in: r.in, b: b, proxy: r.proxy, work: r.work, home: r.home}
	if err := b.Navigate(r.proxy.URL() + strings.TrimPrefix(r.in.SignInAgain(t), r.in.URL)); err != nil {
		t.Fatalf("sign the second browser in: %v", err)
	}
	for _, p := range []struct {
		name, asks string
		run        *laneRun
	}{{"first", "en", r}, {"second", "de", second}} {
		p.run.open(t)
		got, err := scenario.Eval[[]string](p.run.b, `[navigator.language, document.documentElement.lang]`)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(got[0], p.asks) {
			t.Fatalf("the %s browser asks for %q, want %s", p.name, got[0], p.asks)
		}
		if got[1] != "zh" {
			t.Errorf(`the %s browser's page has <html lang=%q>, want "zh"`, p.name, got[1])
		}
	}

	// Only what the stream adds after this counts; the first browser sends.
	if _, err := scenario.Eval[bool](b, `(() => {
  window.laneAdded = '';
  new MutationObserver((ms) => { for (const m of ms) for (const n of m.addedNodes) window.laneAdded += n.outerHTML || n.textContent; })
    .observe(document.querySelector('#transcript'), { childList: true, subtree: true });
  return true;
})()`); err != nil {
		t.Fatal(err)
	}
	r.send(t, "Read the note.")
	second.waitFor(t, "the answer on the second browser's stream", `window.laneAdded.includes('`+laneAnswer+`')`)
	second.waitFor(t, "a Chinese fragment on the second browser's stream", `/\p{Script=Han}/u.test(window.laneAdded)`)
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
