//go:build scenario

package scenarios

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The DH-E-EXT real-environment scenarios of Stage 7.4 step 39.17
// (docs/harness/areas/extensions.md §9.2). Their plugin is a Python program the
// scenario writes (extPluginPy): EXT-1 asks for a plugin written in Python, and
// EXT-2's fault switches the kit's reference program lacks (stop reading input,
// ignore shutdown) are modes of the same program, read at each message from a
// control file the scenario writes, so a mode changes without a new digest.
// The model is the scripted endpoint (extensions.md's Given: "a model provider
// replayed from a recording"); its layer is a run-time input.

// extWait bounds each wait for the host to reconcile a plugin change.
const extWait = 2 * time.Minute

// extHungBound is the ping bound of step EXT-2 (2): host.PingMisses pings of
// DefaultPingInterval + DefaultPingTimeout, plus the restart budget's MaxDelay.
const extHungBound = 2*(15*time.Second+5*time.Second) + 30*time.Second

// extPluginPy is the plugin program: argv is plugin.py <name> <control file>.
// Tools: probe (EXT-1: the granted nested call, host/appendRecord, a write
// outside the state directory), slow (marks <stateDir>/slow-started, then
// sleeps) and greet. Modes, the control file's text: deaf (stop reading input
// at the next ping), crash (append to <stateDir>/crashes, exit 3 at
// initialized), ignore-shutdown (never answer shutdown nor exit on EOF).
const extPluginPy = `import json, os, sys, time
NAME, CTL = sys.argv[1], sys.argv[2]
state = {"dir": None, "n": 0}
def mode():
    try:
        return open(CTL).read().strip()
    except Exception:
        return ""
def send(o):
    sys.stdout.buffer.write((json.dumps(o) + "\n").encode())
    sys.stdout.flush()
def answer(i, result):
    send({"jsonrpc": "2.0", "id": i, "result": result})
def forever():
    while True:
        time.sleep(3600)
def request(method, params):
    state["n"] += 1
    i = "%s-%d" % (NAME, state["n"])
    send({"jsonrpc": "2.0", "id": i, "method": method, "params": params})
    while True:
        line = sys.stdin.readline()
        if not line:
            sys.exit(0)
        if not line.strip():
            continue
        m = json.loads(line)
        if m.get("id") == i and "method" not in m:
            return m
        handle(m)
def outcome(r):
    if "error" in r:
        return "error " + json.dumps(r["error"])
    return "ok " + json.dumps(r.get("result"))
def probe(args, session):
    out = ["nested: " + outcome(request("host/callTool", {"name": "plugin_manager", "arguments": {"action": "list"}}))]
    out.append("append: " + outcome(request("host/appendRecord", {"session": session, "record": "ext1/probe", "payload": {}})))
    try:
        with open(args.get("outside", ""), "w") as f:
            f.write("outside")
        out.append("outside: written")
    except Exception as e:
        out.append("outside: failed " + str(e))
    return "\n".join(out)
def tool(i, p):
    name, args = p.get("name"), p.get("arguments") or {}
    if name == "probe":
        text = probe(args, p.get("session"))
    elif name == "slow":
        with open(os.path.join(state["dir"], "slow-started"), "w") as f:
            f.write(str(os.getpid()))
        time.sleep(600)
        text = "slow done"
    else:
        text = "greeting from " + NAME
    answer(i, {"content": [{"type": "text", "text": text}], "isError": False})
def handle(m):
    method, i, p = m.get("method"), m.get("id"), m.get("params") or {}
    if method == "initialize":
        state["dir"] = p.get("stateDir")
        answer(i, {"protocolVersion": 1, "name": NAME, "version": "1.0.0"})
    elif method == "initialized":
        if mode() == "crash":
            with open(os.path.join(state["dir"], "crashes"), "a") as f:
                f.write("crash\n")
            sys.exit(3)
    elif method == "ping":
        if mode() == "deaf":
            forever()
        answer(i, {})
    elif method == "tools/list":
        obj = {"type": "object", "properties": {"outside": {"type": "string"}}}
        answer(i, {"tools": [{"name": t, "description": t + " of " + NAME, "inputSchema": obj} for t in ("probe", "slow", "greet")]})
    elif method == "tools/call":
        tool(i, p)
    elif method == "shutdown":
        if mode() == "ignore-shutdown":
            return
        answer(i, {})
    elif i is not None:
        send({"jsonrpc": "2.0", "id": i, "error": {"code": -32601, "message": "unknown method " + str(method)}})
while True:
    line = sys.stdin.readline()
    if not line:
        if mode() == "ignore-shutdown":
            forever()
        sys.exit(0)
    if line.strip():
        handle(json.loads(line))
`

