//go:build scenario

package scenarios

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// The ACP scenarios of Stage 7.4 step 39.19 (E7): DH-E-SDK-3
// (docs/harness/areas/sdk-acp-typert.md §9.2) drives `dsh acp` with a client
// written here, and DH-E-ACPSDK-1 (docs/harness/libs/agentclientprotocol-sdk.md)
// with the operator's independent client through a recording tap. ACP is
// newline-delimited JSON-RPC 2.0, so the client role is src/sdk/jsonrpc: the
// scenario import rule keeps acpwire and the ACP SDK out of this package.

const (
	// acpWithin bounds one ACP request on a real model.
	acpWithin = 10 * time.Minute
	// acpGone bounds the exit of the host and its tree after a close or a kill.
	acpGone = 30 * time.Second
	// acpTapEnv makes this test binary the tap: its value is the JSON argv of
	// the agent it relays to; acpTapLogEnv names the frame log and acpTapPidEnv
	// the file the agent's pid is written to.
	acpTapEnv    = "DSH_SCENARIO_ACP_TAP"
	acpTapLogEnv = "DSH_SCENARIO_ACP_TAP_LOG"
	acpTapPidEnv = "DSH_SCENARIO_ACP_TAP_PID"
)

func init() {
	if os.Getenv(acpTapEnv) != "" {
		helperRole = acpTap
	}
}

// acpTap relays its standard input to the agent and the agent's standard output
// back, appending every line to the log: "> " for a client frame, "< " for an
// agent line, which must be a protocol frame. The agent's standard error passes
// through. The tap ends when the agent does; the end of its input closes the
// agent's.
func acpTap() int {
	var argv []string
	if err := json.Unmarshal([]byte(os.Getenv(acpTapEnv)), &argv); err != nil || len(argv) == 0 {
		return 2
	}
	log, err := os.OpenFile(os.Getenv(acpTapLogEnv), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 2
	}
	defer log.Close()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return 2
	}
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return 2
	}
	_ = os.WriteFile(os.Getenv(acpTapPidEnv), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
	var mu sync.Mutex
	record := func(dir string, line []byte) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = log.Write(append(append([]byte(dir), line...), '\n'))
	}
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(nil, jsonrpc.DefaultMaxLineBytes)
		for sc.Scan() {
			record("> ", sc.Bytes())
			if _, err := in.Write(append(sc.Bytes(), '\n')); err != nil {
				break
			}
		}
		_ = in.Close()
	}()
	sc := bufio.NewScanner(out)
	sc.Buffer(nil, jsonrpc.DefaultMaxLineBytes)
	for sc.Scan() {
		record("< ", sc.Bytes())
		_, _ = os.Stdout.Write(append(sc.Bytes(), '\n'))
	}
	_ = cmd.Wait()
	return cmd.ProcessState.ExitCode()
}

// acpTree is every descendant of root running now, by the platform's process
// table (Win32_Process on Windows, ps elsewhere).
func acpTree(root int) ([]int, error) {
	parent := map[int]int{}
	var out []byte
	var err error
	if runtime.GOOS == "windows" {
		out, err = exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
			`Get-CimInstance Win32_Process | ForEach-Object { "$($_.ProcessId) $($_.ParentProcessId)" }`).Output()
	} else {
		out, err = exec.Command("ps", "-A", "-o", "pid=,ppid=").Output()
	}
	if err != nil {
		return nil, err
	}
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			pid, e1 := strconv.Atoi(f[0])
			ppid, e2 := strconv.Atoi(f[1])
			if e1 == nil && e2 == nil && pid != ppid {
				parent[pid] = ppid
			}
		}
	}
	var tree []int
	for frontier := []int{root}; len(frontier) > 0; frontier = frontier[1:] {
		for pid, ppid := range parent {
			if ppid == frontier[0] && !slices.Contains(tree, pid) {
				tree = append(tree, pid)
				frontier = append(frontier, pid)
			}
		}
	}
	slices.Sort(tree)
	return tree, nil
}

