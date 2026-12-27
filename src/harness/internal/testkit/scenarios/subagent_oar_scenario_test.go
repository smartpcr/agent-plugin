//go:build scenario

package scenarios

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// oarBridge is x/oar's bridge script, from this package's directory.
const oarBridge = "../../x/oar/bridge.mjs"

const oarReply = "copied"

// oarTask is the task of upstream's native end-to-end test.
const oarTask = "copy the file input.txt to output.txt in the working directory, change nothing else, then answer with exactly the word " + oarReply + "."

// oarInputs are the operator's Node and OAR package directory after the preflight of
// service:oar-node: node --version is 24 or later, the package names itself and its
// version, and the bridge starts with both, reports that it loaded the package, and
// stops when asked. version is the package's.
func oarInputs(t *testing.T) (node, dir, version string) {
	t.Helper()
	node = m5Input(t, svcNode, "DSH_NODE", "the absolute path of a Node 24 or later executable")
	dir = m5Input(t, svcNode, "DSH_OAR_DIR", "the directory of an installed, released @botiverse/oar package")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "--version").Output()
	m5Preflight(t, svcNode, nodeMajor(string(out), err))
	raw, err := os.ReadFile(filepath.Join(dir, "package.json"))
	m5Preflight(t, svcNode, err)
	var pkg struct{ Name, Version string }
	m5Preflight(t, svcNode, json.Unmarshal(raw, &pkg))
	if pkg.Name != "@botiverse/oar" || pkg.Version == "" {
		m5End(t, preflightRow(svcNode), dir+" holds "+pkg.Name+" "+pkg.Version+", not @botiverse/oar")
	}
	m5Preflight(t, svcNode, oarHealth(ctx, node, dir, pkg.Version))
	t.Logf("evidence: node %s; @botiverse/oar %s in %s; the bridge starts and stops", strings.TrimSpace(string(out)), pkg.Version, dir)
	return node, dir, pkg.Version
}

// oarHealth starts the bridge on the package in dir, asks it to close and is an
// error unless it reported the package loaded, as version, and then left by itself.
func oarHealth(ctx context.Context, node, dir, version string) error {
	cmd := exec.CommandContext(ctx, node, oarBridge, dir)
	var stderr strings.Builder
	cmd.Stdin, cmd.Stderr = strings.NewReader(`{"type":"close"}`+"\n"), &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("the OAR bridge: %w: %s", err, stderr.String())
	}
	var ready struct{ Type, OAR, Failure, Detail string }
	if err := json.Unmarshal(out, &ready); err != nil {
		return fmt.Errorf("the OAR bridge wrote %q, not its one ready line: %w", out, err)
	}
	if ready.Type != "ready" || ready.Failure != "" || ready.OAR != version {
		return fmt.Errorf("the OAR bridge is not ready with %s: %s", version, out)
	}
	return nil
}

// oarVars are the layer's placeholders; {missing} is a Node path that is absent.
func oarVars(node, dir, ws string) map[string]string {
	return map[string]string{"node": filepath.ToSlash(node), "oar": filepath.ToSlash(dir), "missing": filepath.ToSlash(filepath.Join(ws, "no-such-node"))}
}

// oarModeRefused reports the one start failure DH-E-OAR-1 accepts: the OAR release
// takes no permission mode for its native agent (DH-LIB-OAR-R1). A failed login, a
// missing program or any other failed start is not it.
func oarModeRefused(stop, diagnostic string) bool {
	return stop == "start-failed" && strings.Contains(diagnostic, "start failed (permission-mode-refused)")
}

// oarCopies delegates the copy task through tool and checks the reply, the files,
// the one settlement of its run and what record, transcript and log say of its
// confinement and its limit.
//
// refusable is the installed OAR release whose native agent may turn out not to be
// restrictable, or "": that run must then fail as oarModeRefused with nothing copied,
// which is logged with the release and is the one other accepted end.
func oarCopies(t *testing.T, h *sdkHost, root, ws, tool, refusable string) {
	t.Helper()
	line := "line-" + rand.Text() + "\n"
	writeFiles(t, ws, map[string]string{"input.txt": line})
	if err := os.RemoveAll(filepath.Join(ws, "output.txt")); err != nil {
		t.Fatal(err)
	}
	x := xcDelegate(t, h, root, xcTask(tool, oarTask), nil)
	oarLogged(t, h, x)
	oarSettledOnce(t, h, root, x)
	xcNoneLeft(t, x, "the copy task through "+tool)
	if refusable != "" && oarModeRefused(x.settled.Stop, x.settled.Diagnostic) {
		t.Logf("evidence: outcome start failed: @botiverse/oar %s cannot start %s restricted: %s", refusable, tool, x.settled.Diagnostic)
		if xcExists(filepath.Join(ws, "output.txt")) {
			t.Errorf("%s failed to start and still copied the file", tool)
		}
		return
	}
	if refusable != "" {
		t.Logf("evidence: outcome %s: @botiverse/oar %s starts %s restricted", x.settled.Stop, refusable, tool)
	}
	if x.settled.Stop != "completed" || !strings.Contains(x.settled.Output, oarReply) {
		t.Errorf("%s settled %q with %q (%s); want completed with %s", tool, x.settled.Stop, x.settled.Output, x.settled.Diagnostic, oarReply)
	}
	if x.settled.Confined != "by-product" {
		t.Errorf("%s: the record says confined %q; want by-product, the run is outside dsh's sandbox", tool, x.settled.Confined)
	}
	for _, name := range []string{"input.txt", "output.txt"} {
		if got, err := os.ReadFile(filepath.Join(ws, name)); err != nil || string(got) != line {
			t.Errorf("%s: %s holds %q (%v); want %q", tool, name, got, err, line)
		}
	}
	told := false
	for _, o := range toolOutcomes(t, h.history(t, root)) {
		told = told || o.Name == tool && !o.IsError && o.has("confined") && o.has("by-product")
	}
	if !told {
		t.Errorf("%s: the transcript's tool result does not say that the child ran outside the sandbox", tool)
	}
}

