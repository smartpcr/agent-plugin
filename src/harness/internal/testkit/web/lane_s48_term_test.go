//go:build scenario

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// laneS48Island is the expression of the shown terminal's island.
const laneS48Island = `(` + laneTermFrame + `)?.querySelector('dsh-terminal')`

// laneS48Red is the expression true when the shown terminal draws the marker
// lanered in palette colour 1 (red), as the program set it.
const laneS48Red = `[...((` + laneTermFrame + `)?.querySelectorAll('.xterm-rows span') || [])].some((s) => s.textContent.includes('lanered') && s.classList.contains('xterm-fg-1'))`

// laneS48Rows is the expression of the shown terminal's screen text, its rows
// trimmed and its trailing empty rows dropped.
const laneS48Rows = `(() => { const r = (` + laneTermFrame + `)?.querySelectorAll('.xterm-rows > div'); if (!r) return ''; const l = [...r].map((d) => d.textContent.trimEnd()); while (l.length && !l[l.length - 1]) l.pop(); return l.join('\n'); })()`

var laneS48Pid = regexp.MustCompile(`lanepid=(\d+)`)

// laneS48Line is the shell line (pwsh on Windows, bash elsewhere) that prints
// its shell's process id, writes lanewrote to path, prints lanered in red and
// prints lane42secret, a text only its output holds.
func laneS48Line(path string) string {
	if runtime.GOOS == "windows" {
		return `echo "lanepid=$PID"; Set-Content -LiteralPath '` + path + `' -Value lanewrote; [Console]::Write("$([char]27)[31mlanered$([char]27)[0m` + "`n" + `"); echo "lane$(6*7)secret"`
	}
	return `echo "lanepid=$$"; printf lanewrote > '` + path + `'; printf '\033[31mlanered\033[0m\n'; echo "lane$((6*7))secret"`
}

// laneS48Type types s into the shown terminal through xterm's input path.
func laneS48Type(t *testing.T, b *scenario.Browser, s string) {
	t.Helper()
	q, _ := json.Marshal(s)
	if ok, err := scenario.Eval[bool](b, `(() => { const el = `+laneS48Island+`; if (!el) return false; el.term.input(`+string(q)+`, true); return true; })()`); err != nil || !ok {
		t.Fatalf("type %q: %v", s, err)
	}
}

// laneS48Alive reports whether process pid runs: tasklist on Windows, its
// /proc entry (not a zombie) elsewhere.
func laneS48Alive(pid int) bool {
	id := strconv.Itoa(pid)
	if runtime.GOOS == "windows" {
		out, _ := exec.Command("tasklist", "/FI", "PID eq "+id, "/NH").Output()
		return bytes.Contains(out, []byte(" "+id+" "))
	}
	stat, err := os.ReadFile("/proc/" + id + "/stat")
	if err != nil {
		return false
	}
	_, rest, _ := strings.Cut(string(stat), ") ")
	return !strings.HasPrefix(rest, "Z")
}

