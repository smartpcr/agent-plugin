//go:build scenario

package scenarios

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

const (
	// exec3FixtureEnv names the directory of the DH-E-EXEC-3 fixture, a re-exec
	// of this test binary on Windows (exec_job_windows_test.go).
	exec3FixtureEnv = "DSH_SCENARIO_EXEC3_FIXTURE"
	// exec3Settle is the settle deadline within which no fixture process remains.
	exec3Settle = 10 * time.Second
)

// exec3Result is the part of the one-shot tool's result (world/shellexec/tools
// Result) DH-E-EXEC-3 reads.
type exec3Result struct {
	Outcome string `json:"outcome"`
	Stop    *struct {
		Reason string `json:"reason"`
		Cause  string `json:"cause"`
	} `json:"stop"`
	Owner struct {
		Kind  string `json:"kind"`
		Exact bool   `json:"exact"`
	} `json:"owner"`
}

// TestExecJobObjectEndsTheTree is the DH-E-EXEC-3 scenario
// (docs/harness/areas/execution.md; tech-spec sec. 4.5: authored and run in
// DH-S-39, step 39.5): on Windows the one-shot shell's job object ends the whole
// tree, at its timeout and when dsh itself is killed.
//
// Given Windows 11 or Windows Server 2022 and the fixture of exec_job_windows_test.go,
// When the one-shot pwsh tool runs the fixture with a 2 s timeout, and again with
// a long timeout while dsh is ended with taskkill /F mid-run,
// Then in both runs no fixture process remains within exec3Settle; the
// breakaway request was refused; the first result says stop reason timeout and
// owner job-object (exact), with no signal named in its cause; no fixture
// process had a visible console window.
//
// Inputs: DSH_SCENARIO_EXEC3_LAYER, a layer over {endpoint} and {program}
// registering DSH_SCENARIO_EXEC3_ROUTE on {endpoint} with a scenario-local key
// and enabling the one-shot pwsh tool on {program}; DSH_SCENARIO_EXEC3_MODEL;
// DSH_SCENARIO_EXEC3_PWSH, the pwsh 7 program. Cleanup ends every recorded pid.
//
//dsh:scenario DH-E-EXEC-3
func TestExecJobObjectEndsTheTree(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Fatalf("DH-E-EXEC-3 runs on Windows, not %s", runtime.GOOS)
	}
	layerT := need(t, "DSH_SCENARIO_EXEC3_LAYER", "a layer over {endpoint} and {program} enabling the one-shot pwsh tool on {program}")
	route := &protocol.ModelRoute{
		Provider: need(t, "DSH_SCENARIO_EXEC3_ROUTE", "the route the layer registers on the scripted endpoint"),
		Model:    need(t, "DSH_SCENARIO_EXEC3_MODEL", "a model of that route"),
	}
	program := need(t, "DSH_SCENARIO_EXEC3_PWSH", "the pwsh 7 program")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := dshBinary(t)
	start := func(t *testing.T) (*sdkHost, *scriptedModel, string) {
		m := startScriptedModel(t)
		layer := writeLayer(t, expand(layerT, map[string]string{"endpoint": m.URL, "program": program}))
		h := startSDK(t, bin, nil, []string{"--layer", layer})
		return h, m, h.createIn(t, route, t.TempDir(), "danger-full-access")
	}
	fixture := func(dir string, timeoutMs int) scriptedCall {
		q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
		cmd := fmt.Sprintf("$env:%s=%s; & %s; exit $LASTEXITCODE", exec3FixtureEnv, q(dir), q(self))
		return scriptedCall{Name: "pwsh", Args: map[string]any{"command": cmd, "timeout": timeoutMs}, Tag: "exec3-fixture"}
	}

	t.Run("timeout", func(t *testing.T) {
		h, m, session := start(t)
		dir := t.TempDir()
		m.script(fixture(dir, 2000))
		got := toolOutcomes(t, h.runPrompt(t, session, "Run the scripted command.", 5*time.Minute))
		if n := m.pending(); n != 0 || len(got) != 1 {
			t.Fatalf("the turn made %d of 1 scripted calls (%d not made)", len(got), n)
		}
		pids := exec3Pids(t, dir)
		res, ok := findResult(t, got[0], func(r exec3Result) bool { return r.Outcome != "" })
		if !ok {
			t.Fatalf("the result holds no shell result: %s", got[0].Raw)
		}
		t.Logf("DH-E-EXEC-3 timeout: outcome %s, stop %+v, owner %+v", res.Outcome, res.Stop, res.Owner)
		if res.Stop == nil || res.Stop.Reason != "timeout" {
			t.Errorf("the 2 s run was not stopped by its timeout: %s", got[0].Raw)
		}
		if res.Owner.Kind != "job-object" || !res.Owner.Exact {
			t.Errorf("the run's owner is %+v, want an exact job-object: %s", res.Owner, got[0].Raw)
		}
		if res.Stop != nil && strings.Contains(strings.ToLower(res.Stop.Cause), "sig") {
			t.Errorf("the stop names a signal (%q); a job object ends the tree with none", res.Stop.Cause)
		}
		exec3Settled(t, dir, pids)
	})

	t.Run("host-killed", func(t *testing.T) {
		h, m, session := start(t)
		dir := t.TempDir()
		m.script(fixture(dir, 600000))
		h.prompt(t, session, "Run the scripted command.")
		if !pollUntil(2*time.Minute, 200*time.Millisecond, func() bool {
			return fileExists(filepath.Join(dir, "child")) && fileExists(filepath.Join(dir, "grandchild"))
		}) {
			t.Fatalf("fixture: the child and grandchild did not both start\nstderr:\n%s", h.Stderr.String())
		}
		pids := exec3Pids(t, dir)
		dsh := h.Process.Pid()
		if out, err := shell(t, "taskkill /F /PID "+strconv.Itoa(dsh)); err != nil {
			t.Fatalf("taskkill /F dsh (pid %d): %v\n%s", dsh, err, out)
		}
		select {
		case <-h.Process.Exited():
		case <-time.After(exec3Settle):
			t.Fatalf("dsh (pid %d) still runs %s after taskkill /F", dsh, exec3Settle)
		}
		exec3Settled(t, dir, pids)
	})
}

