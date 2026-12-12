//go:build scenario

package web

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// laneS48HostScreen is the expression of how the shown island's screen
// differs from the host's, "" when it does not. The host's screen is the
// snapshot a fresh attach of the terminal is sent first (its control frame
// gives the size), replayed into a terminal of the island's own class that
// draws nothing; each row's characters and colours and the cursor are
// compared. The attach takes input for its moment; the island gets it back
// when it closes.
const laneS48HostScreen = `(async () => {
  const el = ` + laneS48Island + `;
  if (!el) return 'no island';
  const u = new URL(el.socketPath, location.href);
  u.protocol = u.protocol === 'https:' ? 'wss:' : 'ws:';
  u.searchParams.set('ctl', '1');
  const host = await new Promise((resolve) => {
    const ws = new WebSocket(u);
    ws.binaryType = 'arraybuffer';
    let ctl = null;
    const timer = setTimeout(() => { ws.close(); resolve(null); }, 10000);
    ws.onmessage = (e) => {
      const b = new Uint8Array(e.data);
      if (b[0] === 1) { ctl = ctl || JSON.parse(new TextDecoder().decode(b.subarray(1))); return; }
      if (ctl) { clearTimeout(timer); ws.close(); resolve({ctl, snap: b.slice(1)}); }
    };
    ws.onerror = () => { clearTimeout(timer); resolve(null); };
  });
  if (!host) return 'no snapshot from the host';
  const h = new el.term.constructor({cols: host.ctl.cols, rows: host.ctl.rows, scrollback: 1000});
  await new Promise((r) => h.write(host.snap, r));
  const a = el.term;
  const rows = (t) => {
    const buf = t.buffer.active, out = [];
    for (let y = 0; y < t.rows; y++) {
      const l = buf.getLine(buf.baseY + y);
      let s = '';
      for (let x = 0; l && x < t.cols; x++) {
        const c = l.getCell(x);
        s += (c.getChars() || ' ') + (c.isFgDefault() ? '' : '{' + c.getFgColorMode() + ':' + c.getFgColor() + '}') + (c.isBgDefault() ? '' : '[' + c.getBgColorMode() + ':' + c.getBgColor() + ']');
      }
      out.push(s.trimEnd());
    }
    return {out, x: buf.cursorX, y: buf.cursorY};
  };
  const want = rows(h), got = rows(a);
  h.dispose();
  if (a.cols !== host.ctl.cols || a.rows !== host.ctl.rows) return 'size ' + a.cols + 'x' + a.rows + ', the host ' + host.ctl.cols + 'x' + host.ctl.rows;
  for (let y = 0; y < want.out.length; y++) {
    if (want.out[y] !== got.out[y]) return 'row ' + y + ': island ' + JSON.stringify(got.out[y]) + ', host ' + JSON.stringify(want.out[y]);
  }
  if (want.x !== got.x || want.y !== got.y) return 'cursor ' + got.x + ',' + got.y + ', the host ' + want.x + ',' + want.y;
  return '';
})()`

// laneS48CursorQuery is the shell line (pwsh on Windows, bash elsewhere) that
// asks the terminal for the cursor position once, counts the replies the
// program reads within the next seconds and prints lanecpr=<count>.
func laneS48CursorQuery() string {
	if runtime.GOOS == "windows" {
		return `$e=[char]27; [Console]::Write("$e[6n"); Start-Sleep -Milliseconds 2000; $s=''; while ([Console]::KeyAvailable) { $s += [Console]::ReadKey($true).KeyChar }; 'lane' + 'cpr=' + ([regex]::Matches($s, '\d+;\d+R')).Count`
	}
	return `n=0; printf '\033[6n'; while IFS= read -rs -t 2 -d R x; do n=$((n+1)); done; echo "lane""cpr=$n"`
}

// TestLaneS48TerminalSync is DH-E-EXEC-9's screen clauses on a terminal the
// person opens: the island's screen, colours and cursor equal the host's
// after it opens and after a reload, and a program's cursor-position query
// gets exactly one reply (the host's; the island answers none). No tripwire
// fires.
func TestLaneS48TerminalSync(t *testing.T) {
	r := startLane(t)
	if err := r.b.Viewport(1440, 900); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	if err := r.b.Navigate(r.proxy.URL() + "/sessions/" + laneSession + "?side=t1"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the side panel's New terminal button", laneReady+`!!document.querySelector('#aside form.side-new button')`)
	if err := r.b.Click("#aside form.side-new button"); err != nil {
		t.Fatalf("new terminal: %v", err)
	}
	// The island shows connected as its socket opens, but takes input only
	// once the host's control frame makes it the owner; keys typed before
	// that are dropped.
	r.waitFor(t, "the attached terminal", `/[?&]side=term(%3A|:)/.test(location.search) && !!`+laneTermFrame+` && `+laneS48Island+`?.dataset.owner === 'true'`)
	laneS48Type(t, r.b, laneS48Line(filepath.Join(r.work, "lane-sync.txt"))+"\r")
	r.waitFor(t, "the line's output", laneScreenCount("lane42secret")+` >= 1 && `+laneS48Red)

	same := func(when string) {
		t.Helper()
		var (
			diff string
			err  error
		)
		// The shell may still be drawing its prompt.
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if scenario.Poll(ctx, func() bool {
			diff, err = scenario.Eval[string](r.b, laneS48HostScreen)
			return err != nil || diff == ""
		}) == nil && err == nil {
			return
		}
		if err != nil {
			t.Fatalf("compare the screens %s: %v", when, err)
		}
		t.Errorf("the island's screen %s differs from the host's: %s", when, diff)
	}
	same("after the open")
	if err := r.b.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	r.waitFor(t, "the terminal reattached", `!!`+laneTermFrame+` && `+laneS48Island+`?.dataset.owner === 'true' && `+laneS48Red)
	same("after the reload")

	// The comparison's attach took input for its moment: the island takes
	// it back once the host says so.
	r.waitFor(t, "the island back in control", laneS48Island+`?.dataset.owner === 'true'`)
	laneS48Type(t, r.b, laneS48CursorQuery()+"\r")
	counted, cancel := context.WithTimeout(t.Context(), laneWait)
	defer cancel()
	var text string
	if scenario.Poll(counted, func() bool {
		text, _ = scenario.Eval[string](r.b, laneS48Rows)
		return strings.Count(text, "lanecpr=") >= 1
	}) != nil {
		t.Fatalf("the cursor query printed no count:\n%s", text)
	}
	if !strings.Contains(text, "lanecpr=1") {
		t.Errorf("the program's cursor-position query was answered other than once:\n%s", text)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
