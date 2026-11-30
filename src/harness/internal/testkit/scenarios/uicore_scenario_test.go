//go:build scenario

package scenarios

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport the C86 operator-step scenarios drive headless Chromium through the browser lane's driver (impl.md Stage 5.1); it reaches no product internals
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// uicoreBound bounds each wait of the UICORE scenarios but the 2 s live bound.
const uicoreBound = 90 * time.Second

// uicore1Live is how soon after its layer changes the open page loses or regains
// the feature (DH-E-UICORE-1).
const uicore1Live = 2 * time.Second

// uicoreHome is a fresh home under a short temporary directory, removed when
// the test ends: the host binds its control socket under <home>/run, and under
// t.TempDir (named after the test) that path can exceed the 108-byte limit of a
// Unix socket address.
func uicoreHome(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dshui")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Windows releases a stopped host's handles on the home shortly after it exits.
		for i := 0; i < 20 && os.RemoveAll(dir) != nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if _, err := os.Stat(dir); err == nil {
			t.Errorf("the home %s survives the test", dir)
		}
	})
	return filepath.Join(dir, "home")
}

// uicoreArgs are the arguments of `dsh web` on home with layers: the link is
// printed, not opened (s19NoOpen), and the listener is an ephemeral port of its
// own (--port 0), so a host already on the default port cannot take the run.
func uicoreArgs(t *testing.T, home string, layers ...string) []string {
	t.Helper()
	args := []string{"--home", home}
	for _, l := range append(layers, writeLayer(t, s19NoOpen)) {
		args = append(args, "--layer", l)
	}
	return append(args, "web", "--port", "0")
}

// uicore1Layer inserts the testhook feature ui.testkit-feature (a nav item and
// the island <dsh-testkit-feature>, boot/builtin testhook_feature.go), unloaded
// when disabled; the web profile's layer watch reloads the tree on a change.
func uicore1Layer(disabled bool) string {
	s := "- insert:\n    - id: testkit-feature\n      name: ui.testkit-feature\n"
	if disabled {
		s += "      disabled: true\n"
	}
	return s
}

// uicore1Shown is the expression that is the feature's nav item and island as
// the open page shows them: [nav, island].
const uicore1Shown = `[!!document.querySelector('#nav #testkit-feature-nav'), !!document.querySelector('#nav dsh-testkit-feature[data-island]')]`

// TestFeatureLeavesAndReturnsLive: a feature unloaded and loaded again leaves
// and returns on an open page without a navigation (areas/ui-core.md
// DH-E-UICORE-1; impl.md 22.5; DH-D-UICORE-1, DH-D-UICORE-4).
//
// Given the testhook dsh on a fresh temporary home, profile web, a layer
// inserting the test feature ui.testkit-feature (a nav item and an island) and
// headless Chromium signed in through the printed link on a page showing both,
// when the layer is rewritten to disable the feature and then to enable it
// again, then within 2 s of each write the page's DOM loses both and regains
// both, and no navigation occurs: the same document (a marker set on window
// survives), the same URL and the same history length; the page records no
// policy violation. Cleanup: the host is stopped and the home deleted.
//
// Inputs: DSH_BROWSER, the preflight's Chromium.
//
//dsh:scenario DH-E-UICORE-1
func TestFeatureLeavesAndReturnsLive(t *testing.T) {
	drive := newChromium(t)
	bin := dshBinary(t, "testhook")
	home := uicoreHome(t)
	layer := writeLayer(t, uicore1Layer(false))
	host := startDshOnTerminal(t, nil, bin, uicoreArgs(t, home, layer)...)
	drive.signIn(t, host.waitFor(t, uicoreBound, "readiness with a launch token", human6Link))
	b := drive.active(t)

	shown := func() [2]bool {
		var s [2]bool
		drive.eval(t, uicore1Shown, &s)
		return s
	}
	waitUntil(t, uicoreBound, "the live stream and the feature's nav item and island", func() bool {
		live, err := browser.Eval[bool](b, `document.querySelector('#ui-state')?.dataset.state === 'live'`)
		return err == nil && live && shown() == [2]bool{true, true}
	})
	if _, err := browser.Eval[bool](b, `window.uicore1Kept = true`); err != nil {
		t.Fatal(err)
	}
	var url string
	drive.eval(t, `location.href`, &url)
	hist, err := b.History()
	if err != nil {
		t.Fatal(err)
	}

	for _, leg := range []struct {
		name     string
		disabled bool
		want     [2]bool
	}{{"unloaded", true, [2]bool{false, false}}, {"reloaded", false, [2]bool{true, true}}} {
		if err := os.WriteFile(layer, []byte(uicore1Layer(leg.disabled)), 0o600); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		waitUntil(t, uicoreBound, "the feature "+leg.name+" on the open page", func() bool { return shown() == leg.want })
		took := time.Since(start)
		t.Logf("the feature %s on the open page %v after its layer changed", leg.name, took.Round(time.Millisecond))
		if took > uicore1Live {
			t.Errorf("the feature %s on the open page %v after its layer changed, want within %v", leg.name, took.Round(time.Millisecond), uicore1Live)
		}
		var kept bool
		var now string
		drive.eval(t, `window.uicore1Kept === true`, &kept)
		drive.eval(t, `location.href`, &now)
		h, err := b.History()
		if err != nil {
			t.Fatal(err)
		}
		if !kept || now != url || !slices.Equal(h, hist) {
			t.Errorf("the feature %s with a navigation: same document %v, URL %s (was %s), history %q (was %q)",
				leg.name, kept, now, url, h, hist)
		}
	}
	if v := drive.violations(); len(v) > 0 {
		t.Errorf("policy violations: %q", v)
	}
}

