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

// laneType is the expression that types input, a JavaScript expression, into
// the attached terminal once for each page, by mark on the page's window. It
// waits for an island that the host has made the owner and whose socket is
// open: any other drops what is typed.
func laneType(mark, input string) string {
	return `(() => {
  if (window.` + mark + `) return true;
  const el = (` + laneTermFrame + `)?.querySelector('dsh-terminal');
  if (!el?.matches('[data-state="connected"][data-owner="true"]') || el.term.options.disableStdin || el.ws?.readyState !== WebSocket.OPEN) return false;
  window.` + mark + ` = true;
  el.term.input(` + input + `, true);
  return true;
})()`
}

// laneCloseTab is the expression that presses "close" on the side panel's
// terminal tab, once for each tab element the stream draws and only while no
// "close a busy tab?" question shows. It presses a button that htmx has wired
// and that is drawn with nothing over its centre, and is true when the tab that
// shows has been pressed.
const laneCloseTab = `(() => {
  const b = document.querySelector('#aside .side-tab[data-tab^="term:"] .side-close');
  const tab = b?.closest('.side-tab');
  if (!tab || tab.lanePressed) return !!tab;
  if (document.querySelector('#aside .side-busy-close') || !b['htmx-internal-data']?.initHash) return false;
  b.scrollIntoView({block: 'center'});
  const box = b.getBoundingClientRect();
  if (!(box.height > 0) || !b.contains(document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2))) return false;
  tab.lanePressed = true;
  b.click();
  return true;
})()`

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
	// A redraw's new island attaches later still and owns the terminal, so the
	// second socket claims it once for each island: when the host has made the
	// island the owner, and after the claim before it is closed.
	claimed := `(() => {
  const el = ` + island + `;
  if (!el || el.laneClaimed) return el;
  if (el.dataset.owner !== 'true') return null;
  el.laneClaimed = true;
  window.laneOther?.close();
  window.laneOtherCtl = undefined;
  const u = new URL(el.socketPath, location.href);
  u.protocol = u.protocol === 'https:' ? 'wss:' : 'ws:';
  u.searchParams.set('ctl', '1');
  const ws = window.laneOther = new WebSocket(u);
  ws.binaryType = 'arraybuffer';
  ws.onmessage = (e) => { const b = new Uint8Array(e.data); if (b[0] === 1 && window.laneOther === ws) { window.laneOtherCtl = JSON.parse(new TextDecoder().decode(b.subarray(1))); } };
  return el;
})()`
	viewer := `window.laneOtherCtl?.owner === true && el?.dataset.owner === 'false' && el.term.options.disableStdin === true && !el.control.hidden`
	r.waitFor(t, "the island a viewer", `(() => { const el = `+claimed+`; return `+viewer+`; })()`)
	r.waitFor(t, "the viewer at the host's 97x23", `(() => {
  const el = `+claimed+`;
  if (!(`+viewer+`)) return false;
  if (!window.laneOther.laneSized) {
    window.laneOther.laneSized = true;
    window.laneOther.send(new Uint8Array([1, 0, 97, 0, 23]));
  }
  return el.term.cols === 97 && el.term.rows === 23;
})()`)
	r.waitFor(t, "take control pressed", `window.laneControl || (() => { const el = `+island+`; if (!el) return false; window.laneControl = true; el.control.click(); return true; })()`)
	r.waitFor(t, "the island the owner again, fitted", `window.laneOtherCtl?.owner === false && `+island+`?.dataset.owner === 'true' && !`+island+`.term.options.disableStdin && (() => { const el = `+island+`; const p = el.fit.proposeDimensions(); return !!p && p.cols === el.term.cols && p.rows === el.term.rows && el.control.hidden; })()`)
	if _, err := scenario.Eval[bool](r.b, `(window.laneOther.close(), true)`); err != nil {
		t.Fatal(err)
	}

	// The network drops the terminal's socket and stays down: the island
	// shows it disconnected, and what is typed meanwhile is dropped, never
	// sent later. Back up, the island reattaches by itself and takes input.
	// The island attached at the cut has to show it, and that cut has to have
	// dropped a socket. A redraw's new island opens its socket while the network
	// is down, or just before: held at the proxy or missed by the cut, it never
	// closes. So when another island than the one attached at the cut is in the
	// page, the network comes back and drops again for it, all in one wait.
	attached := `(() => { const el = ` + island + `; if (el?.dataset.owner !== 'true' || el.ws?.readyState !== WebSocket.OPEN) return false; el.laneAtCut = true; return true; })()`
	typed := `(() => {
  const el = document.querySelector('#aside dsh-terminal > iframe:not([hidden])')?.contentDocument?.querySelector('dsh-terminal');
  if (!el?.laneAtCut) return 'redrawn';
  if (el.dataset.state !== 'disconnected') return 'not disconnected';
  try { el.term.input('echo lanegone\r', true); } catch (e) { return 'failed: ' + e; }
  return 'typed';
})()`
	down, stop := context.WithTimeout(t.Context(), laneWait)
	defer stop()
	var (
		cut     bool
		dropped int
		seen    string
		last    error
	)
	if scenario.Poll(down, func() bool {
		if !cut {
			if cut, last = scenario.Eval[bool](r.b, attached); !cut {
				seen = "not attached"
				return false
			}
			r.proxy.HoldSockets()
			dropped = r.proxy.CutSockets()
		}
		if seen, last = scenario.Eval[string](r.b, typed); last != nil {
			return false
		}
		if seen == "redrawn" {
			r.proxy.ReleaseSockets()
			cut = false
			return false
		}
		return dropped == 0 || seen != "not disconnected"
	}) != nil {
		t.Fatalf("waited %v for the island disconnected: %s (%v)", laneWait, seen, last)
	}
	if dropped == 0 {
		t.Fatal("no terminal socket open at the proxy")
	}
	if seen != "typed" {
		t.Fatalf("type while disconnected: %s", seen)
	}
	r.proxy.ReleaseSockets()
	r.waitFor(t, "the island reattached", `!!`+laneTermFrame+` && `+island+`?.dataset.owner === 'true'`)
	r.waitFor(t, "the command typed after the reconnect", laneType("laneBack", `'echo laneback\r'`))
	r.waitFor(t, "the command after the reconnect", laneScreenCount("laneback")+` >= 2`)
	if n, err := scenario.Eval[int](r.b, laneScreenCount("lanegone")); err != nil || n != 0 {
		t.Errorf("keys typed while disconnected reached the shell (%d, %v)", n, err)
	}

	// A full-screen program on the alternate screen draws its size on its
	// last row: resizing the owner's pane resizes the terminal and the
	// program redraws at the new size; a reload restores its screen.
	r.waitFor(t, "the full-screen program started", laneType("laneFull", "`"+laneFullScreen()+"`"+` + '\r'`))
	drawn := `(() => { const el = ` + island + `; return !!el && el.term.buffer.active.type === 'alternate' && ((` + laneTermFrame + `)?.querySelector('.xterm-rows')?.textContent || '').includes('lanefull=' + el.term.cols + 'x' + el.term.rows); })()`
	r.waitFor(t, "the full-screen program drawn at the pane's size", drawn)
	// The owner's pane narrows and shortens (as a split or a dragged edge does).
	// A redraw's new pane has the served size again: it is narrowed too, once
	// the program is drawn at that size.
	r.waitFor(t, "the program redrawn at the owner's new size", `(() => {
  const pane = document.querySelector('#aside dsh-terminal');
  if (!`+drawn+`) return false;
  if (!pane.laneNarrowed) {
    pane.laneNarrowed = true;
    window.laneCols ??= `+island+`.term.cols;
    pane.style.width = '420px';
    pane.style.height = '300px';
    pane.style.flex = 'none';
    return false;
  }
  return `+island+`.term.cols !== window.laneCols;
})()`)
	if err := r.b.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	r.waitFor(t, "the full-screen program restored after the reload", `!!`+laneTermFrame+` && `+drawn)
	r.waitFor(t, "the program's interrupt typed", laneType("laneInterrupt", `'\x03'`))
	r.waitFor(t, "the program interrupted, back on the normal screen", island+`?.term.buffer.active.type === 'normal'`)

	gone := `!document.querySelector('#aside .side-tab') && !document.querySelector('#aside dsh-terminal')`
	r.waitFor(t, "the tab's close pressed", laneCloseTab)
	// The question (the shell is not seen idle) may come at once or after
	// the panel's refresh: answer it whenever it shows, until the tab is gone. A
	// redraw can take the question away before it is answered; the tab it draws
	// is then closed as the first was.
	closing, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if scenario.Poll(closing, func() bool {
		if ok, _ := scenario.Eval[bool](r.b, gone); ok {
			return true
		}
		if !laneAnswerBusy(r.b) {
			_, _ = scenario.Eval[bool](r.b, laneCloseTab)
		}
		return false
	}) != nil {
		t.Fatal("closing the tab left it in the panel")
	}
	// The host answers the close with the page to load, and the stream can take
	// the tab away before that page comes: a request of the page before is lost
	// with it. So each page asks once, and the look that sees the answer returns it.
	var n string
	asking, answered := context.WithTimeout(t.Context(), laneWait)
	defer answered()
	if err := scenario.Poll(asking, func() bool {
		n, last = scenario.Eval[string](r.b, `(() => {
  if (!window.laneAsked) {
    window.laneAsked = true;
    fetch('/api/terminals/`+laneSession+`', {credentials: 'same-origin'}).then((x) => x.text()).then((s) => { window.laneTerms = s; }, (e) => { window.laneTerms = 'failed: ' + e; });
  }
  return window.laneTerms ?? '';
})()`)
		return last == nil && n != ""
	}); err != nil {
		t.Fatalf("waited %v for the terminal roster (%v)", laneWait, last)
	}
	if strings.Contains(n, `"id"`) || strings.HasPrefix(n, "failed") {
		t.Errorf("closing the tab left the terminal running: %s", n)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