// acpUpdate is one session/update the client received.
type acpUpdate struct {
	Session string
	Kind    string
	Raw     string
}

// acpClient is the client role of DH-E-SDK-3 over one running `dsh acp`.
type acpClient struct {
	t    *testing.T
	sess *launcher.Session

	mu      sync.Mutex
	updates []acpUpdate
	asked   []string
}

// startACP launches `dsh --home home --layer layer acp` in the workspace with
// env, initializes the connection and answers every permission request with
// its allow_once option.
func startACP(t *testing.T, s *scenario.S, layer string, env []string) *acpClient {
	t.Helper()
	c := &acpClient{t: t}
	p := s.Program(env, "--home", s.Home, "--layer", layer, "acp")
	p.RPC = jsonrpc.Options{
		Methods:  map[string]jsonrpc.Handler{"session/request_permission": c.permit},
		OnNotify: c.notify,
	}
	c.sess = scenario.Start(t, p)
	var init struct {
		ProtocolVersion int `json:"protocolVersion"`
	}
	c.call("initialize", map[string]any{"protocolVersion": 1,
		"clientCapabilities": map[string]any{"fs": map[string]any{"readTextFile": false, "writeTextFile": false}, "terminal": false}}, &init)
	if init.ProtocolVersion != 1 {
		t.Fatalf("initialize answered protocol %d, want 1", init.ProtocolVersion)
	}
	return c
}

func (c *acpClient) permit(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Options []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	c.mu.Lock()
	c.asked = append(c.asked, string(raw))
	c.mu.Unlock()
	if err := json.Unmarshal(raw, &p); err == nil {
		for _, o := range p.Options {
			if o.Kind == "allow_once" {
				return map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": o.OptionID}}, nil
			}
		}
	}
	return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, nil
}

func (c *acpClient) notify(method string, raw json.RawMessage) {
	if method != "session/update" {
		return
	}
	var n struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			Kind string `json:"sessionUpdate"`
		} `json:"update"`
	}
	_ = json.Unmarshal(raw, &n)
	c.mu.Lock()
	c.updates = append(c.updates, acpUpdate{Session: n.SessionID, Kind: n.Update.Kind, Raw: string(raw)})
	c.mu.Unlock()
}

// call sends one request; an error answer fails the scenario with the host's
// standard error.
func (c *acpClient) call(method string, params, result any) {
	c.t.Helper()
	if err := c.try(method, params, result); err != nil {
		c.t.Fatalf("%s: %v\nstderr:\n%s", method, err, c.sess.Stderr.String())
	}
}

// try sends one request and returns the error answer.
func (c *acpClient) try(method string, params, result any) error {
	ctx, cancel := context.WithTimeout(c.t.Context(), acpWithin)
	defer cancel()
	return c.sess.Client.Call(ctx, method, params, result)
}

// seen is the updates of session sid received so far, and how many were asked.
func (c *acpClient) seen(sid string) (ups []acpUpdate, asked int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, u := range c.updates {
		if u.Session == sid {
			ups = append(ups, u)
		}
	}
	return ups, len(c.asked)
}

// prompt sends one text prompt and returns its stop reason and the session's
// update count when the answer arrived (frames are settled in arrival order).
func (c *acpClient) prompt(sid, text string) (string, int, error) {
	var r struct {
		StopReason string `json:"stopReason"`
	}
	err := c.try("session/prompt", map[string]any{"sessionId": sid, "prompt": []map[string]any{{"type": "text", "text": text}}}, &r)
	ups, _ := c.seen(sid)
	return r.StopReason, len(ups), err
}

// stop ends the host politely and waits for its tree.
func (c *acpClient) stop() {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*launcher.Grace)
	defer cancel()
	if err := c.sess.Process.StopTree(ctx, launcher.Grace); err != nil {
		c.t.Errorf("the host's tree outlives its stop: %v", err)
	}
}

