//go:build scenario

package sessionshare_test

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/llm/vocab names the roles of the messages the owner's session records while the viewer watches
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// Two Chrome profiles on the composed web product: the owner shares a session
// through its Share action, and the invited browser gets the live transcript
// under the banner, and nothing it could act with: no composer, no session
// list, no answer or image-load control, no share control.
//
//dsh:test DH-T-XSHARE-4
func TestInvitedBrowserWatchesLiveReadOnly(t *testing.T) {
	p := bootWeb(t)
	log := p.session(t, "shared")
	t.Cleanup(func() { _ = log.Close(context.Background()) })
	if err := p.session(t, "other").Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	say(t, log, vocab.RoleUser, "u1", "before the share")

	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	profiles := shortT{t}.TempDir()
	owner := scenario.OpenBrowser(t, filepath.Join(profiles, "owner"))
	ok(owner.Navigate(must(p.signIn.Mint())))
	ok(owner.Navigate(p.origin + "/sessions/shared"))
	ok(owner.WaitVisible("#share-action"))
	// The action is a link until the page's scripts have run; then it opens the
	// panel in place.
	ok(must2(scenario.Eval[bool](owner, `new Promise(done => { const go = () => setTimeout(() => done(true)); document.readyState === "complete" ? go() : addEventListener("load", go) })`)))
	ok(owner.Click("#share-action"))
	ok(owner.WaitVisible("#share-acknowledged"))
	if at := must(scenario.Eval[string](owner, `location.pathname + " htmx " + typeof window.htmx`)); at != "/sessions/shared htmx object" {
		t.Fatalf("the Share action took the owner's page to %s, want the panel opened in the session page", at)
	}
	// htmx binds what it swapped in once the swap settles.
	settled := func() {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); !must(scenario.Eval[bool](owner, `!document.querySelector(".htmx-request, .htmx-added, .htmx-settling, .htmx-swapping")`)); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("the owner's page never settled")
			}
		}
	}
	settled()
	ok(owner.Click("#share-acknowledged"))
	ok(owner.Click("#share-create-submit"))
	ok(owner.WaitVisible("#share-invite-link"))
	invite := must(scenario.Eval[string](owner, `document.querySelector("#share-invite-link").value`))
	if at := must(scenario.Eval[string](owner, `location.pathname`)); at != "/sessions/shared" {
		t.Fatalf("sharing took the owner's page to %s, want it to stay on the session", at)
	}
	// The create redraws the header (the badge); the panel with the one-time link
	// must outlive it, then close.
	ok(owner.WaitVisible(".share-badge"))
	if !must(scenario.Eval[bool](owner, `!!document.querySelector("#share-invite-link")`)) {
		t.Fatal("the invitation went when the badge was drawn")
	}
	settled()
	ok(owner.Click("#share-panel-close"))
	if !strings.HasPrefix(invite, p.origin+"/") {
		t.Fatalf("the panel shows the invitation %q, want one of %s", invite, p.origin)
	}

	viewer := scenario.OpenBrowser(t, filepath.Join(profiles, "viewer"))
	ok(viewer.Navigate(invite))
	ok(viewer.WaitVisible("#share-banner"))
	// shows waits for want in b's page, which is never reloaded.
	shows := func(who string, b *scenario.Browser, want string) {
		t.Helper()
		for end := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			if must(scenario.Eval[bool](b, `document.body.innerText.includes(`+strconv.Quote(want)+`)`)) {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("the %s's page never showed %q:\n%s", who, want, must(b.Text("body")))
			}
		}
	}
	shows("viewer", viewer, "before the share")
	ok(must2(scenario.Eval[bool](viewer, `window.sameDocument = true`)))
	ok(must2(scenario.Eval[bool](owner, `window.sameDocument = true`)))

	say(t, log, vocab.RoleUser, "u2", "sent while watched")
	say(t, log, vocab.RoleAssistant, "a1", "answered while watched ![pic](https://img.invalid/live.png)")
	for who, b := range map[string]*scenario.Browser{"owner": owner, "viewer": viewer} {
		shows(who, b, "sent while watched")
		shows(who, b, "answered while watched")
		shows(who, b, "https://img.invalid/live.png")
		if !must(scenario.Eval[bool](b, `window.sameDocument === true`)) {
			t.Errorf("the %s's page was reloaded; the transcript must arrive on the stream", who)
		}
	}

	count := func(b *scenario.Browser, sel string) int {
		t.Helper()
		return must(scenario.Eval[int](b, `document.querySelectorAll(`+strconv.Quote(sel)+`).length`))
	}
	// Each control is on the owner's page, so its absence from the viewer's is
	// the viewer's, not a renamed selector.
	for _, sel := range []string{"#composer-text", ".ri-slot form", "#share-action", "[data-share-stop]", `a[href="/sessions/other"]`} {
		if count(owner, sel) == 0 {
			t.Errorf("the owner's page has no %s", sel)
		}
		if n := count(viewer, sel); n != 0 {
			t.Errorf("the viewer's page has %d of %s, want none", n, sel)
		}
	}
	for _, sel := range []string{".ia form", ".ia button", ".grant-strip button", ".ri-slot img"} {
		if n := count(viewer, sel); n != 0 {
			t.Errorf("the viewer's page has %d of %s, want none", n, sel)
		}
	}
}

// must2 drops a script's value and keeps its error.
func must2[T any](_ T, err error) error { return err }
