//go:build scenario

package scenarios

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// exec4Settle is how long after disposal the shell, its child and the command
// files have to be gone.
const exec4Settle = 30 * time.Second

// exec4Page is the text of the page vim opens.
const exec4Page = "exec4 editor page"

var (
	exec4State = regexp.MustCompile(`cwd=(\S+) x=(\S*) shell=(\d+)`)
	exec4After = regexp.MustCompile(`x=(\S*) shell=(\d+) child=(\d+)`)
	exec4Vim   = regexp.MustCompile(`vim-quit x=(\S*) shell=(\d+)`)
)

// TestExecPersistentBashKeepsStateAndCloses is the DH-E-EXEC-4 scenario
// (docs/harness/areas/execution.md; tech-spec sec. 4.5: authored and run in
// DH-S-39, step 39.6): on Linux the persistent bash tool keeps its state between
// calls, survives an interrupt and is closed with its owner.
//
// Given a Linux host with bash and vim on PATH, and a session with the persistent bash
// tool on a scripted endpoint (no model key),
// When the calls cd to a temp directory and export X=1; print both with the
// shell's pid; write a heredoc holding TAB and ESC bytes to a file; run sleep 600
// with a 2 s timeout; start a background child and print X and the shell's pid
// again; open a page in vim in the same shell, drive it with raw keystrokes
// (insert, ESC, write, quit) and print X and the shell's pid once more; then
// the session is closed, disposing its agent,
// Then every call but the interrupted one settles on its end line; the state
// persists and the same shell answers throughout; the file holds the exact
// bytes; the timed-out call keeps the shell and X is still 1; the vim call's
// output holds the editor's page, the keystrokes edited it, and the shell is
// given back with its state; after disposal the shell and its child are gone
// and no command file is left in the run directory.
// The persistent tool has no model-facing raw send (execution.md), so the raw
// keystrokes, ESC included, reach vim through its -s script input: vim reads
// them as typed keys on the persistent shell's terminal. t_ti and t_te are
// cleared so the page is drawn on the main screen and returns in the output.
//
// Inputs: DSH_SCENARIO_EXEC4_LAYER, a layer over {endpoint} and {rundir}
// registering DSH_SCENARIO_EXEC4_ROUTE on {endpoint} with a scenario-local key
// and mounting the persistent bash tool (shellexec.tools-persistent, backend
// bash) with runDir {rundir}; DSH_SCENARIO_EXEC4_MODEL. Cleanup removes the temp
// directories and kills the recorded pids.
//
//dsh:scenario DH-E-EXEC-4
func TestExecPersistentBashKeepsStateAndCloses(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Fatalf("DH-E-EXEC-4 runs on Linux, not %s", runtime.GOOS)
	}
	layerT := need(t, "DSH_SCENARIO_EXEC4_LAYER", "a layer over {endpoint} and {rundir} mounting the persistent bash tool with runDir {rundir}")
	route := &protocol.ModelRoute{
		Provider: need(t, "DSH_SCENARIO_EXEC4_ROUTE", "the route the layer registers on the scripted endpoint"),
		Model:    need(t, "DSH_SCENARIO_EXEC4_MODEL", "a model of that route"),
	}
	bin := dshBinary(t)

	t.Run("state-interrupt-dispose", func(t *testing.T) {
		m := startScriptedModel(t)
		runDir := filepath.Join(t.TempDir(), "run")
		layer := writeLayer(t, expand(layerT, map[string]string{"endpoint": m.URL, "rundir": runDir}))
		h := startSDK(t, bin, nil, []string{"--layer", layer})
		session := h.createIn(t, route, t.TempDir(), "danger-full-access")
		work := t.TempDir()
		const bytes = "col1\tcol2 \x1b[1mbold\x1b[0m end\n"
		if _, err := shell(t, "command -v vim"); err != nil {
			t.Fatalf("fixture: no vim on PATH: %v", err)
		}
		page, edited, keys := filepath.Join(work, "page.txt"), filepath.Join(work, "edited.txt"), filepath.Join(work, "keys")
		if err := os.WriteFile(page, []byte(exec4Page+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(keys, []byte(":redraw!\rIx-\x1b:w! "+edited+"\r:q!\r"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := runPersistent(t, h, m, session,
			persistentCall("bash", "cd '"+work+"' && export X=1", 0),
			persistentCall("bash", `printf 'cwd=%s x=%s shell=%s\n' "$PWD" "$X" "$$"`, 0),
			persistentCall("bash", "cat > bytes.txt <<'EOF'\n"+bytes+"EOF", 0),
			persistentCall("bash", "sleep 600", 2000),
			persistentCall("bash", `sleep 900 >/dev/null 2>&1 & printf 'x=%s shell=%s child=%s\n' "$X" "$$" "$!"`, 0),
			persistentCall("bash", "vim -u NONE -N -i NONE --cmd 'set t_ti= t_te=' -s '"+keys+"' '"+page+"'", 0),
			persistentCall("bash", `printf 'vim-quit x=%s shell=%s\n' "$X" "$$"`, 0),
		)
		for i, res := range r {
			t.Logf("DH-E-EXEC-4 call %d: outcome %s, exit %d, shell %s, cwd %s", i+1, res.Outcome, res.ExitCode, res.ShellState, res.Cwd)
			if i != 3 && (!res.completed() || res.ExitCode != 0) {
				t.Errorf("call %d did not settle on its end line with exit 0: %+v", i+1, res)
			}
		}
		state := exec4State.FindStringSubmatch(r[1].Output)
		after := exec4After.FindStringSubmatch(r[4].Output)
		if state == nil || after == nil {
			t.Fatalf("the state lines are missing: %q, %q", r[1].Output, r[4].Output)
		}
		shellPid, _ := strconv.Atoi(state[3])
		childPid, _ := strconv.Atoi(after[3])
		t.Cleanup(func() {
			for _, pid := range []int{shellPid, childPid} {
				if pidAlive(t, pid) {
					_, _ = shell(t, "kill -9 "+strconv.Itoa(pid))
				}
			}
		})
		if wantCwd, _ := filepath.EvalSymlinks(work); state[1] != work && state[1] != wantCwd || state[2] != "1" {
			t.Errorf("after cd and export the shell printed cwd %s, X %q; want %s and 1", state[1], state[2], work)
		}
		if got, err := os.ReadFile(filepath.Join(work, "bytes.txt")); err != nil || string(got) != bytes {
			t.Errorf("the heredoc wrote %q (%v); want the exact bytes %q", got, err, bytes)
		}
		if r[3].Outcome != "timed-out" || r[3].ShellState != "kept" {
			t.Errorf("sleep 600 with a 2 s timeout: outcome %s, shell %s; want timed-out with the shell kept", r[3].Outcome, r[3].ShellState)
		}
		if after[1] != "1" || after[2] != state[3] || r[4].ShellState != "kept" {
			t.Errorf("after the interrupt X is %q in shell %s (%s); want 1 in the same shell %s, kept", after[1], after[2], r[4].ShellState, state[3])
		}

		if !strings.Contains(r[5].Output, exec4Page) || !strings.Contains(r[5].Output, "~") {
			t.Errorf("the vim call's output holds no editor page (%q and the ~ filler): %q", exec4Page, r[5].Output[max(0, len(r[5].Output)-400):])
		}
		if got, err := os.ReadFile(edited); err != nil || string(got) != "x-"+exec4Page+"\n" {
			t.Errorf("the raw keystrokes wrote %q (%v); want %q", got, err, "x-"+exec4Page+"\n")
		}
		if v := exec4Vim.FindStringSubmatch(r[6].Output); v == nil || v[1] != "1" || v[2] != state[3] || r[6].ShellState != "kept" {
			t.Errorf("after vim quit the shell printed %q (%s); want X 1 in the same shell %s, kept", r[6].Output, r[6].ShellState, state[3])
		}

		took := closeSession(t, h, session)
		t.Logf("DH-E-EXEC-4 session/close returned in %s", took)
		goneWithin(t, shellPid, "the disposed agent's shell", exec4Settle)
		goneWithin(t, childPid, "the disposed shell's background child", exec4Settle)
		noCommandFilesWithin(t, "after disposal", runDir, exec4Settle)
	})

}
