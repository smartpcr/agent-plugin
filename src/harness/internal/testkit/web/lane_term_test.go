//go:build scenario

package web

import (
	"context"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// laneTermFrame is the expression of the side panel's terminal frame document,
// once the island in it is mounted and attached.
const laneTermFrame = `(() => { const f = document.querySelector('#aside dsh-terminal > iframe:not([hidden])'); const d = f && f.contentDocument; return d && d.querySelector('dsh-terminal[data-state="connected"] .xterm-rows') ? d : null; })()`

// laneTermCount is the expression of how often the terminal's screen shows
// the lane's marker.
const laneTermCount = `((` + laneTermFrame + `)?.querySelector('.xterm-rows')?.textContent || '').split('lanemark').length - 1`

// laneScreenCount is the expression of how often the terminal's screen shows
// word.
func laneScreenCount(word string) string {
	return `((` + laneTermFrame + `)?.querySelector('.xterm-rows')?.textContent || '').split('` + word + `').length - 1`
}

// laneAnswerBusy answers the side panel's "close a busy tab?" question, when it
// shows, and says whether it showed. The click is in the page, so a panel
// refresh that swaps the question away between the look and the click leaves
// no click waiting; once per question, after htmx has had time to wire it, as
// a user reads it and answers.
func laneAnswerBusy(b *scenario.Browser) bool {
	q, _ := scenario.Eval[bool](b, `((b) => { if (!b) return false; const now = Date.now(); b.dataset.seen ||= now; if (!b.dataset.lane && now - b.dataset.seen > 500) { b.dataset.lane = '1'; b.click(); } return true; })(document.querySelector('#aside .side-busy-close'))`)
	return q
}

// lanePress is the expression that presses the control at sel once. The stream
// draws the header and the aside again as it connects, so finding the control,
// checking it and pressing it are one evaluation that no redraw can part. It
// presses only a control that is drawn with nothing over its centre, and only
// when ready, which may also set what the press sends, holds. It is true
// without a press when this page was pressed before or done, the press's
// result, already holds: a press can load another page and lose the answer,
// and waitFor then evaluates again.
func lanePress(sel, done, ready string) string {
	q := strconv.Quote(sel)
	return `(() => {
  if (window.lanePressed === ` + q + ` || ` + done + `) return true;
  const b = document.querySelector(` + q + `);
  if (!b) return false;
  b.scrollIntoView({block: 'center'});
  const box = b.getBoundingClientRect();
  if (!(box.height > 0) || !b.contains(document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2))) return false;
  if (!(` + ready + `)) return false;
  window.lanePressed = ` + q + `;
  b.click();
  return true;
})()`
}

// laneNewTerm is the expression that presses the side panel's "New terminal"
// once on a page whose address has the tab before as its side: the press loads
// the page of the new terminal's tab.
func laneNewTerm(before string) string {
	return lanePress("#aside form.side-new button", `new URLSearchParams(location.search).get('side') !== `+strconv.Quote(before), `true`)
}

// laneFullScreen is a command line of the lane's shell (bash on POSIX, pwsh on
// Windows) that runs a full-screen program: it switches to the alternate
// screen and, whenever the terminal's size changes, clears it and writes
// lanefull=<cols>x<rows> on the last row, until interrupted; then it leaves
// the alternate screen.
func laneFullScreen() string {
	if runtime.GOOS == "windows" {
		return `$e=[char]27; [Console]::Write("$e[?1049h"); $s=''; try { while ($true) { $w=[Console]::WindowWidth; $h=[Console]::WindowHeight; $n="$($w)x$($h)"; if ($n -ne $s) { $s=$n; [Console]::Write("$e[2J$e[$($h);1Hlane" + "full=$n") }; Start-Sleep -Milliseconds 100 } } finally { [Console]::Write("$e[?1049l") }`
	}
	// A subshell: the interactive shell itself aborts a loop on Ctrl-C without
	// running its INT trap, and the trap's exit would end the session's shell.
	return `(trap 'printf "\\033[?1049l"; exit' INT; printf '\\033[?1049h'; s=; while :; do n="$(tput cols)x$(tput lines)"; if [ "$n" != "$s" ]; then s=$n; printf '\\033[2J\\033[%d;1Hlane%s' "$(tput lines)" "full=$n"; fi; sleep 0.1; done)`
}

// TestLaneTerminalSurvivesReload is DH-D-UISIDE-7 in the browser: the side
// panel's "New terminal" opens a terminal of the session in a tab beside the
// conversation; the framed xterm island fits its pane and attaches; a command
// typed into it runs; the program's terminal queries get no answer from
// the island (the host answers them); after a reload the island reattaches and the snapshot
// restores the screen; closing the tab (confirmed, when the shell is not
// seen idle) ends the terminal. No tripwire fires.
func TestLaneTerminalSurvivesReload(t *testing.T) {
	r := startLane(t)
	if err := r.b.Viewport(1440, 900); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	// A fresh session's header toggle opens the empty panel: its start page.
	if err := r.b.Navigate(r.proxy.URL() + "/sessions/" + laneSession); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the side panel's toggle", laneReady+`!!document.querySelector('#side-toggle') && !document.querySelector('#aside .side-tab')`)
	r.waitFor(t, "the side panel's toggle pressed", lanePress("#side-toggle", `/[?&]side=t1/.test(location.search)`, `true`))
	r.waitFor(t, "the side panel's New terminal button", `/[?&]side=t1/.test(location.search) && !!document.querySelector('#aside form.side-new button')`)
	// A mouse click, as a person's: nothing (the header's toolbar) may cover it.
	r.waitFor(t, "New terminal pressed", laneNewTerm("t1"))
	r.waitFor(t, "the attached terminal", `/[?&]side=term(%3A|:)/.test(location.search) && !!`+laneTermFrame)
	// The stream can draw the aside again at any moment, which puts a new frame
	// with a new island in the old one's place. So each look at the island finds
	// it and acts on it in one evaluation, which no redraw can part.
	island := `(` + laneTermFrame + `)?.querySelector('dsh-terminal')`
	r.waitFor(t, "the terminal fitted to its pane", `(() => { const el = `+island+`; const p = el?.fit.proposeDimensions(); return !!p && p.cols === el.term.cols && p.rows === el.term.rows; })()`)
	// Status, cursor, attribute, mode, version, window, setting and color
	// queries written to the screen produce no input. They are written once for
	// each island, when it shows the host's screen: the modes that come with the
	// screen make xterm report its focus, which answers no query. A reply of any
	// island stays in the page's list.
	r.waitFor(t, "the queries written", `(() => {
  const el = `+island+`;
  if (!el?.querySelector('.xterm-rows').textContent.trim()) return false;
  const got = window.laneReplies ||= [];
  if (!el.laneAsked) {
    el.laneAsked = true;
    const d = el.term.onData((s) => got.push(s));
    el.term.write('\x1b[6n\x1b[5n\x1b[c\x1b[>c\x1b[?25$p\x1b[>q\x1b[14t\x1b]11;?\x07\x1bP$qm\x1b\\', () => setTimeout(() => { d.dispose(); el.laneAnswered = true; }, 50));
  }
  return !!el.laneAnswered;
})()`)
	if got, err := scenario.Eval[string](r.b, `JSON.stringify(window.laneReplies)`); err != nil || got != "[]" {
		t.Errorf("the island answered terminal queries: %s %v", got, err)
	}
	// xterm's own input path (onData, then the socket), as a key typed into it:
	// CDP's synthetic key events reach xterm twice (keydown text and keypress).
	// The island drops what is typed before the host has made it the owner. The
	// mark is the page's, so the command is sent once whatever is drawn after it:
	// a new island's screen can be behind the host, so it is not asked.
	r.waitFor(t, "the command typed into the terminal", `(() => {
  if (window.laneTyped) return true;
  const el = `+island+`;
  if (!el?.matches('[data-state="connected"][data-owner="true"]') || el.term.options.disableStdin || el.ws?.readyState !== WebSocket.OPEN) return false;
  window.laneTyped = true;
  el.term.input('echo lanemark\r', true);
  return true;
})()`)
	// The command line and its output: the shell ran it.
	r.waitFor(t, "the command's output", laneTermCount+` >= 2`)

	if err := r.b.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	r.waitFor(t, "the terminal reattached with its screen", `!!`+laneTermFrame+` && `+laneTermCount+` >= 2`)

	// A later attach of the same terminal (another page) takes input: the
	// island becomes a read-only viewer that follows the host's grid, and
	// "Take control" makes it the owner again, fitted to its pane.
	if _, err := scenario.Eval[bool](r.b, `(() => { const el = `+island+`; const u = new URL(el.socketPath, location.href); u.protocol = u.protocol === 'https:' ? 'wss:' : 'ws:'; u.searchParams.set('ctl', '1'); const ws = new WebSocket(u); ws.binaryType = 'arraybuffer'; window.laneOther = ws; ws.onmessage = (e) => { const b = new Uint8Array(e.data); if (b[0] === 1) { window.laneOtherCtl = JSON.parse(new TextDecoder().decode(b.subarray(1))); } }; return true; })()`); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the island a viewer", `window.laneOtherCtl?.owner === true && `+island+`?.dataset.owner === 'false' && `+island+`.term.options.disableStdin === true && !`+island+`.control.hidden`)
	if _, err := scenario.Eval[bool](r.b, `(window.laneOther.send(new Uint8Array([1, 0, 97, 0, 23])), true)`); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the viewer at the host's 97x23", island+`?.term.cols === 97 && `+island+`.term.rows === 23`)
	if _, err := scenario.Eval[bool](r.b, `(`+island+`.control.click(), true)`); err != nil {
		t.Fatalf("take control: %v", err)
	}
	r.waitFor(t, "the island the owner again, fitted", `window.laneOtherCtl?.owner === false && `+island+`?.dataset.owner === 'true' && !`+island+`.term.options.disableStdin && (() => { const el = `+island+`; const p = el.fit.proposeDimensions(); return !!p && p.cols === el.term.cols && p.rows === el.term.rows && el.control.hidden; })()`)
	if _, err := scenario.Eval[bool](r.b, `(window.laneOther.close(), true)`); err != nil {
		t.Fatal(err)
	}

	// The network drops the terminal's socket and stays down: the island
	// shows it disconnected, and what is typed meanwhile is dropped, never
	// sent later. Back up, the island reattaches by itself and takes input.
	r.proxy.HoldSockets()
	if n := r.proxy.CutSockets(); n == 0 {
		t.Fatal("no terminal socket open at the proxy")
	}
	r.waitFor(t, "the island disconnected", `(() => { const f = document.querySelector('#aside dsh-terminal > iframe:not([hidden])'); return f?.contentDocument?.querySelector('dsh-terminal')?.dataset.state === 'disconnected'; })()`)
	if _, err := scenario.Eval[bool](r.b, `(() => { const f = document.querySelector('#aside dsh-terminal > iframe:not([hidden])'); f.contentDocument.querySelector('dsh-terminal').term.input('echo lanegone\r', true); return true; })()`); err != nil {
		t.Fatalf("type while disconnected: %v", err)
	}
	r.proxy.ReleaseSockets()
	r.waitFor(t, "the island reattached", `!!`+laneTermFrame+` && `+island+`?.dataset.owner === 'true'`)
	if _, err := scenario.Eval[bool](r.b, `(`+island+`.term.input('echo laneback\r', true), true)`); err != nil {
		t.Fatalf("type after the reconnect: %v", err)
	}
	r.waitFor(t, "the command after the reconnect", laneScreenCount("laneback")+` >= 2`)
	if n, err := scenario.Eval[int](r.b, laneScreenCount("lanegone")); err != nil || n != 0 {
		t.Errorf("keys typed while disconnected reached the shell (%d, %v)", n, err)
	}

	// A full-screen program on the alternate screen draws its size on its
	// last row: resizing the owner's pane resizes the terminal and the
	// program redraws at the new size; a reload restores its screen.
	if _, err := scenario.Eval[bool](r.b, `(`+island+`.term.input(`+"`"+laneFullScreen()+"`"+` + '\r', true), true)`); err != nil {
		t.Fatalf("start the full-screen program: %v", err)
	}
	drawn := `(() => { const el = ` + island + `; return !!el && el.term.buffer.active.type === 'alternate' && ((` + laneTermFrame + `)?.querySelector('.xterm-rows')?.textContent || '').includes('lanefull=' + el.term.cols + 'x' + el.term.rows); })()`
	r.waitFor(t, "the full-screen program drawn at the pane's size", drawn)
	before, err := scenario.Eval[int](r.b, island+`.term.cols`)
	if err != nil {
		t.Fatal(err)
	}
	// The owner's pane narrows and shortens (as a split or a dragged edge does).
	if _, err := scenario.Eval[bool](r.b, `(() => { const el = document.querySelector('#aside dsh-terminal'); el.style.width = '420px'; el.style.height = '300px'; el.style.flex = 'none'; return true; })()`); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the program redrawn at the owner's new size", island+`.term.cols !== `+itoa(before)+` && `+drawn)
	if err := r.b.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	r.waitFor(t, "the full-screen program restored after the reload", `!!`+laneTermFrame+` && `+drawn)
	if _, err := scenario.Eval[bool](r.b, `(`+island+`.term.input('\x03', true), true)`); err != nil {
		t.Fatalf("interrupt the program: %v", err)
	}
	r.waitFor(t, "the program interrupted, back on the normal screen", island+`?.term.buffer.active.type === 'normal'`)

	if err := r.b.Click(`#aside .side-tab[data-tab^="term:"] .side-close`); err != nil {
		t.Fatalf("close the tab: %v", err)
	}
	// The question (the shell is not seen idle) may come at once or after
	// the panel's refresh: answer it whenever it shows, until the tab is gone.
	gone := `!document.querySelector('#aside .side-tab') && !document.querySelector('#aside dsh-terminal')`
	closing, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if scenario.Poll(closing, func() bool {
		if ok, _ := scenario.Eval[bool](r.b, gone); ok {
			return true
		}
		laneAnswerBusy(r.b)
		return false
	}) != nil {
		t.Fatal("closing the tab left it in the panel")
	}
	if _, err := scenario.Eval[bool](r.b, `(window.laneTerms = undefined, fetch('/api/terminals/`+laneSession+`', {credentials: 'same-origin'}).then((x) => x.text()).then((s) => { window.laneTerms = s; }, (e) => { window.laneTerms = 'failed: ' + e; }), true)`); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the terminal roster", `window.laneTerms !== undefined`)
	n, err := scenario.Eval[string](r.b, `window.laneTerms`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(n, `"id"`) || strings.HasPrefix(n, "failed") {
		t.Errorf("closing the tab left the terminal running: %s", n)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