// extPython is the interpreter's command name on this system.
func extPython() string {
	if runtime.GOOS == "windows" {
		return "python"
	}
	return "python3"
}

// extPlugin lays out the Python plugin name in a fresh directory: the program,
// an empty control file outside it and a manifest requesting caps. It returns
// the directory and the control file.
func extPlugin(t *testing.T, s *scenario.S, name string, caps []map[string]any) (dir, ctl string) {
	t.Helper()
	dir = filepath.Join(s.TempDir(), name)
	ctl = filepath.Join(extCtlDir(t, s), name+".mode")
	manifest := map[string]any{"manifest": 1, "name": name, "version": "1.0.0", "protocol": "plugin", "protocolVersions": []int{1},
		"run": map[string]any{"command": extPython(), "args": []string{"plugin.py", name, ctl}}, "capabilities": caps}
	raw, _ := json.Marshal(manifest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for p, body := range map[string][]byte{filepath.Join(dir, "plugin.py"): []byte(extPluginPy), filepath.Join(dir, "dsh-plugin.json"): raw, ctl: nil} {
		if err := os.WriteFile(p, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir, ctl
}

// extCtlDir is a directory for the plugins' control files that a confined
// plugin can read. On Linux a workspace-write sandbox mounts a private /tmp, so
// a file under the scenario's temporary directory is invisible to the plugin;
// there the directory is in the user cache instead.
func extCtlDir(t *testing.T, s *scenario.S) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		return s.TempDir()
	}
	cache, err := os.UserCacheDir()
	if err == nil {
		err = os.MkdirAll(cache, 0o755)
	}
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(cache, "dsh-ext-ctl-")
	if err != nil {
		t.Fatal(err)
	}
	s.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// extMode sets a plugin's mode through its control file.
func extMode(t *testing.T, ctl, mode string) {
	t.Helper()
	if err := os.WriteFile(ctl, []byte(mode), 0o644); err != nil {
		t.Fatal(err)
	}
}

// extProcs lists the processes whose command line holds every needle, by pid.
func extProcs(needles ...string) (map[int]string, error) {
	procs := map[int]string{}
	keep := func(pid int, cmd string) {
		for _, n := range needles {
			if !strings.Contains(cmd, n) {
				return
			}
		}
		procs[pid] = cmd
	}
	if runtime.GOOS == "windows" {
		out, err := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
			`Get-CimInstance Win32_Process | ForEach-Object { "$($_.ProcessId) $($_.CommandLine)" }`).Output()
		if err != nil {
			return nil, err
		}
		for _, l := range strings.Split(string(out), "\n") {
			pid, cmd, _ := strings.Cut(strings.TrimSpace(l), " ")
			if n, err := strconv.Atoi(pid); err == nil && n != os.Getpid() {
				keep(n, cmd)
			}
		}
		return procs, nil
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		if cmd, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline")); err == nil && len(cmd) > 0 {
			keep(pid, string(bytes.ReplaceAll(cmd, []byte{0}, []byte{' '})))
		}
	}
	return procs, nil
}

// extRunning is the pids of a scenario plugin's program: plugin.py with its
// control file (unique to the scenario) on the command line. The interpreter is
// the process matched, not a sandbox wrapper around it.
func extRunning(t *testing.T, ctl string) []int {
	t.Helper()
	procs, err := extProcs("plugin.py", ctl)
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for pid, cmd := range procs {
		if !strings.Contains(cmd, "bwrap") {
			pids = append(pids, pid)
		}
	}
	slices.Sort(pids)
	return pids
}

