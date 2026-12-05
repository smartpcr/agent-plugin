//go:build scenario

package scenarios

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// sideHost starts bin as a web host on s.Home with args before "web" and
// returns its launch link and a stop that the scenario's cleanup also runs.
func sideHost(t *testing.T, s *scenario.S, bin string, args ...string) (link string, stop func()) {
	h := startDshOnTerminal(t, []string{"DSH_HOME=" + s.Home}, bin, append(append([]string{"--home", s.Home, "--layer", writeLayer(t, s19NoOpen)}, args...), "web", "--port", "0")...)
	done := false
	stop = func() {
		if !done {
			done = true
			_ = terminate(t, h)
			h.await(time.Minute)
		}
	}
	s.Cleanup(stop)
	return h.waitFor(t, 2*time.Minute, "a launch link", func(out string) string { return launchLink.FindString(plainText(out)) }), stop
}

// sideWithin bounds each wait of the side scenarios: the nav list follows the
// store by polling, so a change in one tab reaches the other within it.
const sideWithin = 30 * time.Second

// sideAwait polls the JavaScript condition cond in tab b until it holds.
func sideAwait(t *testing.T, b *browser.Browser, what, cond string) {
	t.Helper()
	var last error
	waitUntil(t, sideWithin, what+" ("+cond+")", func() bool {
		ok, err := browser.Eval[bool](b, "!!("+cond+")")
		last = err
		return err == nil && ok
	})
	_ = last
}

// sideEval evaluates expr in tab b, failing the scenario on an error.
func sideEval[T any](t *testing.T, b *browser.Browser, expr string) T {
	t.Helper()
	v, err := browser.Eval[T](b, expr)
	if err != nil {
		t.Fatalf("evaluating %s: %v", expr, err)
	}
	return v
}

// sideNewSession is chromium.newSession with the page's absolute URLs.
func sideNewSession(t *testing.T, c *chromium, origin, dir string) string {
	t.Helper()
	sid := sideEval[string](t, c.active(t), fmt.Sprintf(strings.ReplaceAll(chromiumNewSession, "fetch('/", "fetch(location.origin + '/"), jsString(dir)))
	if sid == "" {
		t.Fatalf("starting a session from the page in %s: no session", dir)
	}
	c.openSession(t, origin, sid)
	return sid
}

// sideRow is the expression of session sid's nav row.
func sideRow(sid string) string { return `document.getElementById('sess-` + sid + `')` }

// sideRows is the nav list as the tab shows it, one row per line in order:
// "<sid>|<title>|<pinned>".
const sideRows = `[...document.querySelectorAll('#nav-list .nav-row')].map((r) => r.id.slice(5) + '|' +
  (r.querySelector('a')?.textContent || '').trim() + '|' +
  (document.getElementById(r.id + '-pin')?.hasAttribute('hx-delete') ? 'pinned' : '')).join('\n')`

// sideAct submits the row action form of session sid in tab b as a click on
// its button does once htmx has taken the form over: the row's menu is
// opened, a title is typed when given and the form is submitted.
func sideAct(t *testing.T, b *browser.Browser, sid, form, title string) {
	t.Helper()
	sideEval[bool](t, b, `(() => { window.confirm = () => true; const d = document.getElementById('sess-`+sid+`-menu'); if (!d.open) d.querySelector('summary').click(); return true; })()`)
	id := `document.getElementById('sess-` + sid + `-` + form + `')`
	sideAwait(t, b, form+" of "+sid+" taken over by htmx", `(`+id+` || {})['htmx-internal-data']?.initHash`)
	if title != "" {
		sideEval[bool](t, b, id+`.querySelector('input[name=title]').value = `+jsString(title)+`, true`)
	}
	sideEval[bool](t, b, id+`.requestSubmit(), true`)
}

// sideFetch sends method to url from tab b with its form token and resolves to
// the status.
func sideFetch(t *testing.T, b *browser.Browser, method, url string) int {
	t.Helper()
	return sideEval[int](t, b, fmt.Sprintf(`fetch(%s, { method: %s, headers: { 'X-DSH-Token': `+chromiumToken+`, 'Accept': 'application/json' } }).then((r) => r.status)`, jsString(url), jsString(method)))
}

