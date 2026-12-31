//go:build scenario

package scenarios

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

const (
	// webapp3Tail is the length of the answer a page is drawing now.
	webapp3Tail = `(document.querySelector('#transcript-live .t-assistant.t-live')?.textContent || '').length`

	// webapp3SignIns is the number of sign-in notices a page shows (P-266 (3)).
	webapp3SignIns = `[...document.querySelectorAll('#notices [data-notice="signin"]')].filter((e) => e.checkVisibility()).length`

	// webapp3Gone is true while a page says that the host is not reachable.
	webapp3Gone = `!!document.querySelector('#product-gone')?.checkVisibility()`

	// webapp3Offered is true while a page shows the reload prompt (P-266 (2)).
	webapp3Offered = `!!document.querySelector('#release-notice')?.checkVisibility()`
)

// TestASecondDeviceFollowsTheSessionAndAReplacedHostOffersAReload is
// DH-E-WEBAPP-3 (docs/harness/areas/app-web.md; Stage 3.8, batch 50.9;
// M5-TC-13; DH-D-WEBAPP-5).
//
// Given two machines on one network with a browser on each, release N serving
// TLS under a certificate the second machine trusts, and N+1 beside it. When (1)
// the host is started and opened here, `dsh web --no-open` runs again, the owner
// chooses a language in Settings, General, and the second machine, whose browser
// asks for another, opens the link the running host printed; (2) a message is sent
// here; (3) a draft is typed there; (4) the host is stopped, N+1 is put in the
// place of N by hand and started. Then (1) both show the session, the second
// command said where to look and printed no link, the first page shows a sign-in
// notice, and the second has no "open in" action and the owner's language; (2)
// both draw the answer as it streams; (3) the first, opening the session again, shows
// the draft; (4) both say
// "host not reachable", then offer the reload, neither reloads by itself, and
// after choosing it each is a page of N+1 with the draft still in the second's
// composer.
//
// TEC-3 preflight: chromium here; the second machine's browser is on another
// machine, answers, and loads the host's sign-in page before anyone signs in; both
// releases' manifests and archives verify. An input the
// run lacks records "dropped (environment unavailable: <service>)" (D-M5-5) and a
// failing check "fail (preflight: <service>)"; neither skips.
//
// Cleanup: the host is stopped and the N binary restored here;
// DSH_SCENARIO_WEBAPP3_CLEANUP (over {keep}) removes the certificate from the
// second machine's trust store; the home and both programs go with the test.
//
// Inputs: DSH_SECOND_BROWSER_URL (the DevTools address of the second machine's
// Chromium), DSH_UPDATE_FEED_URL (N under previous/stable, N+1 under stable, as
// in DH-E-ELECTRONUPDATER-2), DSH_SCENARIO_WEBAPP3_LAYER (the web profile's layer
// over {workspace}: a fixed network address, the certificate and the model
// route, and no language), DSH_SCENARIO_WEBAPP3_ROUTE and _MODEL,
// DSH_SCENARIO_WEBAPP3_LANG (the language the owner chooses, one the second
// browser does not ask for) and DSH_SCENARIO_WEBAPP3_CLEANUP.
//
//dsh:scenario DH-E-WEBAPP-3
func TestASecondDeviceFollowsTheSessionAndAReplacedHostOffersAReload(t *testing.T) {
	scenario.Run(t, "DH-E-WEBAPP-3", scenario.Needs{Deadline: 45 * time.Minute}, func(s *scenario.S) {
		m5Cleanup(t, s, "DSH_SCENARIO_WEBAPP3_CLEANUP", "removes the certificate from the second machine's trust store")
		first := m5Chromium(t, s)
		devtools := m5Input(t, svcSecondMachine, "DSH_SECOND_BROWSER_URL", "the DevTools address (ws:// or http://host:port) of the Chromium on the second machine")
		m5Preflight(t, svcSecondMachine, onAnotherMachine("DSH_SECOND_BROWSER_URL", devtools))
		second := m5Closes(s, chromiumOn(t, devtools))
		m5Preflight(t, svcSecondMachine, second.attach())
		feed := strings.TrimSuffix(m5Input(t, svcPublishedRelease, "DSH_UPDATE_FEED_URL", "the private test-key feed's root"), "/")
		n, err := updater2Release(feed + "/previous")
		m5Preflight(t, svcPublishedRelease, err)
		next, err := updater2Release(feed)
		m5Preflight(t, svcPublishedRelease, err)
		t.Logf("evidence: versions: N %s, N+1 %s", n.version, next.version)
		route := need(t, "DSH_SCENARIO_WEBAPP3_ROUTE", "the model route the layer configures")
		model := need(t, "DSH_SCENARIO_WEBAPP3_MODEL", "a model the route accepts")
		lang := need(t, "DSH_SCENARIO_WEBAPP3_LANG", "the owner's language, as a page's lang attribute reads it")

		// The layer is the home's own, so the second command is the bare one.
		profileLayer(t, s.Home, "web", layerInput(t, "DSH_SCENARIO_WEBAPP3_LAYER", "the web profile's layer serving TLS on a fixed network address",
			map[string]string{"workspace": s.Workspace}))
		bin := updater2Unpack(t, filepath.Join(s.TempDir(), "install"), n)
		start := func(step string) (*dshHost, string) {
			t.Helper()
			h := startDshOnTerminal(t, []string{"DSH_HOME=" + s.Home}, bin, "--home", s.Home, "web", "--no-open")
			m5StopFirst(t, s, h.Host)
			return h, h.waitFor(t, 2*time.Minute, step+" a launch link", func(out string) string { return launchLink.FindString(plainText(out)) })
		}
		s.Cleanup(func() { // after the hosts stop: cleanups run newest first
			if err := os.WriteFile(bin, n.program, 0o755); err != nil {
				t.Errorf("restoring the N binary: %v", err)
			}
		})
		t.Logf("evidence: binary sha256 before update: %s", updater2Sum(t, bin))

		// (1) Both machines open the session.
		h, link := start("(1)")
		if !strings.HasPrefix(link, "https://") {
			t.Fatalf("(1) the host's link is %s, want one over TLS", originOf(link))
		}
		m5Preflight(t, svcSecondMachine, webapp3LoadsSignIn(second, originOf(link)))
		origin := first.signIn(t, link)
		sid := first.newSessionOn(t, origin, s.Workspace, route, model)
		var before int
		first.eval(t, webapp3SignIns, &before)
		if before != 0 {
			t.Errorf("(1) the first page shows %d sign-in notices before the second machine signs in, want none", before)
		}
		r := runDsh(t, 2*time.Minute, []string{"DSH_HOME=" + s.Home}, bin, "--home", s.Home, "web", "--no-open")
		if out := plainText(r.stdout + r.stderr); r.code != 0 || !strings.Contains(out, "terminal of the host") || launchLink.MatchString(out) {
			t.Errorf("(1) the second `dsh web --no-open` exited %d, want where to look and no link", r.code)
		}
		link = h.waitFor(t, time.Minute, "(1) a second launch link", func(out string) string {
			if links := launchLink.FindAllString(plainText(out), -1); len(links) > 1 && links[len(links)-1] != links[0] {
				return links[len(links)-1]
			}
			return ""
		})
		// The owner chooses the language here before the second machine signs in (P-273 (7)).
		if err := first.active(t).Navigate(origin + "/settings?section=general"); err != nil {
			t.Fatalf("(1) opening Settings, General: %v", err)
		}
		first.awaitTrue(t, time.Minute, "(1) the language choice in Settings, General", `document.readyState === 'complete' && document.querySelector('#general-language-choice')`)
		// A layer or a cookie that carried the language would show it already.
		var own string
		first.eval(t, fmt.Sprintf(`(() => { document.querySelector('#general-language-choice').value = %s; return document.documentElement.lang; })()`, jsString(lang)), &own)
		if own == lang {
			t.Errorf("(1) the first page is in %q before the owner chooses it", own)
		}
		if err := first.active(t).Click("#general-language-apply"); err != nil {
			t.Fatalf("(1) choosing the language %q: %v", lang, err)
		}
		first.awaitTrue(t, time.Minute, "(1) the first page in the owner's language", fmt.Sprintf(`document.readyState === 'complete' && document.documentElement.lang === %s`, jsString(lang)))
		first.openSession(t, origin, sid)
		second.signIn(t, link)
		for name, c := range map[string]*chromium{"first": first, "second": second} {
			c.awaitTrue(t, time.Minute, "(1) the session list on the "+name+" machine", fmt.Sprintf(`document.querySelector('#nav-list a[href*=%s]')`, jsString("/sessions/"+sid)))
		}
		first.awaitTrue(t, time.Minute, "(1) the notice of the second machine's sign-in on the first page", webapp3SignIns+` === 1`)
		second.openSession(t, origin, sid)
		var there struct {
			Lang, Browser string
			OpenIn        int
			Items         int
		}
		second.eval(t, fmt.Sprintf(`fetch(%s).then((r) => ({OpenIn: r.status, Lang: document.documentElement.lang, Browser: navigator.language,
  Items: document.querySelectorAll('[id^="open-in-"]').length}))`, jsString("/sessions/"+sid+"/open-in")), &there)
		if there.OpenIn != 404 || there.Items != 0 {
			t.Errorf("(1) the second machine is offered \"open in\": status %d, %d items", there.OpenIn, there.Items)
		}
		if there.Lang != lang || strings.HasPrefix(there.Browser, lang) {
			t.Errorf("(1) the second page's language is %q for a browser asking for %q, want the owner's %q against the browser's own", there.Lang, there.Browser, lang)
		}

		// (2) Both draw the answer while it streams: each is seen growing.
		first.awaitTrue(t, time.Minute, "(2) the first page live", uiconvLive)
		second.awaitTrue(t, time.Minute, "(2) the second page live", uiconvLive)
		first.prompt(t, "Count from 1 to 300 in words, one per line, and write nothing else.")
		lengths := map[*chromium]int{first: 0, second: 0}
		growths := map[*chromium]int{}
		if !pollUntil(5*time.Minute, 100*time.Millisecond, func() bool {
			for c, was := range lengths {
				var is int
				c.eval(t, webapp3Tail, &is)
				if was > 0 && is > was {
					growths[c]++
				}
				lengths[c] = is
			}
			return growths[first] >= 2 && growths[second] >= 2
		}) {
			t.Fatalf("(2) the live answer grew %d times on the first machine and %d on the second, want both to stream it", growths[first], growths[second])
		}
		for _, c := range []*chromium{first, second} {
			c.awaitTrue(t, 10*time.Minute, "(2) the turn's end", uiconvIdle)
		}

		// (3) The draft typed on the second machine is the host's record (DH-ADR-UICHAT-4),
		// saved after a pause in typing: the first machine shows it on opening the session.
		const draft = "webapp3 unsent draft"
		if err := second.active(t).SendKeys("#composer-text", draft); err != nil {
			t.Fatalf("(3) typing the draft: %v", err)
		}
		drafted := fmt.Sprintf(`document.querySelector('#composer-text')?.value === %s`, jsString(draft))
		var shown bool
		if !pollUntil(time.Minute, 2*time.Second, func() bool {
			first.openSession(t, origin, sid)
			first.eval(t, drafted, &shown)
			return shown
		}) {
			t.Fatal("(3) the first machine, opening the session again, does not show the draft typed on the second")
		}

		// (4) N+1 takes N's place by hand. The mark is lost by any reload.
		both := map[string]*chromium{"first": first, "second": second}
		for name, c := range both {
			var early bool
			if c.eval(t, webapp3Offered, &early); early {
				t.Errorf("(4) the %s page offers a reload while N still serves it", name)
			}
			var ok bool
			c.eval(t, `(window.__webapp3 = true)`, &ok)
		}
		stopHost(t, h)
		for name, c := range both {
			c.awaitTrue(t, 2*time.Minute, "(4) \"host not reachable\" on the "+name+" machine", webapp3Gone)
		}
		if err := os.WriteFile(bin, next.program, 0o755); err != nil {
			t.Fatalf("(4) putting N+1 in N's place: %v", err)
		}
		t.Logf("evidence: binary sha256 after update: %s", updater2Sum(t, bin))
		_, link = start("(4)")
		if at := originOf(link); at != origin {
			t.Fatalf("(4) N+1 serves %s, not N's %s: the layer must fix the address", at, origin)
		}
		for name, c := range both {
			c.awaitTrue(t, 2*time.Minute, "(4) the "+name+" page reaches the host again", `!(`+webapp3Gone+`)`)
			c.awaitTrue(t, 2*time.Minute, "(4) the reload prompt on the "+name+" machine", webapp3Offered)
		}
		hold(t, 30*time.Second)
		for name, c := range both {
			var kept bool
			c.eval(t, `window.__webapp3 === true`, &kept)
			if !kept {
				t.Errorf("(4) the %s page reloaded by itself", name)
			}
			if err := c.active(t).Click("#release-reload"); err != nil {
				t.Fatalf("(4) choosing the reload on the %s page: %v", name, err)
			}
			c.awaitTrue(t, time.Minute, "(4) the reloaded "+name+" page", `window.__webapp3 === undefined && document.querySelector('#composer-text')`)
			var release string
			c.eval(t, `document.querySelector('#ui-state')?.dataset.release || ''`, &release)
			if !strings.Contains(release, next.version) {
				t.Errorf("(4) after the reload the %s page is from %q, want N+1 %s", name, release, next.version)
			}
		}
		second.awaitTrue(t, time.Minute, "(4) the draft still in the second machine's composer", drafted)
	})
}

// webapp3LoadsSignIn is nil when c, signed in nowhere, loads the page that asks
// for the sign-in from the host at origin: its reason is on the page in every
// language, and a refused certificate or address shows another page or none.
func webapp3LoadsSignIn(c *chromium, origin string) error {
	status, page, err := c.loaded(origin + "/")
	if err != nil {
		return fmt.Errorf("loading %s/ there: %w", origin, err)
	}
	if status != http.StatusUnauthorized || !strings.Contains(page, "auth/unauthorized") {
		return fmt.Errorf("%s/ answers %d there, without the request to sign in", origin, status)
	}
	return nil
}