// extHome finds the file named name under home ("" when there is none).
func extHome(home, name string) string {
	var found string
	_ = filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == name {
			found = p
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// extPlain undoes the JSON string escaping of a tool result's text.
func extPlain(s string) string {
	for strings.Contains(s, `\"`) {
		s = strings.ReplaceAll(s, `\\`, `\`)
		s = strings.ReplaceAll(s, `\"`, `"`)
	}
	return s
}

// extHost is a web host over the scenario's layer with one session on the
// scripted model.
type extHost struct {
	t        *testing.T
	s        *scenario.S
	m        *scriptedModel
	layer    string
	route    string
	model    string
	h        *dshHost
	c        *storageClient
	session  string
	turns    int
	baseline []int
	// env is added to the host's environment (DH-E-CONNECT's proxy).
	env []string
}

// startExt reads the EXT layer inputs and starts the web host with a session.
func startExt(t *testing.T, s *scenario.S) *extHost {
	t.Helper()
	m := startScriptedModel(t)
	layer := writeLayer(t, layerInput(t, "DSH_SCENARIO_EXT_LAYER", "a layer over {endpoint} on the scripted endpoint",
		map[string]string{"endpoint": m.URL, "workspace": s.Workspace}))
	e := &extHost{t: t, s: s, m: m, layer: layer, route: os.Getenv("DSH_SCENARIO_EXT_ROUTE"), model: os.Getenv("DSH_SCENARIO_EXT_MODEL")}
	e.start()
	return e
}

// start launches the host and opens a session on it.
func (e *extHost) start() {
	t := e.t
	t.Helper()
	h := startDshOnTerminal(t, append([]string{"DSH_HOME=" + e.s.Home}, e.env...), e.s.Bin, "--home", e.s.Home, "--layer", e.layer, "web", "--port", "0", "--no-open")
	// The host stops among the scenario's cleanups, before its home (dsh.db)
	// is removed; t's cleanups run only after scenario.Run returned.
	e.s.Cleanup(func() { _ = terminate(t, h); h.await(time.Minute) })
	e.h, e.c = h, storageSignIn(t, t.Context(), storageLaunchLink(t, h, extWait))
	e.session = e.open()
}

// open creates one more session on the running host and returns its id.
func (e *extHost) open() string {
	t := e.t
	t.Helper()
	var ws struct {
		ID string `json:"id"`
	}
	// A host started again on the home (DH-E-EXT-2 (5)) keeps the workspace
	// the first registered; adding its path again is workspace/exists (409).
	var listed []storageWorkspaceView
	if code, body := e.c.call(http.MethodGet, "/workspaces", nil, &listed); code/100 != 2 {
		t.Fatalf("GET /workspaces answered %d: %s", code, body)
	}
	for _, w := range listed {
		if sameDir(w.Path, e.s.Workspace) {
			ws.ID = w.ID
		}
	}
	if ws.ID == "" {
		s19JSON(t, e.c, "/workspaces", url.Values{"path": {e.s.Workspace}}, &ws)
	}
	var created struct {
		Session string `json:"session"`
	}
	e.turns++
	s19JSON(t, e.c, "/sessions", url.Values{"workspace": {ws.ID}, "route": {e.route}, "model": {e.model}, "requestId": {"ext-" + strconv.Itoa(e.h.pid()) + "-" + strconv.Itoa(e.turns)}}, &created)
	return created.Session
}

// sameDir reports whether a and b name one directory (a short and a long
// Windows name included).
func sameDir(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// dsh runs one dsh command on the scenario's home; a non-zero exit fails step.
func (e *extHost) dsh(step string, args ...string) dshRun {
	e.t.Helper()
	r := dshIn(e.t, e.s, 2*time.Minute, []string{"DSH_HOME=" + e.s.Home}, args...)
	if r.code != 0 {
		e.t.Fatalf("(%s) dsh %v exited %d:\n%s%s", step, args, r.code, r.stdout, r.stderr)
	}
	return r
}

// turn runs one scripted turn and returns each call's result text by tool name.
// Plugin tools have unknown effects, so the default policy asks before each
// call (extensions.md): every approval asked during the turn is answered
// allowed-once, as an operator at the session would.
func (e *extHost) turn(calls ...scriptedCall) map[string]string {
	e.t.Helper()
	e.turns++
	answered := map[string]bool{}
	for _, ev := range ofType(storedHistory(e.t, e.s, e.s.Home, e.session), "approval/asked") {
		var a connectAsked
		if json.Unmarshal(ev.Data, &a) == nil {
			answered[a.ID] = true
		}
	}
	answer := func() {
		hist := storedHistory(e.t, e.s, e.s.Home, e.session)
		for _, a := range connectPending(ofType(hist, "approval/asked"), ofType(hist, "approval/decided"), answered) {
			answered[a.ID] = true
			if code, body := e.c.send(http.MethodPost, "/interactions/"+url.PathEscape(a.ID), url.Values{"outcome": {"allowed-once"}}, "application/json"); code/100 != 2 {
				e.t.Errorf("answering approval %s (%s) answered %d: %s", a.ID, a.Tool, code, body)
			}
		}
	}
	out := boot3TurnPolling(e.t, e.c, e.m, "/sessions/"+url.PathEscape(e.session), "ext"+strconv.Itoa(e.turns), answer, calls...)
	for k, v := range out {
		out[k] = extPlain(v)
	}
	return out
}

// offered is the tool names the newest model request declares in its tools
// array (not its history, which still names earlier calls).
func (e *extHost) offered() []string {
	e.m.mu.Lock()
	body := ""
	if len(e.m.bodies) > 0 {
		body = e.m.bodies[len(e.m.bodies)-1]
	}
	e.m.mu.Unlock()
	return extOffered(e.t, body)
}

// extOffered decodes a Messages request's tools array into its tool names.
func extOffered(t *testing.T, body string) []string {
	t.Helper()
	var req struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("the model request does not decode: %v", err)
	}
	names := make([]string, 0, len(req.Tools))
	for _, tl := range req.Tools {
		names = append(names, tl.Name)
	}
	return names
}

// extOffers reports whether names holds one that starts with prefix.
func extOffers(names []string, prefix string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, prefix) })
}

// extNested checks the log holds outer's tool/call with a tool/nested-call of
// inner and its tool/nested-result, both naming that call as their parent.
func extNested(evs []protocol.Event, outer, inner string) error {
	var parents []string
	for _, ev := range ofType(evs, "tool/call") {
		var p struct {
			CallID string `json:"call_id"`
			Name   string `json:"name"`
		}
		if json.Unmarshal(ev.Data, &p) == nil && p.Name == outer {
			parents = append(parents, p.CallID)
		}
	}
	if len(parents) == 0 {
		return fmt.Errorf("the log holds no tool/call of %s", outer)
	}
	nested := map[string]bool{}
	for _, ev := range ofType(evs, "tool/nested-call") {
		var p struct {
			CallID string `json:"call_id"`
			Parent string `json:"parent"`
			Name   string `json:"name"`
		}
		if json.Unmarshal(ev.Data, &p) == nil && p.Name == inner && slices.Contains(parents, p.Parent) {
			nested[p.CallID] = true
		}
	}
	for _, ev := range ofType(evs, "tool/nested-result") {
		var p struct {
			CallID string `json:"call_id"`
			Parent string `json:"parent"`
		}
		if json.Unmarshal(ev.Data, &p) == nil && nested[p.CallID] && slices.Contains(parents, p.Parent) {
			return nil
		}
	}
	return fmt.Errorf("the log holds no tool/nested-call of %s with its tool/nested-result under %s's call %v (nested starts: %d)", inner, outer, parents, len(nested))
}

// listed is the host's plugin_manager list, read by the model in a turn.
func (e *extHost) listed() string {
	e.t.Helper()
	return e.turn(scriptedCall{Name: "plugin_manager", Args: map[string]any{"action": "list"}, Tag: "list"})["plugin_manager"]
}

// add approves dir granting grants. On Windows a plugin denied the network
// first must not start (the backend cannot enforce that); it is then removed and
// added again with --accept-unenforced (extensions.md DH-E-EXT-1 (4)).
func (e *extHost) add(step, id, dir string, running func() bool, grants ...string) string {
	e.t.Helper()
	digest := boot3DigestOf(e.t, e.dsh(step, "plugin", "inspect", dir).stdout)
	args := []string{"plugin", "add", "--profile", "web", "--digest", digest}
	for _, g := range grants {
		args = append(args, "--grant", g)
	}
	if runtime.GOOS == "windows" {
		r := dshIn(e.t, e.s, 2*time.Minute, []string{"DSH_HOME=" + e.s.Home}, append(args, dir)...)
		<-time.After(20 * time.Second)
		if running() {
			e.t.Errorf("(%s) on Windows the plugin started before its unenforced effects were accepted (add exited %d)", step, r.code)
		}
		if r.code == 0 {
			e.dsh(step, "plugin", "remove", "--profile", "web", id)
		}
		args = append(args, "--accept-unenforced")
	}
	e.dsh(step, append(args, dir)...)
	waitUntil(e.t, extWait, "("+step+") the plugin's process", running)
	return digest
}

// extConform runs the plugin program outside the host and drives the protocol's
// required exchange over its standard streams: initialize (version 1 and its
// identity), initialized, tools/list, ping, an unknown method (an error answer),
// shutdown, then end of input (the program exits). No product command runs a
// plugin conformance suite (an open item of DH-S-39), so this is the scenario's
// own check of step (3).
func extConform(t *testing.T, dir, name, ctl string) {
	t.Helper()
	cmd := exec.Command(extPython(), "plugin.py", name, ctl)
	cmd.Dir = dir
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("(3) starting the plugin program: %v", err)
	}
	lines, exited, released := make(chan string, 64), make(chan error, 1), make(chan struct{})
	go func() {
		defer close(released)
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			select {
			case lines <- sc.Text():
			default:
			}
		}
		close(lines)
		exited <- cmd.Wait()
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-released
	})
	state := t.TempDir()
	call := func(id int, method string, params any) map[string]json.RawMessage {
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		if _, err := in.Write(append(raw, '\n')); err != nil {
			t.Fatalf("(3) %s: %v", method, err)
		}
		select {
		case l, ok := <-lines:
			var m map[string]json.RawMessage
			if !ok || json.Unmarshal([]byte(l), &m) != nil || string(m["id"]) != strconv.Itoa(id) {
				t.Fatalf("(3) %s answered %q", method, l)
			}
			return m
		case <-time.After(10 * time.Second):
			t.Fatalf("(3) %s: no answer within 10s", method)
		}
		return nil
	}
	init := call(1, "initialize", map[string]any{"protocolVersions": []int{1}, "plugin": name, "stateDir": state, "trust": "installed"})
	if r := string(init["result"]); !strings.Contains(r, `"protocolVersion": 1`) || !strings.Contains(r, `"name": "`+name+`"`) {
		t.Errorf("(3) initialize answered %s", r)
	}
	note, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "initialized", "params": map[string]any{}})
	_, _ = in.Write(append(note, '\n'))
	if r := string(call(2, "tools/list", map[string]any{})["result"]); !strings.Contains(r, `"probe"`) || !strings.Contains(r, `"inputSchema"`) {
		t.Errorf("(3) tools/list answered %s", r)
	}
	if r := call(3, "ping", map[string]any{}); string(r["result"]) != "{}" {
		t.Errorf("(3) ping answered %v", r)
	}
	if r := call(4, "dsh/no-such-method", map[string]any{}); r["error"] == nil {
		t.Errorf("(3) an unknown method was not answered with an error: %v", r)
	}
	if r := call(5, "shutdown", map[string]any{}); string(r["result"]) != "{}" {
		t.Errorf("(3) shutdown answered %v", r)
	}
	_ = in.Close()
	select {
	case err := <-exited:
		if err != nil {
			t.Errorf("(3) the program exited with %v after end of input", err)
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Error("(3) the program did not exit within 10s of end of input")
	}
}

// TestPluginFromLocalDirectory is the DH-E-EXT-1 scenario
// (docs/harness/areas/extensions.md §9.2; DH-D-EXT-1..5; implementation-plan
// Stage 7.4 step 39.17).
//
// Given the built dsh, a fresh home, a Python plugin directory requesting
// tools.offer, tools.call for plugin_manager and session.records.write, and
// the web profile on the scripted model,
// When (1) inspect; (2) add granting all but session.records.write; (3) run
// the protocol exchange against the program; (4) the model calls probe; (5)
// revoke tools.call; (6) disable,
// Then (1) the report names identity, digest, command, the three requests and
// the backend, and no process ran; (3) the exchange conforms; (4) the nested
// call ran and is logged, the append is plugin/capability-denied, the outside
// write failed, and the host reports the plugin's confinement (on Windows the
// start is refused until the unenforced effects are accepted); (5) the plugin
// restarts and the nested call is denied; (6) the next request offers no probe
// and no process of the plugin remains.
//
// Inputs: DSH_SCENARIO_EXT_LAYER, a layer template ({endpoint}, {workspace})
// registering DSH_SCENARIO_EXT_ROUTE on the scripted endpoint with a
// scenario-local key, model DSH_SCENARIO_EXT_MODEL, and letting the session's
// tool calls (plugin tools included) run without asking.
//
//dsh:scenario DH-E-EXT-1
func TestPluginFromLocalDirectory(t *testing.T) {
	scenario.Run(t, "DH-E-EXT-1", scenario.Needs{
		Bin: true, OS: []string{"linux", "darwin", "windows"}, Deadline: 30 * time.Minute, Programs: []string{extPython()},
		Env: []string{"DSH_SCENARIO_EXT_LAYER", "DSH_SCENARIO_EXT_ROUTE", "DSH_SCENARIO_EXT_MODEL"},
	}, func(s *scenario.S) {
		dir, ctl := extPlugin(t, s, "ext1", []map[string]any{
			{"name": "tools.offer", "reason": "offers probe"},
			{"name": "tools.call", "parameters": map[string]any{"tools": []string{"plugin_manager"}}, "reason": "probe lists the plugins"},
			{"name": "session.records.write", "reason": "probe appends a record"}})
		e := startExt(t, s)
		running := func() bool { return len(extRunning(t, ctl)) > 0 }

		// (1) Inspect.
		r := e.dsh("1", "plugin", "inspect", dir)
		for _, want := range []string{"ext1 1.0.0 (plugin)", "digest sha256:", extPython(), "plugin.py",
			"requests tools.offer", "requests tools.call", "requests session.records.write", "backend"} {
			if !strings.Contains(r.stdout, want) {
				t.Errorf("(1) the report lacks %q:\n%s", want, r.stdout)
			}
		}
		if running() {
			t.Error("(1) inspect ran the plugin")
		}

		// (2) Approve all but session.records.write.
		e.add("2", "plugins:ext1", dir, running, "tools.offer", "tools.call")

		// (3) The protocol exchange.
		extConform(t, dir, "ext1", ctl)

		// (4) The model calls probe.
		outside := filepath.Join(s.TempDir(), "outside.txt")
		probe := scriptedCall{Name: "plugin__ext1__probe", Args: map[string]any{"outside": outside}, Tag: "probe"}
		got := e.turn(probe)["plugin__ext1__probe"]
		if !strings.Contains(got, "nested: ok") || !strings.Contains(got, `"plugins"`) {
			t.Errorf("(4) the granted nested call did not answer: %s", got)
		}
		if !regexp.MustCompile(`append: error .*plugin/capability-denied`).MatchString(got) {
			t.Errorf("(4) host/appendRecord was not plugin/capability-denied: %s", got)
		}
		if _, err := os.Stat(outside); err == nil || !strings.Contains(got, "outside: failed") {
			t.Errorf("(4) the write outside the state directory was not refused (stat: %v): %s", err, got)
		}
		if err := extNested(storedHistory(t, s, s.Home, e.session), "plugin__ext1__probe", "plugin_manager"); err != nil {
			t.Errorf("(4) %v", err)
		}
		if l := e.listed(); !strings.Contains(l, `"confinement"`) {
			t.Errorf("(4) the host reports no confinement for the plugin: %s", l)
		}

		// (5) Revoke tools.call: a restart, then the nested call is denied.
		before := extRunning(t, ctl)
		e.dsh("5", "plugin", "revoke", "--profile", "web", "--grant", "tools.call", "plugins:ext1")
		waitUntil(t, extWait, "(5) the plugin's restart", func() bool {
			now := extRunning(t, ctl)
			return len(now) > 0 && !slices.ContainsFunc(now, func(p int) bool { return slices.Contains(before, p) })
		})
		if got := e.turn(probe)["plugin__ext1__probe"]; !regexp.MustCompile(`nested: error .*plugin/capability-denied`).MatchString(got) {
			t.Errorf("(5) after the revoke the nested call answered: %s", got)
		}

		// (6) Disable: no probe offered, no process.
		e.dsh("6", "plugin", "disable", "--profile", "web", "plugins:ext1")
		waitUntil(t, extWait, "(6) no plugin process", func() bool { return !running() })
		e.listed()
		if slices.Contains(e.offered(), "plugin__ext1__probe") {
			t.Error("(6) the next request still offers plugin__ext1__probe")
		}
		e.dsh("cleanup", "plugin", "remove", "--purge", "--profile", "web", "plugins:ext1")
	})
}

// TestPluginFaultsSpareHost is the DH-E-EXT-2 scenario (extensions.md §9.2;
// DH-D-EXT-4; implementation-plan Stage 7.4 step 39.17).
//
// Given the built dsh, two installed plugins (ext2a, ext2b) of the scenario's
// Python program with its fault modes, and a session on the scripted model,
// When (1) ext2a's process is killed from the operating system during its slow
// call; (2) ext2a stops reading its input; (3) ext2a exits at every start (after
// an operator restart, which refreshes the budget); (4) the host stops while
// ext2b ignores shutdown; (5) the host, started again, is killed outright,
// Then (1) the call ends plugin/connection-closed (the outcome unknown), the turn
// continues, ext2b answers and ext2a restarts; (2) ext2a is declared hung within
// the ping bound and restarted; (3) after one start and ten restarts it is closed
// and its tools are gone as a set; (4) the host exits within a minute and no
// plugin process remains; (5) no plugin process remains.
//
// Inputs: as DH-E-EXT-1.
//
//dsh:scenario DH-E-EXT-2
func TestPluginFaultsSpareHost(t *testing.T) {
	scenario.Run(t, "DH-E-EXT-2", scenario.Needs{
		Bin: true, OS: []string{"linux", "darwin", "windows"}, Deadline: 45 * time.Minute, Programs: []string{extPython()},
		Env: []string{"DSH_SCENARIO_EXT_LAYER", "DSH_SCENARIO_EXT_ROUTE", "DSH_SCENARIO_EXT_MODEL"},
	}, func(s *scenario.S) {
		offer := []map[string]any{{"name": "tools.offer", "reason": "offers its tools"}}
		dirA, ctlA := extPlugin(t, s, "ext2a", offer)
		dirB, ctlB := extPlugin(t, s, "ext2b", offer)
		e := startExt(t, s)
		runA := func() bool { return len(extRunning(t, ctlA)) > 0 }
		runB := func() bool { return len(extRunning(t, ctlB)) > 0 }
		e.add("given", "plugins:ext2a", dirA, runA, "tools.offer")
		e.add("given", "plugins:ext2b", dirB, runB, "tools.offer")
		replaced := func(step string, before []int, within time.Duration) {
			waitUntil(t, within, "("+step+") a new ext2a process", func() bool {
				now := extRunning(t, ctlA)
				return len(now) > 0 && !slices.ContainsFunc(now, func(p int) bool { return slices.Contains(before, p) })
			})
		}

		// (1) Kill ext2a during its slow call; the turn goes on to ext2b.
		first := extRunning(t, ctlA)
		killed, released := make(chan error, 1), make(chan struct{})
		t.Cleanup(func() { <-released })
		go func() {
			defer close(released)
			deadline := time.Now().Add(extWait)
			for extHome(s.Home, "slow-started") == "" {
				if time.Now().After(deadline) {
					killed <- os.ErrNotExist
					return
				}
				<-time.After(200 * time.Millisecond)
			}
			for _, pid := range first {
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
			killed <- nil
		}()
		res := e.turn(scriptedCall{Name: "plugin__ext2a__slow", Args: map[string]any{}, Tag: "slow"},
			scriptedCall{Name: "plugin__ext2b__greet", Args: map[string]any{}, Tag: "greet"})
		if err := <-killed; err != nil {
			t.Fatalf("(1) the slow call never started: %v", err)
		}
		if !strings.Contains(res["plugin__ext2a__slow"], "plugin/connection-closed") {
			t.Errorf("(1) the killed call answered %q, want plugin/connection-closed", res["plugin__ext2a__slow"])
		}
		if !strings.Contains(res["plugin__ext2b__greet"], "greeting from ext2b") {
			t.Errorf("(1) ext2b answered %q", res["plugin__ext2b__greet"])
		}
		replaced("1", first, extWait)

		// (2) Stop reading input: hung within the ping bound, then restarted.
		second := extRunning(t, ctlA)
		extMode(t, ctlA, "deaf")
		start := time.Now()
		replaced("2", second, extHungBound)
		extMode(t, ctlA, "")
		t.Logf("(2) ext2a was replaced %s after it stopped reading", time.Since(start).Round(time.Second))

		// (3) Exit at every start: closed after the budget, its tools removed.
		extMode(t, ctlA, "crash")
		e.dsh("3", "plugin", "restart", "--profile", "web", "plugins:ext2a")
		waitUntil(t, 10*time.Minute, "(3) ext2a closed", func() bool {
			return regexp.MustCompile(`"id":"ext2a"[^}]*"state":"closed"`).MatchString(e.listed())
		})
		if f := extHome(s.Home, "crashes"); f == "" {
			t.Error("(3) ext2a recorded no crash")
		} else if b, _ := os.ReadFile(f); strings.Count(string(b), "crash") != 11 {
			t.Errorf("(3) ext2a started %d times in crash mode, want 11 (one start and ten restarts)", strings.Count(string(b), "crash"))
		}
		if tools := e.offered(); extOffers(tools, "plugin__ext2a__") || !slices.Contains(tools, "plugin__ext2b__greet") {
			t.Error("(3) the closed plugin's tools are not removed as a set (or ext2b's went too)")
		}
		extMode(t, ctlA, "")

		// (4) Stop the host while ext2b ignores shutdown.
		extMode(t, ctlB, "ignore-shutdown")
		if err := terminate(t, e.h); err != nil || !e.h.await(time.Minute) {
			t.Errorf("(4) the host did not exit within a minute: %v", err)
		}
		waitUntil(t, time.Minute, "(4) no plugin process", func() bool { return !runA() && !runB() })
		extMode(t, ctlB, "")

		// (5) Start the host again and kill it outright.
		e.start()
		waitUntil(t, extWait, "(5) ext2b's process", runB)
		if runtime.GOOS == "linux" || runtime.GOOS == "windows" {
			pid := e.h.pid()
			// On Linux e.h is the scenario's pty host; dsh leads a session of
			// its own under it and outlives the pty host's kill, so the process
			// killed is dsh's, the one its status names.
			if runtime.GOOS == "linux" {
				m := regexp.MustCompile(`\tprocess (\d+)\t`).FindStringSubmatch(e.dsh("5", "status").stdout)
				if m == nil {
					t.Fatal("(5) dsh status names no host process")
				}
				pid, _ = strconv.Atoi(m[1])
			}
			if p, err := os.FindProcess(pid); err == nil {
				_ = p.Kill()
			}
			e.h.await(time.Minute)
			waitUntil(t, time.Minute, "(5) no plugin process after the host was killed", func() bool { return !runA() && !runB() })
		}
	})
}

// TestMCPPluginDirectory is the DH-E-EXT-4 scenario (extensions.md §9.2;
// DH-D-EXT-6; implementation-plan Stage 7.4 step 39.17).
//
// Given the built dsh, an operator-installed stdio MCP server and a plugin
// directory with a protocol mcp manifest for it,
// When it is approved with tools.offer only, one tool is called, the server is
// made to attempt a network connection, and the entry is disabled,
// Then the tool is offered as mcp__ext4mcp__<raw> and answers; the connection
// fails where the backend governs the network (Linux, macOS); after disabling
// the next request offers none of its tools and no process of it remains.
//
// Inputs: as DH-E-EXT-1, and DSH_SCENARIO_EXT4_MCP, JSON
// {"command","args","tool","arguments","netTool","netArguments","netFails"}:
// the server's command (looked up on PATH) and arguments, one tool to call and
// its arguments, the tool and arguments that make the server connect out, and a
// regular expression its answer matches when the connection fails. The command
// line must be unique to the server (no other process holds it).
//
//dsh:scenario DH-E-EXT-4
func TestMCPPluginDirectory(t *testing.T) {
	scenario.Run(t, "DH-E-EXT-4", scenario.Needs{
		Bin: true, OS: []string{"linux", "darwin", "windows"}, Deadline: 20 * time.Minute,
		Env: []string{"DSH_SCENARIO_EXT_LAYER", "DSH_SCENARIO_EXT_ROUTE", "DSH_SCENARIO_EXT_MODEL", "DSH_SCENARIO_EXT4_MCP"},
	}, func(s *scenario.S) {
		var in struct {
			Command      string         `json:"command"`
			Args         []string       `json:"args"`
			Tool         string         `json:"tool"`
			Arguments    map[string]any `json:"arguments"`
			NetTool      string         `json:"netTool"`
			NetArguments map[string]any `json:"netArguments"`
			NetFails     string         `json:"netFails"`
		}
		if err := json.Unmarshal([]byte(os.Getenv("DSH_SCENARIO_EXT4_MCP")), &in); err != nil || in.Command == "" || in.Tool == "" || in.NetTool == "" || strings.TrimSpace(in.NetFails) == "" {
			t.Fatalf("DSH_SCENARIO_EXT4_MCP is not {command, args, tool, arguments, netTool, netArguments, netFails}: %v", err)
		}
		fails, err := regexp.Compile(in.NetFails)
		if err != nil || fails.MatchString("") {
			t.Fatalf("DSH_SCENARIO_EXT4_MCP netFails must be a valid expression that does not match an empty answer: %v", err)
		}
		dir := filepath.Join(s.TempDir(), "ext4mcp")
		raw, _ := json.Marshal(map[string]any{"manifest": 1, "name": "ext4mcp", "version": "1.0.0", "protocol": "mcp", "protocolVersions": []int{1},
			"run": map[string]any{"command": in.Command, "args": in.Args}, "capabilities": []map[string]any{{"name": "tools.offer", "reason": "offers the server's tools"}}})
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "dsh-plugin.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		needle := strings.Join(append([]string{filepath.Base(in.Command)}, in.Args...), " ")
		before, err := extProcs(needle)
		if err != nil {
			t.Fatal(err)
		}
		servers := func() bool {
			now, err := extProcs(needle)
			if err != nil {
				t.Fatal(err)
			}
			for pid, cmd := range now {
				if _, ok := before[pid]; !ok && !strings.Contains(cmd, "bwrap") {
					return true
				}
			}
			return false
		}
		e := startExt(t, s)
		e.add("approve", "plugins:ext4mcp", dir, servers, "tools.offer")

		name := "mcp__ext4mcp__" + in.Tool
		e.m.mu.Lock()
		seen := len(e.m.bodies)
		e.m.mu.Unlock()
		res := e.turn(scriptedCall{Name: name, Args: in.Arguments, Tag: "call"},
			scriptedCall{Name: "mcp__ext4mcp__" + in.NetTool, Args: in.NetArguments, Tag: "net"})
		e.m.mu.Lock()
		offeredAt := e.m.bodies[seen]
		e.m.mu.Unlock()
		if !slices.Contains(extOffered(t, offeredAt), name) {
			t.Errorf("the request does not offer %s", name)
		}
		if got := res[name]; got == "" || strings.Contains(got, `"is_error":true`) {
			t.Errorf("%s answered %q", name, got)
		}
		net, ok := res["mcp__ext4mcp__"+in.NetTool]
		if !ok || net == "" {
			t.Errorf("the network call left no result")
		}
		if runtime.GOOS == "windows" {
			t.Logf("the network is not governed on Windows; the connection answered %q", net)
		} else if !fails.MatchString(net) {
			t.Errorf("the server's connection did not fail under tools.offer only: %q", net)
		}

		e.dsh("disable", "plugin", "disable", "--profile", "web", "plugins:ext4mcp")
		waitUntil(t, extWait, "no server process", func() bool { return !servers() })
		e.listed()
		if extOffers(e.offered(), "mcp__ext4mcp__") {
			t.Error("after disabling the request still offers the server's tools")
		}
		e.dsh("cleanup", "plugin", "remove", "--purge", "--profile", "web", "plugins:ext4mcp")
	})
}