// uicore3Note and the answers are the replay's: the first send's turn reads the
// note (approved once) and answers uicore3First; the send after the rebinding
// answers uicore3Second.
const (
	uicore3Note   = "keyboard hello"
	uicore3First  = "The note says keyboard hello."
	uicore3Second = "Sent by the rebound chord."
	uicore3Chord  = "Alt+Enter"
)

// uicore3Ready is the expression true when the session page's composer is
// upgraded and its live stream open.
const uicore3Ready = `/^\/sessions\/ses_/.test(location.pathname) && !!document.querySelector('dsh-composer[data-ready="yes"] #composer-text') && document.querySelector('#ui-state')?.dataset.state === 'live'`

// uicore3Shows is the expression true when the transcript shows text.
func uicore3Shows(text string) string {
	return `(document.querySelector('#transcript')?.textContent || '').includes(` + jsString(text) + `)`
}

// uicore3Layers are UICORE-3's layers over work: llm.replay over the recording
// in scenario, offered by the conversation commands as the sessions' one
// route, the file tools with the read tool asking once, and the directory
// chooser rooted at work.
func uicore3Layers(t *testing.T, work, scenario string) []string {
	t.Helper()
	locks, requests := filepath.Join(work, "locks"), filepath.Join(work, "requests")
	for _, d := range []string{locks, requests} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	replay := "- insert:\n    - id: replay\n      name: llm.replay\n      config:\n" +
		"        scenario: " + strconv.Quote(scenario) + "\n        mode: replay\n" +
		"        route: \"replay\"\n        model: \"replay\"\n        requests: " + strconv.Quote(requests) + "\n"
	tools := "- insert:\n" +
		"    - id: fs.local\n      name: fs.local\n      config:\n        lockDir: " + strconv.Quote(locks) + "\n" +
		"    - id: sandbox.policy\n      name: sandbox.policy\n      config:\n        defaultMode: workspace-write\n" +
		"    - id: fs.ops\n      name: fs.ops\n    - id: fs.tools\n      name: fs.tools\n" +
		"    - id: ask\n      name: tools.testkit-ask\n      config:\n        tools: [read]\n" +
		"- id: dirbrowse.local\n  merge:\n    roots: [" + strconv.Quote(work) + "]\n" +
		"- id: host.conversation\n  merge:\n    route: replay\n    models: [replay]\n"
	return []string{writeLayer(t, replay), writeLayer(t, tools)}
}

// uicore3Tab presses Tab, as a person moves focus, until the focused element
// a satisfies the expression pred, and fails t when a full pass never does.
func uicore3Tab(t *testing.T, b *browser.Browser, what, pred string) {
	t.Helper()
	for i := 0; i < 400; i++ {
		ok, err := browser.Eval[bool](b, `(() => { const a = document.activeElement; try { return !!a && !!(`+pred+`); } catch (_) { return false; } })()`)
		if err == nil && ok {
			return
		}
		if err := b.PressChord("Tab"); err != nil {
			t.Fatalf("Tab towards %s: %v", what, err)
		}
	}
	focused, _ := browser.Eval[string](b, `document.activeElement ? document.activeElement.outerHTML.slice(0, 200) : ''`)
	dbg, _ := browser.Eval[string](b, `JSON.stringify({width: innerWidth, nav: getComputedStyle(document.querySelector('#nav') || document.body).display, inert: [...document.querySelectorAll('[inert]')].map((e) => e.id)})`)
	t.Fatalf("Tab never reaches %s; focus is on %s; %s", what, focused, dbg)
}