// TestTwoTabsAndAProcessKeepOneSessionList is the DH-E-UISIDE-1 scenario
// (docs/harness/areas/ui-sidebar-workspace.md): two browser tabs and a second
// process keep one session list, across a host restart.
//
// Given the built dsh web host on a scratch home and DSH_BROWSER's Chromium
// with tabs A and B admitted as the owner over two workspaces, When A creates
// sessions, B renames, moves and pins one, A archives one and undoes it, the
// keyboard walks A's list, a second `dsh --home` process imports a third
// session, the host is stopped and started, B deletes a session and the
// session panel is opened wide and narrow, Then every change appears in the
// other tab without a reload, the second process's session appears in both,
// the list (order, titles, pins) is the same after the restart, the deleted
// row is gone from A and its URL answers 404, and the panel is docked when wide
// and an overlay Escape closes when narrow.
//
// Steps (1)-(3) and the running/failed parts of (4)-(5) need a replayed turn
// (a turn that runs for seconds, one that fails, unread while hidden, "stop
// and archive" naming the turn); this driver does not replay one yet, and
// reports each such step as not driven, so the scenario stays open until it
// does (DH-S-42.md).
// Cleanup: the host is stopped and scenario.Run removes the home.
//
//dsh:scenario DH-E-UISIDE-1
func TestTwoTabsAndAProcessKeepOneSessionList(t *testing.T) {
	scenario.Run(t, "DH-E-UISIDE-1", scenario.Needs{Bin: true, Deadline: 30 * time.Minute}, func(s *scenario.S) {
		c := newChromium(t)
		link, stop := sideHost(t, s, s.Bin)
		w1, w2 := filepath.Join(t.TempDir(), "w1"), filepath.Join(t.TempDir(), "w2")
		for _, d := range []string{w1, w2} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		origin := c.signIn(t, link)
		sideAwait(t, c.active(t), "the signed-in page", `location.origin === `+jsString(origin)+` && document.readyState === 'complete'`)
		s1 := sideNewSession(t, c, origin, w1)
		a := c.active(t)
		b := c.tab(t)
		c.openSession(t, origin, s1)
		s2 := sideNewSession(t, c, origin, w2)
		sideAwait(t, b, "A's session in B", sideRow(s1))
		sideAwait(t, a, "B's session in A without a reload", sideRow(s2))

		// A second session in s1's workspace, made in B.
		s3 := sideNewSession(t, c, origin, w1)
		sideAwait(t, a, "the third row in A", sideRow(s3))
		sideAwait(t, b, "the third row in B", sideRow(s3))

		// Keyboard: the arrow keys, Home and End move through the rows.
		sideEval[bool](t, a, `document.querySelector('#nav-list .nav-row a').focus(), true`)
		for _, k := range []struct{ key, want string }{
			{browser.KeyArrowDown, `[...document.querySelectorAll('#nav-list .nav-row')][1]`},
			{browser.KeyEnd, `[...document.querySelectorAll('#nav-list .nav-row')].at(-1)`},
			{browser.KeyHome, `document.querySelector('#nav-list .nav-row')`},
		} {
			if err := a.Press(k.key); err != nil {
				t.Fatal(err)
			}
			if !sideEval[bool](t, a, `!!document.activeElement && document.activeElement.closest('.nav-row') === `+k.want) {
				t.Errorf("(keyboard) %q moved focus to %q", k.key, sideEval[string](t, a, `document.activeElement?.closest('.nav-row')?.id || document.activeElement?.tagName || ''`))
			}
		}

		// (4) In B: rename, move down and pin; each appears in A.
		sideAct(t, b, s1, "rename", "uiside1 renamed")
		sideAwait(t, a, "B's rename in A", sideRow(s1)+`?.querySelector('a')?.textContent.trim() === 'uiside1 renamed'`)
		order := func(x *browser.Browser, sid string) int {
			return sideEval[int](t, x, `[...`+sideRow(sid)+`.parentElement.children].indexOf(`+sideRow(sid)+`)`)
		}
		before := order(a, s1)
		sideAct(t, b, s1, "down", "")
		sideAwait(t, a, "B's move in A", `[...`+sideRow(s1)+`.parentElement.children].indexOf(`+sideRow(s1)+`) === `+fmt.Sprint(before+1))
		sideAct(t, b, s1, "pin", "")
		sideAwait(t, a, "B's pin in A", `document.getElementById('sess-`+s1+`-pin')?.hasAttribute('hx-delete')`)

		// (5) In A: archive a session, then undo; B follows both.
		sideAct(t, a, s2, "archive", "")
		sideAwait(t, b, "A's archive in B", `!`+sideRow(s2))
		if st := sideFetch(t, a, "DELETE", "/sessions/"+s2+"/archive"); st >= 300 {
			t.Fatalf("(5) undoing the archive answered %d", st)
		}
		sideAwait(t, b, "the undone archive in B", sideRow(s2))
		sideAwait(t, a, "the undone archive in A", sideRow(s2))

		// (6) A second dsh process on the same home stores a third session.
		file := filepath.Join(t.TempDir(), "s2.dshx")
		third := "uiside1-third"
		for _, args := range [][]string{{"session", "export", s2, "--out", file}, {"session", "import", "--id", third, file}} {
			if r := runDsh(t, time.Minute, []string{"DSH_HOME=" + s.Home}, s.Bin, append([]string{"--home", s.Home}, args...)...); r.code != 0 {
				t.Fatalf("(6) dsh %v exited %d: %s", args, r.code, r.stderr)
			}
		}
		sideAwait(t, a, "the second process's session in A", sideRow(third))
		sideAwait(t, b, "the second process's session in B", sideRow(third))

		// (7) Stop and start the host: the list reads the same.
		was := sideEval[string](t, a, sideRows)
		stop()
		link, _ = sideHost(t, s, s.Bin)
		origin = c.signIn(t, link)
		a = c.active(t)
		sideAwait(t, a, "the list after the restart", sideRow(s1))
		if now := sideEval[string](t, a, sideRows); now != was {
			t.Errorf("(7) the list after the restart:\n%s\nwas:\n%s", now, was)
		}
		b = c.tab(t)
		c.openSession(t, origin, s1)

		// (8) Delete a session in B: gone from A, its URL answers not found.
		sideAct(t, b, s3, "delete", "")
		sideAwait(t, a, "B's delete in A", `!`+sideRow(s3))
		if st := sideEval[int](t, a, `fetch('/sessions/`+s3+`', { headers: { Accept: 'text/html' } }).then((r) => r.status)`); st != 404 {
			t.Errorf("(8) the deleted session's URL answered %d, want 404", st)
		}

		// (9) The session panel: docked when wide, an overlay Escape closes when narrow.
		if err := a.Viewport(1440, 900); err != nil {
			t.Fatal(err)
		}
		sideAwait(t, a, "the panel's keep-docked form", `document.querySelector('#session-panel form.sp-dock')`)
		if st := sideEval[int](t, a, `(async () => { const f = document.querySelector('#session-panel form.sp-dock'); return (await fetch(f.action, {method: 'POST', body: new URLSearchParams(new FormData(f)), credentials: 'same-origin', redirect: 'manual'})).status; })()`); st >= 400 {
			t.Fatalf("(9) keep docked answered %d", st)
		}
		c.openSession(t, origin, s1)
		const panel = `document.getElementById('session-panel')`
		sideAwait(t, a, "the docked panel beside the transcript", `(() => { const p = `+panel+`, m = document.querySelector('#main > *'); if (!p || !m || p.matches(':popover-open')) return false; const r = p.getBoundingClientRect(), q = m.getBoundingClientRect(); return getComputedStyle(p).display !== 'none' && r.width >= 300 && r.left >= q.right - 1; })()`)
		if err := a.Viewport(700, 900); err != nil {
			t.Fatal(err)
		}
		sideAwait(t, a, "no panel drawn at narrow width", `getComputedStyle(`+panel+`).display === 'none'`)
		if err := a.Click("#session-panel-toggle"); err != nil {
			t.Fatal(err)
		}
		sideAwait(t, a, "the overlay", panel+`.matches(':popover-open')`)
		if err := a.Press(browser.KeyEscape); err != nil {
			t.Fatal(err)
		}
		sideAwait(t, a, "Escape closing the overlay", `!`+panel+`.matches(':popover-open') && document.activeElement?.id === 'session-panel-toggle'`)

		for _, step := range []string{
			"(1) B shows A's new session running: needs a replayed turn that runs for seconds",
			"(2)-(3) unread in both tabs while A is hidden, no acknowledgement, cleared on show: needs a replayed turn",
			"(4) mark unread from B; the failed session's failure mark: needs a replayed failing turn",
			"(5) the archive dialog naming the running turn, cancel, stop and archive, the turn recorded cancelled: needs a running turn",
			"(keyboard) the arrow keys in the search results and Right/Left on a group",
		} {
			t.Errorf("not driven yet: %s", step)
		}
	})
}