// acpServer is a stdio MCP server of session/new.
type acpServer struct {
	Name    string   `json:"name"`
	Command string   `json:"command"`
	Args    []string `json:"args"`
	Env     []string `json:"env"`
}

func (m acpServer) wire() map[string]any {
	env := []map[string]string{}
	for _, e := range m.Env {
		k, v, _ := strings.Cut(e, "=")
		env = append(env, map[string]string{"name": k, "value": v})
	}
	return map[string]any{"name": m.Name, "command": m.Command, "args": append([]string{}, m.Args...), "env": env}
}

// acpWrite is the prompt asking for path to hold content through the shell.
func acpWrite(path, content string) string {
	return "Use your shell tool to run one command that writes exactly the text " + content +
		" (no newline needed) into the file " + path + ". Do not use any other tool. Reply done when it ran."
}

// acpHolds reports whether path holds content, ignoring surrounding space.
func acpHolds(path, content string) bool {
	data, err := os.ReadFile(path)
	return err == nil && strings.TrimSpace(strings.TrimPrefix(string(data), "\ufeff")) == content
}

// acpMarker is a token unique to this run.
func acpMarker(prefix string) string {
	return prefix + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
}

// acpSleep is the prompt starting a long shell command marked with marker.
func acpSleep(marker string) string {
	cmd := "sleep 300; echo " + marker
	if runtime.GOOS == "windows" {
		cmd = "Start-Sleep -Seconds 300; echo " + marker
	}
	return "Use your shell tool to run exactly this command and wait for it: " + cmd
}

// acpLayer is the operator's layer for the ACP and Python scenarios over the
// scenario's workspace.
func acpLayer(t *testing.T, s *scenario.S, input string) string {
	t.Helper()
	return writeLayer(t, layerInput(t, input, "a layer keying a real route from DSH_OWNER_RUNTIME_KEY as the default model, over {workspace}",
		map[string]string{"workspace": s.Workspace, "home": s.Home}))
}

// acpOwnerKey is the owner's run-time key, passed to the host by name (the
// launcher scrubs credential names from the inherited environment).
func acpOwnerKey(t *testing.T) []string {
	t.Helper()
	return []string{"DSH_OWNER_RUNTIME_KEY=" + need(t, "DSH_OWNER_RUNTIME_KEY", "the owner's run-time key, typed in the tester's shell (D-3)")}
}