// oarLogged requires the host's log line of x's run: that it is outside the sandbox,
// and that the limit it runs under is the 1 h cap.
func oarLogged(t *testing.T, h *sdkHost, x xcRun) {
	t.Helper()
	for _, l := range strings.Split(h.Stderr.String(), "\n") {
		if strings.Contains(l, "a run is outside the sandbox") && strings.Contains(l, x.start.Provider) && strings.Contains(l, "1h0m0s") {
			t.Logf("evidence: the host's log: %s", l)
			return
		}
	}
	t.Errorf("run %s: the host's log has no line that says %s runs outside the sandbox under the 1h0m0s cap", x.start.Run, x.start.Provider)
}

// oarSettledOnce requires one start and one settlement of x's run in root's log.
func oarSettledOnce(t *testing.T, h *sdkHost, root string, x xcRun) {
	t.Helper()
	starts, ends := 0, 0
	started, settled := subLedger(t, h.history(t, root))
	for _, s := range started {
		if s.Run == x.start.Run {
			starts++
		}
	}
	for _, s := range settled {
		if s.Run == x.start.Run {
			ends++
		}
	}
	if starts != 1 || ends != 1 {
		t.Errorf("run %s has %d starts and %d settlements; want one of each", x.start.Run, starts, ends)
	}
}

// oarUnavailable asks for a delegation through tool, whose Node path is missing,
// and requires the call to fail naming Node while the host still answers.
func oarUnavailable(t *testing.T, h *sdkHost, root, tool string) {
	t.Helper()
	evs := h.runPrompt(t, root, xcTask(tool, "answer with the word ok.")+" If the tool fails, do not try again: say so.", xcBound)
	found := false
	for _, o := range toolOutcomes(t, evs) {
		if o.Name != tool {
			continue
		}
		found = true
		if !o.IsError || !o.has("subagent/unavailable") || !strings.Contains(strings.ToLower(string(o.Raw)), "node") {
			t.Errorf("%s with a missing Node answered %s; want subagent/unavailable naming Node", tool, o.Raw)
		}
	}
	if !found {
		t.Errorf("the model never called %s", tool)
	}
	if got := lastAssistantText(t, h.runPrompt(t, root, "Answer with exactly the word alive.", xcBound)); !strings.Contains(got, "alive") {
		t.Errorf("after the failed delegation the host answered %q", got)
	}
}

// oarScriptsGone requires the bridge script's directory in home to be empty or
// absent once the host has stopped: call it before the host starts, so that its check
// runs after the host's stop.
func oarScriptsGone(t *testing.T, home string) {
	t.Helper()
	t.Cleanup(func() {
		left, _ := filepath.Glob(filepath.Join(home, "cache", "oar-bridge", "*"))
		if len(left) != 0 {
			t.Errorf("cleanup: the bridge scripts %v outlived the host", left)
		}
	})
}

