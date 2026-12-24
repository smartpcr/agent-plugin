//go:build scenario

package sessionshare_test

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/llm/vocab names the roles of the messages the owner's session records while the viewer watches
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// Two Chrome profiles on the composed web product: the owner shares a session
// through its Share action, and the invited browser gets the live transcript
// under the banner, and nothing it could act with: no composer, no session
// list, no answer or image-load control, no share control. After the owner stops the
// share, a reload says that it ended.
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
	// Clicked in one script: the stream's first header update may replace the link.
	ok(must2(scenario.Eval[bool](owner, `document.querySelector("#share-action").click(), true`)))
	ok(owner.WaitVisible("#share-acknowledged"))
	if at := must(scenario.Eval[string](owner, `location.pathname + " htmx " + typeof window.htmx`)); at != "/sessions/shared htmx object" {
		t.Fatalf("the Share action took the owner's page to %s, want the panel opened in the session page", at)
	}
	// htmx binds what it swapped in once the swap settles.
	settled := func() {
		t.Helper()
		if !becomes(owner, `!document.querySelector(".htmx-request, .htmx-added, .htmx-settling, .htmx-swapping")`) {
			t.Fatal("the owner's page never settled")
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
		if !becomes(b, `document.body.innerText.includes(`+strconv.Quote(want)+`)`) {
			t.Fatalf("the %s's page never showed %q:\n%s", who, want, must(b.Text("body")))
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
	for _, sel := range []string{"#composer-text", ".ri-slot form", "#share-action", "[data-share-stop]", `a[href="/sessions/other"]`,
		"a.brand", "form", "#theme-menu", "#keymap-open", "dsh-notify"} {
		if count(owner, sel) == 0 {
			t.Errorf("the owner's page has no %s", sel)
		}
		if n := count(viewer, sel); n != 0 {
			t.Errorf("the viewer's page has %d of %s, want none", n, sel)
		}
	}
	for _, sel := range []string{".ia form", ".ia button", ".grant-strip button", ".ri-slot img", `[hx-post="/auth/sign-out"]`} {
		if n := count(viewer, sel); n != 0 {
			t.Errorf("the viewer's page has %d of %s, want none", n, sel)
		}
	}

	// Read before the stop, whose reload is answered 401.
	if errs := viewer.Evidence().ConsoleErrors; len(errs) != 0 {
		t.Errorf("the viewer's console shows %q, want no error while it watches", errs)
	}

	// The owner stops the share from its page: the badge goes, and the viewer's
	// reload says why it can read no more.
	settled()
	ok(owner.Click("[data-share-stop]"))
	if !becomes(owner, `!document.querySelector(".share-badge")`) {
		t.Fatal("the owner's page still shows the badge of the stopped share")
	}
	ok(viewer.Navigate(p.origin + "/sessions/shared"))
	shows("viewer", viewer, "This share has ended.")
	if text := must(viewer.Text("body")); strings.Contains(text, "before the share") {
		t.Errorf("the viewer still reads the transcript after the stop:\n%s", text)
	}
}

// An invitation clicked on a page of another site (webmail, a chat) admits its
// browser. The click is a cross-site navigation and stays one through every
// redirect, so an exchange that redirected would spend the invitation and have
// the session page refused.
//
//dsh:test DH-T-XSHARE-2
func TestInvitationClickedOnAnotherSiteAdmitsItsViewer(t *testing.T) {
	p := bootWeb(t)
	log := p.session(t, "shared")
	t.Cleanup(func() { _ = log.Close(context.Background()) })
	say(t, log, vocab.RoleUser, "u1", "before the share")
	owner, token := p.signInBy(t, must(p.signIn.Mint()))
	invite := p.create(t, "/sessions/shared/shares", owner, token)

	mail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><title>mail</title><a id="invite" href="%s">join me</a>`, html.EscapeString(invite))
	}))
	t.Cleanup(mail.Close)
	// The host is at 127.0.0.1, so localhost is another site.
	if !strings.HasPrefix(p.origin, "http://127.0.0.1:") {
		t.Fatalf("the host's origin is %s, want one on 127.0.0.1", p.origin)
	}
	inbox := strings.Replace(mail.URL, "127.0.0.1", "localhost", 1)

	viewer := scenario.OpenBrowser(t, filepath.Join(shortT{t}.TempDir(), "viewer"))
	for _, err := range []error{viewer.Navigate(inbox), viewer.Click("#invite")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	// A refusal is waited for too, so that it fails here and not at the browser's deadline.
	if err := viewer.WaitVisible("#share-banner, .notice-error"); err != nil {
		t.Fatal(err)
	}
	if !must(scenario.Eval[bool](viewer, `!!document.querySelector("#share-banner")`)) {
		t.Fatalf("the clicked invitation did not open the shared session:\n%s", must(viewer.Text("body")))
	}
	if at := must(scenario.Eval[string](viewer, `location.href`)); at != p.origin+"/sessions/shared" {
		t.Errorf("the viewer ended at %s, want the shared session", at)
	}
	if from := must(scenario.Eval[string](viewer, `document.referrer`)); from != "" {
		t.Errorf("the session page was sent the referrer %q, want none", from)
	}
	if errs := viewer.Evidence().ConsoleErrors; len(errs) != 0 {
		t.Errorf("the viewer's console shows %q, want no error on the way in", errs)
	}
}

// becomes waits, in b's page, until the script condition cond holds, and reports
// whether it did within 20 s.
func becomes(b *scenario.Browser, cond string) bool {
	return must(scenario.Eval[bool](b, `new Promise(done => {
		const end = Date.now() + 20000;
		const look = () => (`+cond+`) ? done(true) : Date.now() > end ? done(false) : setTimeout(look, 50);
		look();
	})`))
}

// must2 drops a script's value and keeps its error.
func must2[T any](_ T, err error) error { return err }
