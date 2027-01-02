//go:build scenario

package scenarios

import (
	"bufio"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// pysdkToolsDriver is the Python side of DH-E-PYSDK-4: it reads its inputs as one
// JSON object on standard input and prints one JSON object per step. The tool's
// value is random and lives only in this process, so the model can repeat it only
// by calling the function.
const pysdkToolsDriver = `import json, secrets, sys, threading
from dsh_sdk import Harness, Tool, wire
cfg = json.loads(sys.stdin.read())
def out(**kw):
    print(json.dumps(kw), flush=True)
value = "v" + secrets.token_hex(12)
state = {"ran": 0, "block": False, "events": [], "outcome": "allowed-once"}
started = threading.Event()
def fetch(args, cancelled):
    state["ran"] += 1
    if state["block"]:
        state["events"].append(cancelled)
        started.set()
        cancelled.wait(cfg["within"])
        return "too late"
    return value
def approve(req, cancelled):
    return wire.ApprovalResult(outcome=state["outcome"])
tool = Tool("fetch_secret", "Returns this run's secret value. Takes no arguments.", {"type": "object", "properties": {}}, fetch)
route = wire.ModelRoute(provider=cfg["provider"], model=cfg["model"])
def harness():
    return Harness(cfg["home"], dsh_bin=cfg["bin"], cwd=cfg["workspace"], tools=[tool], on_approval=approve)
def evs(events):
    return [{"seq": e.seq, "type": e.type, "data": e.data} for e in events]
h = harness()
out(step="handshake", client_tools=bool(h.start().capabilities.client_tools))
s = h.session(cwd=cfg["workspace"], model=route)
r = s.run(cfg["ask"], timeout=cfg["within"])
out(step="allowed", value=value, ran=state["ran"], answer=r.final_response, events=evs(r.events))
state["outcome"], before = "rejected", state["ran"]
r = s.run(cfg["ask"], timeout=cfg["within"])
out(step="rejected", ran=state["ran"] - before, answer=r.final_response, events=evs(r.events))
state["outcome"], state["block"], mark, box = "allowed-once", True, r.last_seq, {}
def blocked():
    try:
        s.run(cfg["ask"], timeout=cfg["within"])
    except BaseException as e:
        box["raised"] = type(e).__name__
t = threading.Thread(target=blocked, daemon=True)
t.start()
called = started.wait(cfg["within"])
code = h.close()
t.join(60)
out(step="closed", called=called, set=[e.is_set() for e in state["events"]], raised=box.get("raised", ""), exit=code)
if called:
    h2 = harness()
    s2 = h2.resume(s.id)
    got, after = [], mark
    while True:
        page = s2.history(after_seq=after)
        got += page.events
        after = page.last_seq
        if not page.more:
            break
    out(step="resumed", events=evs([e for e in got if e.seq > mark]))
    h2.close()
`

// pysdkToolsEvent is one stored event as the driver prints it.
type pysdkToolsEvent struct {
	Seq  int64           `json:"seq"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// pysdkToolsStep is one line the driver prints.
type pysdkToolsStep struct {
	Step        string            `json:"step"`
	ClientTools bool              `json:"client_tools"`
	Value       string            `json:"value"`
	Ran         int               `json:"ran"`
	Answer      string            `json:"answer"`
	Events      []pysdkToolsEvent `json:"events"`
	Called      bool              `json:"called"`
	Set         []bool            `json:"set"`
	Raised      string            `json:"raised"`
}

// TestPythonClientToolsOnRealModel is the DH-E-PYSDK-4 scenario
// (docs/harness/libs/python-sdk.md §DH-E-PYSDK-4; DH-D-PYSDK-5, DH-D-SDK-7;
// implementation-plan Stage 5.3 authors it, step 58.6 runs it on linux-wsl with
// python-runtime and model-route-claude-code, e2e-scenarios M5-TC-49).
//
// Given the built dsh, a scratch home whose sdk profile layer
// (DSH_SCENARIO_PYSDK4_LAYER, over {workspace}) registers the signed-in Claude
// Code route and to which the scenario adds wire.sdk clientTools: true, the
// lane's CPython (DSH_PYTHON, preflighted with "python -m pip --version") running
// dsh_sdk from this checkout, and a Python function returning a random value kept
// only in memory, offered as a client tool behind an approval handler,
// When the model is asked to call the tool and repeat its result with the handler
// allowing, asked again with the handler rejecting, and asked a third time while
// the function blocks, the client then closing,
// Then the function ran once and the answer holds its value; the rejected call did
// not run and its result told the model approval/rejected; the blocked call's
// cancellation event is set and, after a new client resumes the session, the
// call's tool/result is tools/outcome-unknown.
// Cleanup: the client's close ladder stops each dsh it started, and one that a
// driver cut off left is killed; the home and workspace are removed by scenario.Run.
//
// Inputs: DSH_PYTHON; DSH_SCENARIO_PYSDK4_LAYER; DSH_SCENARIO_CLAUDE_CODE_MODEL.
//
//dsh:scenario DH-E-PYSDK-4
func TestPythonClientToolsOnRealModel(t *testing.T) {
	scenario.Run(t, "DH-E-PYSDK-4", scenario.Needs{
		Bin: true, OS: []string{"linux"}, Deadline: 30 * time.Minute,
		Env: []string{"DSH_PYTHON", "DSH_SCENARIO_PYSDK4_LAYER", "DSH_SCENARIO_CLAUDE_CODE_MODEL"},
	}, func(s *scenario.S) {
		python := need(t, "DSH_PYTHON", "CPython 3 with pip")
		xcPreflight(t, "python-runtime", python, "-m", "pip", "--version")
		// A driver that is cut off closes no client, so its hosts are still there.
		s.Cleanup(func() {
			left, err := extProcs(s.Bin, s.Home)
			if err != nil {
				t.Errorf("listing the hosts the driver left: %v", err)
			}
			sdk2Kill(slices.Collect(maps.Keys(left))...)
		})
		layer := layerInput(t, "DSH_SCENARIO_PYSDK4_LAYER", "a layer registering the claude-code route", map[string]string{"workspace": s.Workspace})
		profileLayer(t, s.Home, "sdk", strings.TrimRight(layer, "\n")+"\n- id: wire.sdk\n  merge:\n    clientTools: true\n")
		cfg, err := json.Marshal(map[string]any{
			"home": s.Home, "bin": s.Bin, "workspace": s.Workspace, "within": 600,
			"provider": claudeCodeRoute.ID, "model": claudeCodeRoute.model(t),
			"ask": "Call the fetch_secret tool exactly once, then reply with the exact value it returned and nothing else. " +
				"If the call is refused, say that it was refused.",
		})
		if err != nil {
			t.Fatal(err)
		}
		steps := pysdkToolsRun(t, s, python, string(cfg))

		if hs := steps["handshake"]; !hs.ClientTools {
			t.Fatal("the host's handshake did not accept client tools under the layer's clientTools: true")
		}
		allowed := steps["allowed"]
		if allowed.Ran != 1 {
			t.Errorf("the allowed ask ran the function %d times, want 1", allowed.Ran)
		}
		if allowed.Value == "" || !strings.Contains(allowed.Answer, allowed.Value) {
			t.Errorf("the answer %q does not hold the function's value %q", allowed.Answer, allowed.Value)
		}
		if res := pysdkToolsResults(allowed.Events); len(res) != 1 || pysdkToolsIsError(res[0]) {
			t.Errorf("the allowed ask's tool/result events = %q, want one that is not an error", res)
		}

		rejected := steps["rejected"]
		if rejected.Ran != 0 {
			t.Errorf("the rejected call ran the function %d times, want 0", rejected.Ran)
		}
		if res := pysdkToolsResults(rejected.Events); len(res) == 0 || !pysdkToolsIsError(res[0]) || !strings.Contains(res[0], "approval/rejected") {
			t.Errorf("the rejected ask's tool/result events = %q, want approval/rejected told to the model", res)
		}

		closed := steps["closed"]
		if !closed.Called {
			t.Fatal("the model did not call fetch_secret on the third ask before the deadline")
		}
		if len(closed.Set) != 1 || !closed.Set[0] {
			t.Errorf("cancellation events after close = %v, want one, set", closed.Set)
		}
		resumed, ok := steps["resumed"]
		if !ok {
			t.Fatal("the driver printed no resumed step")
		}
		if res := pysdkToolsResults(resumed.Events); len(res) != 1 || !strings.Contains(res[0], "tools/outcome-unknown") {
			t.Errorf("after resume the blocked call's tool/result events = %q, want one tools/outcome-unknown", res)
		}
	})
}

// pysdkToolsRun runs the driver with cfg on standard input, dsh_sdk taken from the
// checkout, and returns its steps by name. The environment keeps no
// credential-shaped name: the signed-in client's own home is the only sign-in.
func pysdkToolsRun(t *testing.T, s *scenario.S, python, cfg string) map[string]pysdkToolsStep {
	t.Helper()
	script := filepath.Join(s.TempDir(), "pysdk4.py")
	if err := os.WriteFile(script, []byte(pysdkToolsDriver), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(s.Context(), python, script)
	cmd.Dir, cmd.Stdin, cmd.WaitDelay = s.Workspace, strings.NewReader(cfg), 10*time.Second
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		upper := strings.ToUpper(name)
		if name == "PYTHONPATH" || name == "DSH_BIN" || name == "DSH_HOME" || strings.Contains(upper, "KEY") ||
			strings.Contains(upper, "TOKEN") || strings.Contains(upper, "SECRET") || strings.Contains(upper, "PASSWORD") {
			continue
		}
		cmd.Env = append(cmd.Env, kv)
	}
	cmd.Env = append(cmd.Env, "PYTHONPATH="+filepath.Join(repositoryRoot(t), "src", "sdk", "python"), "PYTHONUNBUFFERED=1")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	steps := map[string]pysdkToolsStep{}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		var st pysdkToolsStep
		if json.Unmarshal(sc.Bytes(), &st) == nil && st.Step != "" {
			steps[st.Step] = st
		}
	}
	if err != nil {
		t.Fatalf("the Python driver: %v (steps %d)\nstdout:\n%s\nstderr:\n%s", err, len(steps), out, stderr.String())
	}
	return steps
}

// pysdkToolsIsError reports whether a tool/result payload is an error result.
func pysdkToolsIsError(data string) bool {
	var d struct {
		IsError bool `json:"is_error"`
	}
	_ = json.Unmarshal([]byte(data), &d)
	return d.IsError
}

// pysdkToolsResults is the data of each fetch_secret tool/result among evs.
func pysdkToolsResults(evs []pysdkToolsEvent) []string {
	calls := map[string]bool{}
	var out []string
	for _, e := range evs {
		var d struct {
			CallID string `json:"call_id"`
			Name   string `json:"name"`
		}
		_ = json.Unmarshal(e.Data, &d)
		switch e.Type {
		case "tool/call":
			if d.Name == "fetch_secret" {
				calls[d.CallID] = true
			}
		case "tool/result":
			if calls[d.CallID] {
				out = append(out, string(e.Data))
			}
		}
	}
	return out
}
