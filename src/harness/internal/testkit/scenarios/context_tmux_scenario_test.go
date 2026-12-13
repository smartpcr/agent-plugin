//go:build scenario

package scenarios

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The DH-S-49 terminal-location scenario (context-compaction-skill.md sec. 9,
// DH-E-CONTEXT-6; implementation-plan.md Stage 2.3, authored for 58.19 and run
// only in Stage 11.6). It drives the built dsh over its SDK protocol and reads
// only the committed log.

// ctx6Kind is the source kind of a terminal-location message.
const ctx6Kind = "tmux"

// ctx6Prompt is each turn's prompt: the scenario checks only context messages.
const ctx6Prompt = "Reply with the single word ok."

// TestTerminalLocationOnlyInsideARealTmuxPane is DH-E-CONTEXT-6.
//
// Given Linux with tmux (TEC-3 preflight `tmux -V` on the wsl lane, and
// `script` for the inherited-environment terminal), the built dsh and an empty
// temporary home, the tmux contributor enabled; when a command-line session runs
// (1) inside a tmux pane, (2) in a terminal started from that pane that only
// inherited tmux's environment, and (3) its pane is moved to another window
// between two turns; then (1) one reading names the pane, (2) there is no
// reading, (3) one new reading on the next turn and none on unchanged turns.
//
// dsh runs as the pane's program, its standard input and output FIFOs the
// scenario's SDK client reaches through a relay, its standard error the pane's
// own terminal; in (2) `script` gives it a terminal of its own inside the pane.
// The tmux server runs on a socket in the session's workspace, so the probe
// reaches it under the session's sandbox, with a minimal environment of its
// own, so the pane inherits nothing of this process but PATH, HOME and TERM.
//
// Inputs: DSH_SCENARIO_<route>_MODEL; DSH_SCENARIO_CONTEXT6_LAYER a layer over
// {route} registering that client route (or the replay provider, since only the
// context messages are checked) and mounting context.tmux and the shell seam.
//
// Cleanup: the tmux server is killed (every pane with it); the launcher removes
// the home.
//
//dsh:scenario DH-E-CONTEXT-6
func TestTerminalLocationOnlyInsideARealTmuxPane(t *testing.T) {
	if runtime.GOOS != "linux" {
		scenario.Cause(t, "DH-E-CONTEXT-6 runs on the wsl lane, not on "+runtime.GOOS)
		t.Fatalf("DH-E-CONTEXT-6 runs on the wsl lane, not on %s", runtime.GOOS)
	}
	ctx6Preflight(t)
	layerT := need(t, "DSH_SCENARIO_CONTEXT6_LAYER", "a layer over {route} registering that client route and mounting context.tmux and the shell seam")
	bin := dshBinary(t)
	forEachRoute(t, func(t *testing.T, r clientRoute) {
		layer := writeLayer(t, expand(layerT, map[string]string{"route": r.ID}))
		route := &protocol.ModelRoute{Provider: r.ID, Model: r.model(t)}

		t.Run("in a pane, then moved", func(t *testing.T) {
			p := ctx6Start(t, bin, layer, false)
			session := p.h.createIn(t, route, p.work, "workspace-write")
			p.h.keepExport(t, session)
			ctxTurn(t, p.h, session, ctx6Prompt)
			readings := ctxSourced(t, p.h.history(t, session), ctx6Kind)
			if len(readings) != 1 || ctxHolding(t, readings, "terminal: tmux pane "+p.pane) != 1 {
				t.Fatalf("(1) %d readings after the first turn (%d naming pane %s), want exactly one naming it", len(readings), ctxHolding(t, readings, "terminal: tmux pane "+p.pane), p.pane)
			}
			ctxTurn(t, p.h, session, ctx6Prompt)
			if n := len(ctxSourced(t, p.h.history(t, session), ctx6Kind)); n != 1 {
				t.Fatalf("(3) an unchanged turn added a reading: %d readings", n)
			}
			p.tmux(t, "break-pane", "-d", "-s", p.pane)
			window := strings.TrimSpace(p.tmux(t, "display-message", "-p", "-t", p.pane, "#{window_index}"))
			ctxTurn(t, p.h, session, ctx6Prompt)
			readings = ctxSourced(t, p.h.history(t, session), ctx6Kind)
			if len(readings) != 2 || ctxHolding(t, readings[1:], "terminal: tmux pane "+p.pane, fmt.Sprintf("window %s", window)) != 1 {
				t.Fatalf("(3) after the move: %d readings, want a second one naming pane %s in window %s", len(readings), p.pane, window)
			}
			ctxTurn(t, p.h, session, ctx6Prompt)
			if n := len(ctxSourced(t, p.h.history(t, session), ctx6Kind)); n != 2 {
				t.Fatalf("(3) the turn after the move's reading added one: %d readings", n)
			}
		})

		t.Run("inherited environment only", func(t *testing.T) {
			p := ctx6Start(t, bin, layer, true)
			session := p.h.createIn(t, route, p.work, "workspace-write")
			p.h.keepExport(t, session)
			ctxTurn(t, p.h, session, ctx6Prompt)
			ctxTurn(t, p.h, session, ctx6Prompt)
			if n := len(ctxSourced(t, p.h.history(t, session), ctx6Kind)); n != 0 {
				t.Fatalf("(2) a terminal that only inherited tmux's environment got %d readings, want none", n)
			}
		})
	})
}

// ctx6Preflight is the TEC-3 preflight: tmux, and script for case (2). A
// failure records `fail (preflight: tmux)` (D-M5-5 may record the row
// `dropped (environment unavailable: tmux)` from this record) and never skips.
func ctx6Preflight(t *testing.T) {
	t.Helper()
	for _, probe := range [][]string{{"tmux", "-V"}, {"script", "--version"}} {
		out, err := exec.Command(probe[0], probe[1:]...).CombinedOutput()
		if err != nil {
			reason := fmt.Sprintf("fail (preflight: tmux): %s: %v: %s", strings.Join(probe, " "), err, strings.TrimSpace(string(out)))
			scenario.Cause(t, reason)
			t.Fatal(reason)
		}
		t.Logf("preflight: %s: %s", strings.Join(probe, " "), strings.TrimSpace(string(out)))
	}
}

// ctx6Pane is one dsh running as a tmux pane's program, and its SDK client.
type ctx6Pane struct {
	h      *sdkHost
	socket string // the tmux server's socket
	pane   string // the pane's id, %N
	work   string // the session's working directory
}

// tmux runs one tmux command against p's server and returns its output.
func (p ctx6Pane) tmux(t *testing.T, args ...string) string {
	t.Helper()
	out, err := ctx6Tmux(p.socket, args...)
	if err != nil {
		t.Fatalf("tmux %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return out
}

// ctx6Tmux runs tmux on socket with a minimal environment of its own (the
// server it starts keeps it, so a pane inherits nothing else of this process).
func ctx6Tmux(socket string, args ...string) (string, error) {
	cmd := exec.Command("tmux", append([]string{"-S", socket, "-f", "/dev/null"}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "TERM=xterm-256color"}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// ctx6Start starts a tmux server and a pane whose program is bin with layer in
// SDK mode, reached by the client through two FIFOs and a relay that startSDK
// launches. With inherited, the pane runs bin under `script`, a terminal of its
// own that only inherited the pane's environment.
func ctx6Start(t *testing.T, bin, layer string, inherited bool) ctx6Pane {
	t.Helper()
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	p := ctx6Pane{socket: filepath.Join(work, ".tmux.sock"), work: work}
	in, out, env := filepath.Join(dir, "in"), filepath.Join(dir, "out"), filepath.Join(dir, "env.sh")
	for _, f := range []string{in, out} {
		if b, err := exec.Command("mkfifo", f).CombinedOutput(); err != nil {
			t.Fatalf("mkfifo %s: %v: %s", f, err, b)
		}
	}
	if _, err := ctx6Tmux(p.socket, "new-session", "-d", "-s", "ctx6", "-x", "160", "-y", "48"); err != nil {
		t.Fatalf("tmux new-session: %v", err)
	}
	// Registered before startSDK, so it runs after the client's close has let
	// dsh end at its input's end of file.
	t.Cleanup(func() { _, _ = ctx6Tmux(p.socket, "kill-server") })

	run := "exec " + ctxQuote(bin) + " --layer " + ctxQuote(layer) + " sdk <" + ctxQuote(in) + " >" + ctxQuote(out)
	if inherited {
		run = "exec script -qec " + ctxQuote(run) + " /dev/null"
	}
	// The pane keeps tmux's TMUX and TMUX_PANE over the relay's environment
	// (the launcher's: scrubbed, with the temporary home's DSH_HOME).
	paneSh := filepath.Join(dir, "pane.sh")
	ctxWrite(t, paneSh, "tmux_=$TMUX pane_=$TMUX_PANE\n. "+ctxQuote(env)+"\nexport TMUX=\"$tmux_\" TMUX_PANE=\"$pane_\"\ncd "+ctxQuote(work)+"\n"+run+"\n", 0o755)
	relay := filepath.Join(dir, "relay.sh")
	ctxWrite(t, relay, "export -p > "+ctxQuote(env)+"\n"+
		ctxQuote("tmux")+" -S "+ctxQuote(p.socket)+" new-window -d -P -F '#{pane_id}' -t ctx6: \"sh "+strings.ReplaceAll(ctxQuote(paneSh), `"`, `\"`)+"\" > "+ctxQuote(filepath.Join(dir, "pane"))+" || exit 1\n"+
		"exec 3<&0\ncat <&3 >"+ctxQuote(in)+" &\nexec cat <"+ctxQuote(out)+"\n", 0o755)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatalf("no sh: %v", err)
	}
	// startSDK's initialize is answered through the relay's cat, which starts
	// only after new-window has written the pane's id.
	p.h = startSDK(t, sh, nil, []string{relay})
	b, err := os.ReadFile(filepath.Join(dir, "pane"))
	if p.pane = strings.TrimSpace(string(b)); err != nil || !strings.HasPrefix(p.pane, "%") {
		t.Fatalf("the relay named no pane: %q, %v", b, err)
	}
	return p
}