// TestLaneS48TerminalRows is the DH-S-48 terminal rows' (DH-E-UISIDE-3,
// DH-E-API-3) clauses this lane can check on a release build, with no testhook
// item: a terminal the person opens writes outside the workspace without an
// approval and keeps its program's colours across a tab switch and a reload;
// a typed, unsent line survives a reload; a second real browser window on the
// same terminal takes input and shows the same screen while the first becomes
// read-only, and "Take control" turns that round; closing a busy terminal asks
// first; closing both terminals leaves no process of either and an empty
// roster; no policy violation is recorded on the pages or their frames, and no
// file of the home holds the terminal's output. No tripwire fires.
func TestLaneS48TerminalRows(t *testing.T) {
	r := startLane(t)
	if err := r.b.Viewport(1440, 900); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	base := r.proxy.URL() + "/sessions/" + laneSession
	if err := r.b.Navigate(base + "?side=t1"); err != nil {
		t.Fatal(err)
	}
	var ids []string
	newTerm := func(b *scenario.Browser) string {
		t.Helper()
		r.waitFor(t, "the side panel's New terminal button", laneReady+`!!document.querySelector('#aside form.side-new button')`)
		if err := b.Click("#aside form.side-new button"); err != nil {
			t.Fatalf("new terminal: %v", err)
		}
		r.waitFor(t, "the new terminal attached", `/[?&]side=term(%3A|:)/.test(location.search) && !`+jsQuote(ids)+`.includes(new URLSearchParams(location.search).get('side')) && !!`+laneTermFrame)
		id, err := scenario.Eval[string](b, `new URLSearchParams(location.search).get('side')`)
		if err != nil || id == "" {
			t.Fatalf("the new terminal's id: %q %v", id, err)
		}
		ids = append(ids, id)
		return id
	}
	pidOf := func() int {
		t.Helper()
		r.waitFor(t, "the shell's process id", `/lanepid=\d+/.test((`+laneTermFrame+`)?.querySelector('.xterm-rows')?.textContent || '')`)
		text, err := scenario.Eval[string](r.b, `(`+laneTermFrame+`).querySelector('.xterm-rows').textContent`)
		m := laneS48Pid.FindStringSubmatch(text)
		if err != nil || m == nil {
			t.Fatalf("no process id on the screen: %v", err)
		}
		pid, _ := strconv.Atoi(m[1])
		return pid
	}

	// A write outside the workspace, the program's colours and its process.
	first := newTerm(r.b)
	outside := filepath.Join(filepath.Dir(r.work), "lane-outside.txt")
	laneS48Type(t, r.b, laneS48Line(outside)+"\r")
	r.waitFor(t, "the line's output", laneScreenCount("lane42secret")+` >= 1 && `+laneS48Red)
	pid1 := pidOf()
	if data, err := os.ReadFile(outside); err != nil || strings.TrimSpace(string(data)) != "lanewrote" {
		t.Errorf("the write outside the workspace: %q %v", data, err)
	}
	if asked, err := scenario.Eval[bool](r.b, `!!document.querySelector('section.ia')`); err != nil || asked {
		t.Errorf("the terminal's write asked for an approval (%v)", err)
	}

	// A tab switch to a second terminal and back, then a reload: the colours
	// stay; a typed, unsent line is restored and still runs.
	newTerm(r.b)
	if runtime.GOOS == "windows" {
		laneS48Type(t, r.b, "echo \"lanepid=$PID\"\r")
	} else {
		laneS48Type(t, r.b, "echo \"lanepid=$$\"\r")
	}
	pid2 := pidOf()
	tab1 := `#aside .side-tab[data-tab="` + first + `"]`
	if err := r.b.Click(tab1 + ` > a`); err != nil {
		t.Fatalf("switch back to the first terminal: %v", err)
	}
	r.waitFor(t, "the first terminal's colours after the tab switch", `new URLSearchParams(location.search).get('side') === '`+first+`' && `+laneS48Red)
	laneS48Type(t, r.b, "echo laneunsent")
	r.waitFor(t, "the typed line", laneScreenCount("laneunsent")+` >= 1`)
	if err := r.b.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	r.waitFor(t, "the colours and the typed line after the reload", `!!`+laneTermFrame+` && `+laneS48Red+` && `+laneScreenCount("laneunsent")+` >= 1`)
	laneS48Type(t, r.b, "\r")
	r.waitFor(t, "the restored line run", laneScreenCount("laneunsent")+` >= 2`)

	// Window 2, a second browser signed in as the owner with its own launch
	// link, opens the same
	// terminal: it owns input and both show one screen; window 1 is read-only.
	w2 := r.peerWithin(t, "2", s73PeerLife)
	b2 := w2.b
	if err := b2.Viewport(1440, 900); err != nil {
		t.Fatal(err)
	}
	w2.open(t)
	if err := b2.Navigate(base + "?side=" + url.QueryEscape(first)); err != nil {
		t.Fatal(err)
	}
	w2.waitFor(t, "window 2's terminal", `!!`+laneTermFrame)
	w2.waitFor(t, "window 2 the owner", laneS48Island+`?.dataset.owner === 'true'`)
	r.waitFor(t, "window 1 read-only", laneS48Island+`?.dataset.owner === 'false' && `+laneS48Island+`.term.options.disableStdin === true`)
	laneS48Type(t, b2, "echo lanetwo\r")
	w2.waitFor(t, "window 2's command", laneScreenCount("lanetwo")+` >= 2`)
	r.waitFor(t, "window 1 showing window 2's command", laneScreenCount("lanetwo")+` >= 2`)
	same, cancel := context.WithTimeout(t.Context(), laneWait)
	defer cancel()
	var s1, s2 string
	if scenario.Poll(same, func() bool {
		s1, _ = scenario.Eval[string](r.b, laneS48Rows)
		s2, _ = scenario.Eval[string](b2, laneS48Rows)
		return s1 != "" && s1 == s2
	}) != nil {
		t.Errorf("the windows show different screens:\nwindow 1:\n%s\nwindow 2:\n%s", s1, s2)
	}
	if _, err := scenario.Eval[bool](r.b, `(`+laneS48Island+`.control.click(), true)`); err != nil {
		t.Fatalf("take control in window 1: %v", err)
	}
	r.waitFor(t, "window 1 the owner again", laneS48Island+`?.dataset.owner === 'true' && !`+laneS48Island+`.term.options.disableStdin`)
	w2.waitFor(t, "window 2 read-only", laneS48Island+`?.dataset.owner === 'false' && `+laneS48Island+`.term.options.disableStdin === true`)
	if v := b2.Evidence().Violations; len(v) > 0 {
		t.Errorf("window 2 recorded policy violations: %+v", v)
	}

	// Closing the busy first terminal asks first; the second closes too.
	if runtime.GOOS == "windows" {
		laneS48Type(t, r.b, "Start-Sleep -Seconds 600\r")
	} else {
		laneS48Type(t, r.b, "sleep 600\r")
	}
	r.waitFor(t, "the sleep's command line", laneScreenCount("600")+` >= 1`)
	// The shell holds the line once the host reads the terminal as busy (no
	// prompt up): the reading the close asks on.
	busy := `fetch('/api/terminals/` + laneSession + `', {credentials: 'same-origin'}).then((x) => x.json()).then((l) => l.some((i) => i.id === ` + jsStr(strings.TrimPrefix(first, "term:")) + ` && i.activity === 'busy'), () => false)`
	scenario.Until(t, 30*time.Second, func() bool {
		ok, err := scenario.Eval[bool](r.b, busy)
		return err == nil && ok
	})
	asked := false
	closeTab := func(id string, busy bool) {
		t.Helper()
		tab := `#aside .side-tab[data-tab="` + id + `"]`
		r.waitFor(t, "the tab's close", laneReady+`!!document.querySelector('`+tab+` .side-close')`)
		if err := r.b.Click(tab + ` .side-close`); err != nil {
			t.Fatalf("close %s: %v", id, err)
		}
		closing, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if scenario.Poll(closing, func() bool {
			if gone, _ := scenario.Eval[bool](r.b, `!document.querySelector('`+tab+`')`); gone {
				return true
			}
			if laneAnswerBusy(r.b) {
				asked = asked || busy
			}
			return false
		}) != nil {
			t.Fatalf("closing %s left its tab", id)
		}
	}
	closeTab(first, true)
	if !asked {
		t.Error("closing the busy terminal did not ask first")
	}
	closeTab(ids[1], false)
	for _, pid := range []int{pid1, pid2} {
		ended, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		if scenario.Poll(ended, func() bool { return !laneS48Alive(pid) }) != nil {
			t.Errorf("the closed terminal's shell (pid %d) still runs", pid)
		}
		cancel()
	}
	if _, err := scenario.Eval[bool](r.b, `(window.laneTerms = undefined, fetch('/api/terminals/`+laneSession+`', {credentials: 'same-origin'}).then((x) => x.text()).then((s) => { window.laneTerms = s; }, (e) => { window.laneTerms = 'failed: ' + e; }), true)`); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the terminal roster", `window.laneTerms !== undefined`)
	if roster, err := scenario.Eval[string](r.b, `window.laneTerms`); err != nil || strings.Contains(roster, `"id"`) || strings.HasPrefix(roster, "failed") {
		t.Errorf("the roster after both closes: %s %v", roster, err)
	}

	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
	if v := r.in.page.Evidence().Violations; len(v) > 0 {
		t.Errorf("window 1 recorded policy violations: %+v", v)
	}
	// The session's log and every other file of the home: no terminal output.
	if err := filepath.WalkDir(r.home, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if err == nil && bytes.Contains(data, []byte("lane42secret")) {
			t.Errorf("%s holds the terminal's output", p)
		}
		return nil
	}); err != nil {
		t.Errorf("reading the home: %v", err)
	}
}