// acpDir is a fresh directory outside the workspace.
func acpDir(t *testing.T, s *scenario.S, name string) string {
	t.Helper()
	dir := filepath.Join(s.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// acpPrompted is the answer of a prompt sent from another goroutine.
type acpPrompted struct {
	stop    string
	updates int
	err     error
}

// acpListed is every session id session/list answers for cwd, following
// nextCursor.
func (c *acpClient) acpListed(cwd string) []string {
	c.t.Helper()
	var ids []string
	cursor := ""
	for range 64 {
		params := map[string]any{"cwd": cwd}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var page struct {
			Sessions []struct {
				SessionID string `json:"sessionId"`
			} `json:"sessions"`
			NextCursor string `json:"nextCursor"`
		}
		c.call("session/list", params, &page)
		for _, s := range page.Sessions {
			ids = append(ids, s.SessionID)
		}
		if cursor = page.NextCursor; cursor == "" {
			return ids
		}
	}
	c.t.Fatalf("session/list did not end within 64 pages")
	return nil
}

// acpToolDone reports whether ups hold a tool_call naming tool and a
// tool_call_update of the same call completed with content or raw output.
func acpToolDone(ups []acpUpdate, tool string) bool {
	calls := map[string]bool{}
	for _, u := range ups {
		var n struct {
			Update struct {
				Kind      string          `json:"sessionUpdate"`
				ID        string          `json:"toolCallId"`
				Status    string          `json:"status"`
				Content   json.RawMessage `json:"content"`
				RawOutput json.RawMessage `json:"rawOutput"`
			} `json:"update"`
		}
		if json.Unmarshal([]byte(u.Raw), &n) != nil || n.Update.ID == "" {
			continue
		}
		if n.Update.Kind == "tool_call" && strings.Contains(u.Raw, tool) {
			calls[n.Update.ID] = true
		}
		if calls[n.Update.ID] && n.Update.Status == "completed" && (len(n.Update.Content) > 2 || len(n.Update.RawOutput) > 2) {
			return true
		}
	}
	return false
}

// TestACPClientMCPAndExtraDirectoryThenResume is the DH-E-SDK-3 scenario.
//
// Given the built dsh with the acp profile and the platform's sandbox, a real
// model, an operator-installed stdio MCP server offering one tool, the
// workspace and a second directory outside it, and the ACP client role
// written here (newline-delimited JSON-RPC; acpwire's client cannot be
// imported by a scenario),
// When the client creates a session with the server and the second directory,
// prompts for a shell write into the second directory and allows the
// permission request, prompts for the MCP tool, cancels a third prompt,
// closes, reconnects to a new host, lists, resumes without the directory and
// prompts for the same write,
// Then the first write landed; the tool's result is in an update; the
// cancelled prompt answered cancelled after its updates; the session is
// listed; after the resume the write is refused; no server process remains
// after the close.
// Cleanup: both directories and the home go with the test.
//
// Inputs: DSH_OWNER_RUNTIME_KEY; DSH_SCENARIO_ACP_LAYER (over {workspace});
// DSH_SCENARIO_SDK3, JSON {server {name, command (absolute), args, env
// (NAME=value)}, tool, arguments, needle (a command-line fragment of the
// server's process)}.
//
//dsh:scenario DH-E-SDK-3
func TestACPClientMCPAndExtraDirectoryThenResume(t *testing.T) {
	scenario.Run(t, "DH-E-SDK-3", scenario.Needs{
		Bin: true, OS: []string{"linux", "darwin", "windows"}, Deadline: 40 * time.Minute,
		Env: []string{"DSH_OWNER_RUNTIME_KEY", "DSH_SCENARIO_ACP_LAYER", "DSH_SCENARIO_SDK3"},
	}, func(s *scenario.S) {
		var in struct {
			Server    acpServer
			Tool      string
			Arguments map[string]any
			Needle    string
		}
		connectInput(t, "DSH_SCENARIO_SDK3", &in, func() bool {
			return in.Server.Name != "" && filepath.IsAbs(in.Server.Command) && in.Tool != "" && strings.TrimSpace(in.Needle) != ""
		})
		env, layer, extra := acpOwnerKey(t), acpLayer(t, s, "DSH_SCENARIO_ACP_LAYER"), acpDir(t, s, "extra")
		before, err := extProcs(in.Needle)
		if err != nil {
			t.Fatal(err)
		}
		servers := func() []int {
			now, err := extProcs(in.Needle)
			if err != nil {
				t.Fatal(err)
			}
			var pids []int
			for pid := range now {
				if _, old := before[pid]; !old {
					pids = append(pids, pid)
				}
			}
			return pids
		}

		c := startACP(t, s, layer, env)
		var created struct {
			SessionID string `json:"sessionId"`
		}
		c.call("session/new", map[string]any{"cwd": s.Workspace, "mcpServers": []any{in.Server.wire()}, "additionalDirectories": []string{extra}}, &created)
		sid := created.SessionID

		// (1) A shell write into the second directory, allowed once.
		first, want := filepath.Join(extra, "sdk3-first.txt"), acpMarker("sdk3")
		stop, _, err := c.prompt(sid, acpWrite(first, want))
		if _, asked := c.seen(sid); err != nil || stop != "end_turn" || asked == 0 || !acpHolds(first, want) {
			t.Errorf("the write into the second directory: stop %q, err %v, %d permission requests, file holds %q", stop, err, asked, want)
		}

		// (2) The MCP tool's result arrives in an update.
		args, _ := json.Marshal(in.Arguments)
		if stop, _, err = c.prompt(sid, "Call the tool "+in.Tool+" of the MCP server "+in.Server.Name+" once with the arguments "+string(args)+" and report its result."); err != nil || stop != "end_turn" {
			t.Errorf("the MCP prompt answered %q, %v", stop, err)
		}
		ups, _ := c.seen(sid)
		if !acpToolDone(ups, in.Tool) {
			t.Errorf("no completed tool_call_update of %s carries its result", in.Tool)
		}

		// (3) A third prompt cancelled after its updates.
		n0 := len(ups)
		got, done := make(chan acpPrompted, 1), make(chan struct{})
		t.Cleanup(func() { <-done })
		go func() {
			defer close(done)
			stop, n, err := c.prompt(sid, acpSleep(acpMarker("sdk3-sleep")))
			got <- acpPrompted{stop, n, err}
		}()
		waitUntil(t, 5*time.Minute, "a tool call of the third prompt", func() bool {
			ups, _ := c.seen(sid)
			return slices.ContainsFunc(ups[n0:], func(u acpUpdate) bool { return u.Kind == "tool_call" })
		})
		if err := c.sess.Client.Notify("session/cancel", map[string]any{"sessionId": sid}); err != nil {
			t.Fatalf("session/cancel: %v", err)
		}
		select {
		case r := <-got:
			if r.err != nil || r.stop != "cancelled" || r.updates <= n0 {
				t.Errorf("the cancelled prompt answered %q (%v) after %d updates, want cancelled after more than %d", r.stop, r.err, r.updates, n0)
			}
		case <-time.After(2 * time.Minute):
			t.Fatal("the cancelled prompt did not answer within 2m")
		}

		// (4) Closed: no server process remains.
		c.call("session/close", map[string]any{"sessionId": sid}, &json.RawMessage{})
		waitUntil(t, acpGone, "no MCP server process after the close", func() bool { return len(servers()) == 0 })
		c.stop()

		// (5) A new host lists and resumes without the directory; the grant is gone.
		c2 := startACP(t, s, layer, env)
		if ids := c2.acpListed(s.Workspace); !slices.Contains(ids, sid) {
			t.Errorf("session/list on the new host answered %v, want %s", ids, sid)
		}
		c2.call("session/resume", map[string]any{"sessionId": sid, "cwd": s.Workspace, "mcpServers": []any{}}, &json.RawMessage{})
		second := filepath.Join(extra, "sdk3-second.txt")
		if _, _, err := c2.prompt(sid, acpWrite(second, want)); err != nil {
			t.Errorf("the prompt after the resume: %v", err)
		}
		if _, err := os.Stat(second); err == nil {
			t.Errorf("after a resume without %s the write into it succeeded: the grant was restored", extra)
		}
		c2.stop()
		if left := servers(); len(left) > 0 {
			t.Errorf("MCP server processes remain: %v", left)
		}
	})
}

// acpFrame is one line of a tap log.
type acpFrame struct {
	Dir    string // ">" client to agent, "<" agent to client
	ID     string
	Method string
	Params json.RawMessage
	Result json.RawMessage
	Error  json.RawMessage
	Bad    string // the line, when it is not a JSON-RPC 2.0 frame
}

// acpFrames reads a tap log.
func acpFrames(t *testing.T, path string) []acpFrame {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []acpFrame
	for _, l := range strings.Split(string(data), "\n") {
		dir, line, ok := strings.Cut(l, " ")
		if !ok {
			continue
		}
		var f struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
			Result  json.RawMessage `json:"result"`
			Error   json.RawMessage `json:"error"`
		}
		fr := acpFrame{Dir: dir}
		if json.Unmarshal([]byte(line), &f) != nil || f.JSONRPC != "2.0" {
			fr.Bad = line
		} else {
			fr.ID, fr.Method, fr.Params, fr.Result, fr.Error = string(f.ID), f.Method, f.Params, f.Result, f.Error
		}
		out = append(out, fr)
	}
	return out
}

// acpRequests is the index of every frame from dir calling method.
func acpRequests(frames []acpFrame, dir, method string) []int {
	var out []int
	for i, f := range frames {
		if f.Dir == dir && f.Method == method && f.Bad == "" {
			out = append(out, i)
		}
	}
	return out
}

// acpAnswer is the index of the answer to the request at i, or -1.
func acpAnswer(frames []acpFrame, i int) int {
	for j := i + 1; j < len(frames); j++ {
		f := frames[j]
		if f.Dir != frames[i].Dir && f.Method == "" && f.ID != "" && f.ID == frames[i].ID {
			return j
		}
	}
	return -1
}

// acpActive reports whether the agent is working on the client's n-th
// session/prompt: the tap logs a request before forwarding it, so the request
// alone does not show the agent received it. The agent must have sent a
// session/update for that session after it and not yet answered it.
func acpActive(frames []acpFrame, n int) bool {
	prompts := acpRequests(frames, ">", "session/prompt")
	if len(prompts) < n || acpAnswer(frames, prompts[n-1]) >= 0 {
		return false
	}
	var asked struct{ SessionID string }
	if json.Unmarshal(frames[prompts[n-1]].Params, &asked) != nil || asked.SessionID == "" {
		return false
	}
	for _, f := range frames[prompts[n-1]+1:] {
		var update struct{ SessionID string }
		if f.Dir == "<" && f.Method == "session/update" && json.Unmarshal(f.Params, &update) == nil && update.SessionID == asked.SessionID {
			return true
		}
	}
	return false
}

// TestACPActiveNeedsAgentUpdate checks that ACPSDK-1's kill waits for the
// agent to work on the third prompt, not only for the tap to log it.
func TestACPActiveNeedsAgentUpdate(t *testing.T) {
	prompt := func(id, session string) acpFrame {
		return acpFrame{Dir: ">", ID: id, Method: "session/prompt", Params: json.RawMessage(`{"sessionId":"` + session + `"}`)}
	}
	update := func(session string) acpFrame {
		return acpFrame{Dir: "<", Method: "session/update", Params: json.RawMessage(`{"sessionId":"` + session + `"}`)}
	}
	answer := func(id string) acpFrame { return acpFrame{Dir: "<", ID: id, Result: json.RawMessage(`{}`)} }
	done := []acpFrame{prompt("1", "s"), update("s"), answer("1"), prompt("2", "s"), update("s"), answer("2")}
	cases := []struct {
		name   string
		frames []acpFrame
		want   bool
	}{
		{"two prompts", done, false},
		{"third only logged", append(slices.Clone(done), prompt("3", "s")), false},
		{"update for another session", append(slices.Clone(done), prompt("3", "s"), update("x")), false},
		{"agent updating", append(slices.Clone(done), prompt("3", "s"), update("s")), true},
		{"already answered", append(slices.Clone(done), prompt("3", "s"), update("s"), answer("3")), false},
	}
	for _, c := range cases {
		if got := acpActive(c.frames, 3); got != c.want {
			t.Errorf("%s: acpActive = %v, want %v", c.name, got, c.want)
		}
	}
}

// acpField decodes the answer at j (-1 is none) into v; an error answer fails.
func acpField(frames []acpFrame, j int, v any) bool {
	return j >= 0 && len(frames[j].Error) == 0 && json.Unmarshal(frames[j].Result, v) == nil
}

// acpClientRun is the independent client of one phase, started through the tap.
type acpClientRun struct {
	cmd    *exec.Cmd
	log    string
	pid    string
	exited chan struct{}
}

// TestIndependentACPClientDrivesBinary is the DH-E-ACPSDK-1 scenario.
//
// Given the built dsh, a temp home, a real model key and the operator's ACP
// client that is not built on our wrapper (an editor with ACP support or the
// TypeScript reference client), launching this test binary as its agent: the
// binary taps the client's frames and runs `dsh acp`,
// When the client initializes, creates a session, prompts, answers one
// permission request, cancels a second prompt, closes the session, and is
// killed during a third prompt; then a new client lists and resumes,
// Then each call answers what DH-LIB-ACPSDK-R2 states; the agent's standard
// output held only protocol frames; after the kill no child of dsh remains and
// the session is still listed.
// Cleanup: the home goes with the test; a process left is named.
//
// Inputs: DSH_OWNER_RUNTIME_KEY; DSH_SCENARIO_ACP_LAYER (over {workspace});
// DSH_SCENARIO_ACPSDK1_CLIENT, JSON {argv}: the client's own process (not a
// wrapper that forks it), where "{agent}" is the agent program to launch with
// no arguments, "{phase}" is "first" (the steps up to the third prompt) or
// "second" (initialize, list, resume) and "{cwd}" the workspace.
//
//dsh:scenario DH-E-ACPSDK-1
func TestIndependentACPClientDrivesBinary(t *testing.T) {
	scenario.Run(t, "DH-E-ACPSDK-1", scenario.Needs{
		Bin: true, OS: []string{"linux", "darwin", "windows"}, Deadline: 40 * time.Minute,
		Env: []string{"DSH_OWNER_RUNTIME_KEY", "DSH_SCENARIO_ACP_LAYER", "DSH_SCENARIO_ACPSDK1_CLIENT"},
	}, func(s *scenario.S) {
		var in struct{ Argv []string }
		connectInput(t, "DSH_SCENARIO_ACPSDK1_CLIENT", &in, func() bool {
			return len(in.Argv) > 0 && strings.Contains(strings.Join(in.Argv, " "), "{agent}") && strings.Contains(strings.Join(in.Argv, " "), "{phase}")
		})
		acpOwnerKey(t)
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		agent, _ := json.Marshal([]string{s.Bin, "--home", s.Home, "--layer", acpLayer(t, s, "DSH_SCENARIO_ACP_LAYER"), "acp"})
		run := func(phase string) *acpClientRun {
			r := &acpClientRun{log: filepath.Join(s.TempDir(), "acp-"+phase+".log"), pid: filepath.Join(s.TempDir(), "acp-"+phase+".pid"), exited: make(chan struct{})}
			rep := strings.NewReplacer("{agent}", self, "{phase}", phase, "{cwd}", s.Workspace)
			argv := make([]string, len(in.Argv))
			for i, a := range in.Argv {
				argv[i] = rep.Replace(a)
			}
			out, err := os.Create(filepath.Join(s.TempDir(), "client-"+phase+".out"))
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Dir, cmd.Stdout, cmd.Stderr = s.Workspace, out, out
			cmd.Env = append(os.Environ(), acpTapEnv+"="+string(agent), acpTapLogEnv+"="+r.log, acpTapPidEnv+"="+r.pid)
			r.cmd = cmd
			if err := cmd.Start(); err != nil {
				t.Fatalf("starting the client: %v", err)
			}
			go func() { _ = cmd.Wait(); close(r.exited) }()
			t.Cleanup(func() {
				_ = cmd.Process.Kill()
				<-r.exited
				_ = out.Close()
			})
			return r
		}

		// (1) The first client, killed during its third prompt.
		c1 := run("first")
		waitUntil(t, 30*time.Minute, "the agent working on the client's third session/prompt", func() bool {
			return acpActive(acpFrames(t, c1.log), 3)
		})
		dsh := readPid(t, c1.pid, 10*time.Second)
		tree, err := acpTree(dsh)
		if err != nil {
			t.Fatal(err)
		}
		if err := c1.cmd.Process.Kill(); err != nil {
			t.Fatalf("killing the client: %v", err)
		}
		<-c1.exited
		goneWithin(t, dsh, "dsh after its client was killed", acpGone)
		for _, pid := range tree {
			goneWithin(t, pid, "a child of dsh after its client was killed", acpGone)
		}

		f := acpFrames(t, c1.log)
		for _, fr := range f {
			if fr.Dir == "<" && fr.Bad != "" {
				t.Errorf("the agent's standard output held a line that is not a protocol frame: %.200q", fr.Bad)
			}
		}
		var init struct {
			ProtocolVersion   int             `json:"protocolVersion"`
			AgentCapabilities json.RawMessage `json:"agentCapabilities"`
		}
		if r := acpRequests(f, ">", "initialize"); len(r) == 0 || !acpField(f, acpAnswer(f, r[0]), &init) || init.ProtocolVersion < 1 || len(init.AgentCapabilities) == 0 {
			t.Errorf("initialize did not answer a protocol version and the agent's capabilities")
		}
		var created struct {
			SessionID string `json:"sessionId"`
		}
		if r := acpRequests(f, ">", "session/new"); len(r) == 0 || !acpField(f, acpAnswer(f, r[0]), &created) || created.SessionID == "" {
			t.Fatalf("session/new did not answer a session id")
		}
		var chose struct {
			Outcome struct {
				Outcome string `json:"outcome"`
			} `json:"outcome"`
		}
		if r := acpRequests(f, "<", "session/request_permission"); len(r) == 0 || !acpField(f, acpAnswer(f, r[0]), &chose) || chose.Outcome.Outcome != "selected" {
			t.Errorf("no permission request was asked and answered with a selected option")
		}
		prompts := acpRequests(f, ">", "session/prompt")
		stops := make([]string, len(prompts))
		for i, p := range prompts {
			var r struct {
				StopReason string `json:"stopReason"`
			}
			if acpField(f, acpAnswer(f, p), &r) {
				stops[i] = r.StopReason
			}
		}
		if len(stops) < 3 || stops[0] != "end_turn" || stops[1] != "cancelled" || stops[2] != "" {
			t.Errorf("the prompts answered %q, want end_turn, cancelled and none (killed)", stops)
		}
		if len(prompts) >= 2 {
			answer, cancel := acpAnswer(f, prompts[1]), acpRequests(f, ">", "session/cancel")
			updates := slices.IndexFunc(f[prompts[1]:max(answer, prompts[1])], func(fr acpFrame) bool { return fr.Method == "session/update" })
			if len(cancel) == 0 || cancel[0] < prompts[1] || answer < cancel[0] || updates < 0 {
				t.Errorf("the second prompt was not cancelled after its updates (cancel %v, answer %d)", cancel, answer)
			}
		}
		if r := acpRequests(f, ">", "session/close"); len(r) == 0 || !acpField(f, acpAnswer(f, r[0]), &json.RawMessage{}) {
			t.Errorf("session/close did not answer a result")
		}

		// (2) A new client lists and resumes the session.
		c2 := run("second")
		select {
		case <-c2.exited:
		case <-time.After(10 * time.Minute):
			t.Fatal("the second client did not end within 10m")
		}
		if code := c2.cmd.ProcessState.ExitCode(); code != 0 {
			t.Errorf("the second client exited %d", code)
		}
		f = acpFrames(t, c2.log)
		var listed struct {
			Sessions []struct {
				SessionID string `json:"sessionId"`
			} `json:"sessions"`
		}
		r := acpRequests(f, ">", "session/list")
		if len(r) == 0 || !acpField(f, acpAnswer(f, r[0]), &listed) || !slices.ContainsFunc(listed.Sessions, func(x struct {
			SessionID string `json:"sessionId"`
		}) bool {
			return x.SessionID == created.SessionID
		}) {
			t.Errorf("session/list of the new client does not list %s", created.SessionID)
		}
		if r := acpRequests(f, ">", "session/resume"); len(r) == 0 || !acpField(f, acpAnswer(f, r[0]), &json.RawMessage{}) {
			t.Errorf("session/resume of %s did not answer a result", created.SessionID)
		}
	})
}