// DH-E-OAR-1: delegation through a real OAR to a real installed agent
// (docs/harness/libs/botiverse-oar.md DH-E-OAR-1; DH-LIB-OAR-R1, -R3, -R6, -R7,
// -R10; DH-ADR-23). Authored in Stage 8.4, executed in Stage 11.3 (58.8).
//
// Given Node 24 or later, a released @botiverse/oar, Codex and Claude Code installed
// and signed in, and the built dsh with an instance for each,
// When each instance in turn is asked to copy input.txt to output.txt and reply with
// a fixed word, a third delegation is cancelled two seconds after it starts, and a
// fourth goes to an instance whose Node path is missing,
// Then the first two complete with the word, output.txt equals input.txt, which is
// unchanged, and each run has one start and one settlement whose record says that
// dsh's sandbox did not confine it; the cancelled run is aborted with no process
// left; and the fourth fails subagent/unavailable naming Node while the host goes on.
// The tool result says so too, and the host's log says it with the run's 1 h cap.
// If that release refuses claude a permission mode, the run must fail as "start failed
// (permission-mode-refused)" instead, with nothing copied; any other failed start
// fails the scenario. Either end is logged with the OAR version.
//
// A run that lacks an input records "dropped (environment unavailable: <service>)", a
// failed preflight "fail (preflight: <service>)"; neither is a skip. The Node and OAR
// versions found are logged. Cleanup: a process that outlived its run is reported with
// its command line and ended; the home, the workspace and the bridge script go.
//
// Inputs: DSH_NODE; DSH_OAR_DIR; DSH_SCENARIO_ROUTES and the routes' models; and
// DSH_SCENARIO_OAR1_LAYER, an sdk layer template over {route}, {model}, {node}, {oar}
// and {missing} that mounts subagent.manager, x.oar as oar-codex (runtime codex,
// launchArgs a workspace-write sandbox), oar-claude (runtime claude, launchArgs the
// dontAsk permission mode) and oar-missing (codex with node {missing}), and a
// tool.subagent for each as subagent_codex, subagent_claude and subagent_missing. It
// leaves maxDuration unset and the log at info on standard error.
//
//dsh:scenario DH-E-OAR-1
func TestOARDelegatesToRealAgents(t *testing.T) {
	scenario.Run(t, "DH-E-OAR-1", scenario.Needs{Bin: true, Deadline: 90 * time.Minute}, func(s *scenario.S) {
		node, dir, version := oarInputs(t)
		m5Input(t, svcNode, "DSH_SCENARIO_OAR1_LAYER", "a layer mounting x.oar for codex, claude and a missing Node")
		onRoutes(t, s, func(t *testing.T, r clientRoute, home, ws string) {
			oarScriptsGone(t, home)
			h, root := xcHost(t, s, r, home, ws, "DSH_SCENARIO_OAR1_LAYER", oarVars(node, dir, ws))
			oarCopies(t, h, root, ws, "subagent_codex", "")
			oarCopies(t, h, root, ws, "subagent_claude", version)
			xcAborted(t, h, root, "subagent_codex", xcLong, xcAfter(2*time.Second))
			oarUnavailable(t, h, root, "subagent_missing")
		})
	})
}

// DH-E-XHOOKS-4: delegation to one real installed runtime through OAR starts,
// answers, cancels and leaves no process (areas/x-hooks-mods-terminal.md
// DH-E-XHOOKS-4; DH-D-XHOOKS-7, DH-ADR-23). It extends DH-E-OAR-1 through the
// delegation tool. Authored in Stage 8.4, executed in Stage 11.3 (58.8).
//
// Given what DH-E-OAR-1 needs with one native agent, When the model delegates the copy
// task through subagent_oar, a second delegation is cancelled after two seconds, and a
// third, on a host of its own whose layer gives x.oar a missing Node path, is made,
// Then the first settles completed with the word and the copied file and its record
// says confined by-product; the second settles aborted and no process it started is
// left; and the third fails subagent/unavailable naming Node and the host goes on.
//
// Rows, evidence and cleanup are DH-E-OAR-1's.
//
// Inputs: DSH_NODE; DSH_OAR_DIR; DSH_SCENARIO_ROUTES and the routes' models; and
// DSH_SCENARIO_XHOOKS4_LAYER, an sdk layer template over {route}, {model}, {node} and
// {oar} that mounts subagent.manager, one x.oar with a restricted permission posture
// and a tool.subagent with instance oar and runner oar, maxDuration unset and the log
// at info on standard error.
//
//dsh:scenario DH-E-XHOOKS-4
func TestSubagentOARDelegation(t *testing.T) {
	scenario.Run(t, "DH-E-XHOOKS-4", scenario.Needs{Bin: true, Deadline: 60 * time.Minute}, func(s *scenario.S) {
		node, dir, _ := oarInputs(t)
		const input = "DSH_SCENARIO_XHOOKS4_LAYER"
		m5Input(t, svcNode, input, "a layer mounting x.oar and tool.subagent with runner oar")
		onRoutes(t, s, func(t *testing.T, r clientRoute, home, ws string) {
			oarScriptsGone(t, home)
			h, root := xcHost(t, s, r, home, ws, input, oarVars(node, dir, ws))
			oarCopies(t, h, root, ws, "subagent_oar", "")
			xcAborted(t, h, root, "subagent_oar", xcLong, xcAfter(2*time.Second))

			vars := oarVars(node, dir, ws)
			vars["node"] = vars["missing"]
			second := filepath.Join(home, "missing-node")
			if err := os.MkdirAll(second, 0o755); err != nil {
				t.Fatal(err)
			}
			h, root = xcHost(t, s, r, second, ws, input, vars)
			oarUnavailable(t, h, root, "subagent_oar")
		})
	})
}