// uicore3ModelOwed is the keyboard gap DH-E-UICORE-3 still owes.
const uicore3ModelOwed = "OWED (DH-E-UICORE-3): the session's model is selected by a script PUT " +
	"/sessions/{sid}/model, not by keyboard; the web product mounts no model picker and a new " +
	"session gets no default route from host.conversation, so a keyboard-only user cannot send"

// uicore3Model selects the session's model from the open page with its form
// token (PUT /sessions/{sid}/model). This is NOT a keyboard action. It works
// around a product gap: no model picker is mounted, the #nav "new session"
// form sends no route, conversation.Create selects nothing without one, and
// the driver's default-model service (agent.DefaultModels) is not wired. Without
// this call the first send has no model. Until a picker is mounted, or a new
// session takes host.conversation's route and first model as its default,
// DH-E-UICORE-3 stays open: a pass of this test does not prove the scenario's
// "every action by keyboard alone" clause for model selection. Delete this
// helper and its call when the gap closes.
func uicore3Model(t *testing.T, b *browser.Browser, path string) {
	t.Helper()
	t.Log(uicore3ModelOwed)
	if _, err := browser.Eval[bool](b, `(() => {
  window.uicore3Status = undefined;
  const h = JSON.parse(document.body.getAttribute('hx-headers') || '{}');
  const body = new URLSearchParams({_token: h['X-DSH-Token'] || '', route: 'replay', model: 'replay'});
  fetch(`+jsString(path+"/model")+`, {method: 'PUT', headers: Object.assign({'HX-Request': 'true'}, h), credentials: 'same-origin', body})
    .then((r) => { window.uicore3Status = r.status; }, () => { window.uicore3Status = -1; });
  return true;
})()`); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, uicoreBound, "the model selection", func() bool {
		ok, err := browser.Eval[bool](b, `window.uicore3Status !== undefined`)
		return err == nil && ok
	})
	if st, err := browser.Eval[float64](b, `window.uicore3Status`); err != nil || st != 200 {
		t.Fatalf("select the replay model: status %v (%v), want 200", st, err)
	}
}