// uikit4Layer inserts the testhook context-menu fixture ui.testkit-menus
// (boot/builtin testhook_menus.go): a fast and a slow "session" contribution.
const uikit4Layer = "- insert:\n    - id: testkit-menus\n      name: ui.testkit-menus\n"

// TestContextMenuAndShortcuts is the DH-E-UIKIT-4 scenario
// (docs/harness/areas/ui-kit.md): a context menu shows what is allowed, a stale
// item says so, and a shortcut can be looked up and changed.
//
// Given the testhook dsh on a scratch home with ui.testkit-menus (a fast
// contribution whose item archives the session and one that sleeps past the
// resolve timeout) and DSH_BROWSER's Chromium with two tabs, When tab A opens
// the session menu through the page's k-context menu, right-clicks the
// composer, B deletes the session and A uses the item of the menu left open,
// Then the menu appears within the timeout with the fast item and a row naming
// the slow contribution, the composer keeps the browser's own menu, and the
// stale item is answered not found and changes nothing.
//
// The session row carries no data-menu yet, so the right-click and Shift+F10
// on the row, and the shortcut help steps, are reported as not driven and the
// scenario stays open (DH-S-42.md).
// Cleanup: the host is stopped and scenario.Run removes the home.
//
//dsh:scenario DH-E-UIKIT-4
func TestContextMenuAndShortcuts(t *testing.T) {
	scenario.Run(t, "DH-E-UIKIT-4", scenario.Needs{Bin: true, Deadline: 20 * time.Minute}, func(s *scenario.S) {
		c := newChromium(t)
		bin := dshBinary(t, "testhook")
		layer := writeLayer(t, uikit4Layer)
		link, _ := sideHost(t, s, bin, "--layer", layer)
		dir := filepath.Join(t.TempDir(), "w")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		origin := c.signIn(t, link)
		sideAwait(t, c.active(t), "the signed-in page", `location.origin === `+jsString(origin)+` && document.readyState === 'complete'`)
		sid := sideNewSession(t, c, origin, dir)
		a := c.active(t)

		// The page's k-context opens the session menu below an element naming it.
		start := time.Now()
		sideEval[bool](t, a, `(() => { const k = document.querySelector('k-context'); const t = document.createElement('a'); t.id = 'uikit4-target'; t.dataset.menu = '/sessions/`+sid+`/menus/session'; t.href = '#'; t.textContent = 'menu'; document.getElementById('main').prepend(t); k.open(t); return true; })()`)
		sideAwait(t, a, "the open menu", `document.getElementById('`+"testkit-archive"+`')`)
		if took := time.Since(start); took > 4*500*time.Millisecond {
			t.Errorf("the menu took %v, want within the resolve timeout", took)
		}
		items := sideEval[[]string](t, a, `[...document.querySelectorAll('[role=menuitem]')].map((e) => e.id + '=' + e.textContent.trim())`)
		omitted := strings.Join(items, " ")
		if !strings.Contains(omitted, "testkit-archive=") || !strings.Contains(omitted, "testkit-slow") || strings.Contains(omitted, "testkit-late") {
			t.Errorf("the menu items %q: want the fast item and a row naming testkit-slow, not its item", items)
		}

		// A text field keeps the browser's menu.
		if sideEval[bool](t, a, `(() => { const e = new MouseEvent('contextmenu', { bubbles: true, cancelable: true }); document.getElementById('composer-text').dispatchEvent(e); return e.defaultPrevented; })()`) {
			t.Error("a right-click in the composer was taken from the browser")
		}

		// B deletes the session; A uses the item of the menu still open.
		b := c.tab(t)
		if err := b.Navigate(origin + "/sessions/" + sid); err != nil {
			t.Fatal(err)
		}
		sideAct(t, b, sid, "delete", "")
		sideAwait(t, b, "the session deleted", `!`+sideRow(sid))
		st := sideEval[int](t, a, `(async () => { const f = document.getElementById('testkit-archive').form; const r = await fetch(f.action, { method: 'POST', headers: { 'X-DSH-Token': `+chromiumToken+`, 'Accept': 'application/json' }, body: new URLSearchParams(new FormData(f)) }); return r.status; })()`)
		if st != 404 {
			t.Errorf("the stale item answered %d, want 404 (the session no longer exists)", st)
		}
		if n := sideEval[int](t, b, `fetch('/sessions/`+sid+`').then((r) => r.status)`); n != 404 {
			t.Errorf("after the stale item the session answers %d, want still 404", n)
		}

		for _, step := range []string{
			"right-click and Shift+F10 on the session row: rows carry no data-menu",
			"the shortcut help: search by a key, a clashing and a free chord, reload, second tab, restore the default",
		} {
			t.Errorf("not driven yet: %s", step)
		}
	})
}