// exec3Pids reads the fixture's recorded pids and ends them when the test ends.
func exec3Pids(t *testing.T, dir string) map[string]int {
	t.Helper()
	pids := map[string]int{}
	for _, name := range []string{"child", "grandchild"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
			pids[name] = pid
		}
	}
	t.Cleanup(func() {
		for _, pid := range pids {
			if pidAlive(t, pid) {
				_, _ = shell(t, "taskkill /F /PID "+strconv.Itoa(pid))
			}
		}
	})
	if len(pids) != 2 {
		t.Fatalf("fixture: recorded pids %v; want the child's and the grandchild's", pids)
	}
	return pids
}

// exec3Settled checks the common Then of both runs: no fixture process remains
// within exec3Settle, the breakaway was refused and no console window showed.
func exec3Settled(t *testing.T, dir string, pids map[string]int) {
	t.Helper()
	for name, pid := range pids {
		goneWithin(t, pid, "the fixture's "+name, exec3Settle)
	}
	breakaway, err := os.ReadFile(filepath.Join(dir, "breakaway"))
	t.Logf("DH-E-EXEC-3 breakaway request: %s", breakaway)
	if err != nil || !strings.HasPrefix(string(breakaway), "refused") {
		t.Errorf("the grandchild's breakaway from the job was not refused: %q (%v)", breakaway, err)
	}
	for _, name := range []string{"child", "grandchild"} {
		if raw, err := os.ReadFile(filepath.Join(dir, name+".console")); err != nil || string(raw) != "false" {
			t.Errorf("the fixture's %s console window visible: %q (%v); want none shown", name, raw, err)
		}
	}
}