// TestKeyboardOnlyRoundTrip: every action of the round trip is reachable by
// keyboard alone, and a rebound shortcut works after a reload (areas/ui-core.md
// DH-E-UICORE-3; impl.md 22.6).
//
// Given the testhook dsh on a fresh temporary home, profile web, the replay
// provider answering, the file tools over a folder holding note.txt with read
// asking once, and headless Chromium signed in through the printed link, when
// the driver sends keys only (Tab to move focus, Enter to activate, text, and
// chords; the driver navigates only to the sign-in link and reloads): it opens
// the directory chooser from #nav, walks its folder list to the folder and adds
// it as a workspace,
// creates a session from the workspace's "new session" button, sends a
// message with Ctrl+Enter, approves the read once, rebinds "send" to
// Alt+Enter on the keymap page opened from #header, returns to the session
// through its #nav row, reloads it and sends again, then
// every step succeeds: the session opens, the first answer arrives after the
// approval, the keymap holds Alt+Enter, Ctrl+Enter no longer sends and
// Alt+Enter does, and the page records no policy violation.
//
// Owed: one step is not done by keyboard. The session's model is selected by a
// script request (uicore3Model), because the product mounts no model picker and
// gives a new session no default route. A pass therefore leaves DH-E-UICORE-3
// open, not passed. It closes only when that step is done by keyboard or
// removed by a default model.
//
// Cleanup: the host is stopped and the home deleted.
//
// Inputs: DSH_BROWSER, the preflight's Chromium.
//
//dsh:scenario DH-E-UICORE-3
func TestKeyboardOnlyRoundTrip(t *testing.T) {
	drive := newChromium(t)
	bin := dshBinary(t, "testhook")
	home := uicoreHome(t)
	work := filepath.Join(filepath.Dir(home), "work")
	wd, scenario := filepath.Join(work, "proj"), filepath.Join(work, "recording")
	for _, d := range []string{wd, scenario} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(wd, "note.txt"), []byte(uicore3Note+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := newFS3Replay("uicore3")
	rec.step(map[string]any{"kind": "tool_use", "tool_use": map[string]any{"id": "call_uicore3_1", "name": "read", "args": map[string]any{"file_path": "note.txt"}}})
	rec.step(map[string]any{"kind": "text", "text": map[string]any{"text": uicore3First}})
	rec.step(map[string]any{"kind": "text", "text": map[string]any{"text": uicore3Second}})
	if err := os.WriteFile(filepath.Join(scenario, "session.jsonl"), []byte(strings.Join(rec.lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	host := startDshOnTerminal(t, nil, bin, uicoreArgs(t, home, uicore3Layers(t, work, scenario)...)...)
	link := host.waitFor(t, uicoreBound, "readiness with a launch token", human6Link)
	drive.signIn(t, link)
	b := drive.active(t)
	// A desktop window: below 768 px the navigation is a drawer.
	if err := b.SetViewport(1600, 1000); err != nil {
		t.Fatal(err)
	}
	until := func(what, expr string) {
		t.Helper()
		waitUntil(t, uicoreBound, what, func() bool {
			ok, err := browser.Eval[bool](b, `(() => { try { return !!(`+expr+`); } catch (_) { return false; } })()`)
			return err == nil && ok
		})
	}
	press := func(chord string) {
		t.Helper()
		if err := b.PressChord(chord); err != nil {
			t.Fatalf("press %s: %v", chord, err)
		}
	}
	typeText := func(text string) {
		t.Helper()
		if err := b.Press(text); err != nil {
			t.Fatalf("type %q: %v", text, err)
		}
	}

	// The workspace: #nav's "add a workspace" link, the chooser's folder list
	// (one tab stop walked by the arrow keys) down to proj, then its "add"
	// button, by Tab, arrows and Enter.
	until("the start page and the live stream", `!!document.querySelector('#dirpick-open') && document.querySelector('#ui-state')?.dataset.state === 'live'`)
	uicore3Tab(t, b, "#nav's add-a-workspace link", `a.id === 'dirpick-open'`)
	press("Enter")
	here := `(document.querySelector('#dirpick-add input[name="path"]')?.value || '')`
	base := func(p string) string { return `(` + p + `).split(/[\\/]/).filter(Boolean).pop()` }
	for _, dir := range []string{filepath.Base(work), filepath.Base(wd)} {
		until("the chooser and the live stream", `document.querySelector('dsh-dirpick')?.dataset.ready === 'yes' && document.querySelector('#ui-state')?.dataset.state === 'live'`)
		var at bool
		drive.eval(t, here+` !== '' && `+base(here)+` === `+jsString(dir), &at)
		if at {
			continue
		}
		uicore3Tab(t, b, "the chooser's folder list", `a.matches('a.dirpick-entry')`)
		for i := 0; ; i++ {
			var ok bool
			drive.eval(t, base(`document.activeElement?.dataset.path || ''`)+` === `+jsString(dir), &ok)
			if ok {
				break
			}
			if i == 50 {
				t.Fatalf("the chooser's arrow keys never reach the folder %s", dir)
			}
			press("ArrowDown")
		}
		press("Enter")
		until("the chooser in "+dir, here+` !== '' && `+base(here)+` === `+jsString(dir))
	}
	uicore3Tab(t, b, "the chooser's add button", `a.id === 'dirpick-add-button'`)
	press("Enter")
	group := `[...document.querySelectorAll('#nav .nav-group')].find((g) => g.querySelector('.nav-group-title')?.textContent.trim() === 'proj')`
	until("the workspace in #nav", `!!`+group+`?.querySelector('form.nav-new button')`)

	// The session: the workspace's "new session" button.
	uicore3Tab(t, b, "the workspace's new-session button", `a.matches('form.nav-new button') && (`+group+`).contains(a)`)
	press("Enter")
	until("the new session's page", uicore3Ready)
	var path string
	drive.eval(t, `location.pathname`, &path)
	// Not a keyboard step: the owed gap (uicore3ModelOwed).
	uicore3Model(t, b, path)

	// The first send, by the default chord, and the approval.
	uicore3Tab(t, b, "the composer", `a.id === 'composer-text'`)
	typeText("What does the note say?")
	press("Ctrl+Enter")
	pending := `section.ia[data-state="pending"] button[value="allowed-once"]`
	until("the inline approval", `!!document.querySelector('`+pending+`')`)
	uicore3Tab(t, b, "the approval's allow-once button", `a.matches('`+pending+`')`)
	press("Enter")
	until("the answer after the approval", uicore3Shows(uicore3First))

	// The rebinding, on the keymap page: select the chord field's text, type
	// the new chord over it, Enter.
	uicore3Tab(t, b, "#header's keymap link", `a.id === 'keymap-open'`)
	press("Enter")
	until("the keymap page and the live stream", `!!document.querySelector('#keymap-composer-send-chord') && document.querySelector('#ui-state')?.dataset.state === 'live'`)
	uicore3Tab(t, b, "the send command's chord field", `a.id === 'keymap-composer-send-chord'`)
	press("Ctrl+A")
	typeText(uicore3Chord)
	press("Enter")
	bound := `(JSON.parse(document.getElementById('ui-keys')?.textContent || '{}').commands || []).find((c) => c.id === 'composer.send')?.chord === ` + jsString(uicore3Chord)
	until("the rebinding in the page's keymap", bound)

	// Back to the session through its #nav row; after a reload the new chord
	// sends and the old one no longer does.
	uicore3Tab(t, b, "the session's #nav row", `a.matches('#nav a[href="`+path+`"]')`)
	press("Enter")
	until("the session again", uicore3Ready)
	if err := b.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	until("the session after the reload", uicore3Ready+` && `+bound)
	uicore3Tab(t, b, "the composer after the reload", `a.id === 'composer-text'`)
	const second = "Send this with the new chord."
	typeText(second)
	// A probe watches the whole interval from before Ctrl+Enter to just before
	// the rebound chord: ui.keys performs a command inside the keydown (its
	// requestSubmit fires submit synchronously), so the keydown reaching
	// window's bubble phase is the positive signal the press was handled; any
	// submit, user-turn text in #transcript, or page change (the probe gone)
	// over the interval is a send.
	var armed bool
	drive.eval(t, `(() => {
		const p = { handled: false, submitted: false, shown: false, left: false };
		const shows = () => `+uicore3Shows(second)+`;
		const ctrlEnter = (e) => e.key === 'Enter' && e.ctrlKey && !e.altKey && !e.shiftKey && !e.metaKey;
		window.addEventListener('submit', () => { p.submitted = true; }, true);
		window.addEventListener('pagehide', () => { p.left = true; }, true);
		window.addEventListener('keydown', (e) => { if (ctrlEnter(e)) p.handled = true; });
		p.shown = shows();
		new MutationObserver(() => { if (shows()) p.shown = true; }).observe(document.documentElement, { subtree: true, childList: true, characterData: true });
		window.__uicore3Probe = p;
		return true;
	})()`, &armed)
	if !armed {
		t.Fatal("the probe for the old chord was not installed")
	}
	press("Ctrl+Enter")
	probe := `window.__uicore3Probe`
	until("Ctrl+Enter handled by the page", `!!`+probe+` && `+probe+`.handled`)
	notSent := func(when string) {
		t.Helper()
		var why string
		drive.eval(t, `(() => {
			const p = `+probe+`;
			if (!p) return 'the page changed';
			if (p.left) return 'the page was left';
			if (p.submitted) return 'a form was submitted';
			if (p.shown) return 'the transcript shows the message';
			if (document.querySelector('#composer-text')?.value !== `+jsString(second)+`) return 'the composer no longer holds the message';
			if (!document.querySelector('dsh-composer[data-ready="yes"]')) return 'the composer is no longer ready';
			return '';
		})()`, &why)
		if why != "" {
			t.Fatalf("Ctrl+Enter still sends after send was rebound to %s (%s): %s", uicore3Chord, when, why)
		}
	}
	notSent("after the press")
	// A settle so a send that is not synchronous with the keydown would still
	// land inside the watched interval.
	time.Sleep(1500 * time.Millisecond)
	notSent("just before the rebound chord")
	press(uicore3Chord)
	until("the message the rebound chord sent", uicore3Shows(second))
	until("the answer to it", uicore3Shows(uicore3Second))
	if v := drive.violations(); len(v) > 0 {
		t.Errorf("policy violations: %q", v)
	}
}
