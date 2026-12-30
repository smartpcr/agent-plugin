package acceptance

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// helperEnv selects the role this test binary plays when re-executed: an MCP
// server, an ACP client, the ACP probe agent. helperExit is its exit status after
// a correct exchange; helperLog names a file it appends each received line to.
const (
	helperEnv  = "DSH_S39_HELPER"
	helperExit = "DSH_S39_HELPER_EXIT"
	helperLog  = "DSH_S39_HELPER_LOG"
	// helperNoise is a count of filler lines the helper writes to its standard
	// output just before it exits: more than any pipe or line buffer holds.
	helperNoise = "DSH_S39_HELPER_NOISE"
)

// noise writes the helperNoise filler lines to standard output.
func noise() {
	n, _ := strconv.Atoi(os.Getenv(helperNoise))
	line := strings.Repeat("x", 200) + "\n"
	for range n {
		io.WriteString(os.Stdout, line)
	}
}

func TestMain(m *testing.M) {
	if role := os.Getenv(helperEnv); role != "" {
		os.Exit(s39Helper(role))
	}
	os.Exit(m.Run())
}

func s39Helper(role string) int {
	code, _ := strconv.Atoi(os.Getenv(helperExit))
	var log io.Writer = io.Discard
	if p := os.Getenv(helperLog); p != "" {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return 90
		}
		defer f.Close()
		log = f
	}
	switch role {
	case "acp-agent":
		return RunACPProbeAgent(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	case "acp-silent":
		return code
	case "acp-client":
		code = helperACPClient(os.Args[1:], code)
		noise()
		return code
	case "orphan":
		// Starts a hold child that inherits this process's standard output, logs
		// the child's pid and exits at once: the output outlives the process.
		exe, _ := os.Executable()
		child := exec.Command(exe)
		child.Env = append(os.Environ(), helperEnv+"=hold")
		child.Stdout = os.Stdout
		if child.Start() != nil {
			return 95
		}
		fmt.Fprintln(log, child.Process.Pid)
		return code
	case "hold":
		time.Sleep(time.Minute)
		return code
	}
	// An MCP server: initialize first, then notifications/initialized before
	// tools/list; anything out of order is answered with an error. mcp-mute never
	// answers initialize; mcp-hang does not exit when its input closes.
	sc := bufio.NewScanner(os.Stdin)
	enc := json.NewEncoder(os.Stdout)
	inited, ready := false, false
	for sc.Scan() {
		fmt.Fprintln(log, sc.Text())
		var m struct {
			ID     *int   `json:"id"`
			Method string `json:"method"`
		}
		json.Unmarshal(sc.Bytes(), &m)
		switch {
		case role == "mcp-mute":
		case m.Method == "initialize" && !inited:
			inited = true
			enc.Encode(map[string]any{"jsonrpc": "2.0", "method": "notifications/message", "params": map[string]any{"level": "info"}})
			enc.Encode(map[string]any{"jsonrpc": "2.0", "id": *m.ID, "result": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}}})
		case m.Method == "notifications/initialized" && inited:
			ready = true
		case m.Method == "tools/list" && ready:
			enc.Encode(map[string]any{"jsonrpc": "2.0", "id": *m.ID, "result": map[string]any{"tools": []any{map[string]any{"name": "echo"}}}})
		case m.ID != nil:
			enc.Encode(map[string]any{"jsonrpc": "2.0", "id": *m.ID, "error": map[string]any{"code": -32600, "message": "out of order: " + m.Method}})
		}
	}
	if role == "mcp-hang" {
		time.Sleep(time.Minute)
	}
	noise()
	return code
}

// helperACPClient launches the agent of args, sends initialize and session/new,
// needs both answered, closes the agent's input and reaps it.
func helperACPClient(args []string, code int) int {
	if len(args) > 0 && args[0] == "--agent" {
		args = args[1:]
	}
	agent, err := StartStdio(args, append(os.Environ(), helperEnv+"=acp-agent"))
	if err != nil {
		return 91
	}
	defer agent.Kill()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	agent.Send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{}}}`)
	if r, err := agent.Result(ctx, 1); err != nil || r["protocolVersion"] == nil {
		return 92
	}
	agent.Send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":".","mcpServers":[]}}`)
	if _, err := agent.Result(ctx, 2); err != nil {
		return 93
	}
	if agent.Close(5*time.Second) != nil {
		return 94
	}
	return code
}

// spacedHelper copies this test binary into a directory whose name has a space,
// as a Windows install under "Program Files" is, and returns its path.
func spacedHelper(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "Program Files", "Example Server")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	name := "server"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	// A hard link, not a copy: the same binary under the spaced path.
	path := filepath.Join(dir, name)
	if err := os.Link(exe, path); err != nil {
		t.Fatalf("cannot link the test binary under a spaced path: %v", err)
	}
	return path
}

func helperProbe(env map[string]string, child ...string) S39Probe {
	return S39Probe{
		Getenv: func(n string) string { return env[n] },
		Start: func(argv []string) (*StdioProcess, error) {
			return StartStdio(argv, append(os.Environ(), child...))
		},
	}
}

func TestSplitCommandLines(t *testing.T) {
	got, err := SplitCommandLines(`"C:\Program Files\Example\server.exe" --stdio; npx -y "@scope/server" "" ;`)
	want := [][]string{{`C:\Program Files\Example\server.exe`, "--stdio"}, {"npx", "-y", "@scope/server", ""}}
	if err != nil || len(got) != len(want) || !slices.Equal(got[0], want[0]) || !slices.Equal(got[1], want[1]) {
		t.Errorf("SplitCommandLines = %q, %v; want %q", got, err, want)
	}
	if _, err := SplitCommandLines(`"C:\Program Files\x.exe --stdio`); err == nil {
		t.Error("an unterminated quote parsed")
	}
}

// The MCP preflight is an ordered exchange with a real server process found at a
// quoted path with spaces: it awaits initialize's response before anything else,
// sends notifications/initialized before tools/list, and needs the server to exit
// 0 when its input closes; a nonzero exit after valid answers, a server that never
// answers or never exits, fails, and each process is reaped.
func TestS39MCPProbeHelperServer(t *testing.T) {
	path := spacedHelper(t)
	servers := `"` + path + `" --stdio; "` + path + `"`
	for _, tc := range []struct {
		name, role, exit, noise string
		timeout                 time.Duration
		want                    string
	}{
		{name: "ordered exchange", role: "mcp", timeout: 30 * time.Second},
		{name: "output after the final response", role: "mcp", noise: "5000", timeout: 30 * time.Second},
		{name: "valid answers then exit 3", role: "mcp", exit: "3", timeout: 30 * time.Second, want: "shutdown: exited 3"},
		{name: "never answers initialize", role: "mcp-mute", timeout: 2 * time.Minute, want: "initialize: no response to request 1"},
		{name: "never exits", role: "mcp-hang", timeout: 30 * time.Second, want: "did not exit within"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "received.log")
			p := helperProbe(map[string]string{MCPServersEnv: servers}, helperEnv+"="+tc.role, helperExit+"="+tc.exit, helperLog+"="+log, helperNoise+"="+tc.noise)
			ctx, cancel := context.WithTimeout(context.Background(), tc.timeout)
			defer cancel()
			go func() { // the mute server meets the timeout once it has read initialize
				for tc.role == "mcp-mute" && ctx.Err() == nil {
					if b, _ := os.ReadFile(log); strings.Contains(string(b), "initialize") {
						cancel()
					}
					time.Sleep(20 * time.Millisecond)
				}
			}()
			err := p.Check(ctx, ServiceMCPServers)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Check = %v, want %q", err, tc.want)
			}
			data, _ := os.ReadFile(log)
			var methods []string
			for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
				var m struct{ Method string }
				json.Unmarshal([]byte(l), &m)
				methods = append(methods, m.Method)
			}
			wantSeen := []string{"initialize", "notifications/initialized", "tools/list", "initialize", "notifications/initialized", "tools/list"}
			switch tc.role {
			case "mcp-mute":
				wantSeen = []string{"initialize"}
			case "mcp-hang":
				wantSeen = wantSeen[:3]
			}
			if tc.exit != "" {
				wantSeen = wantSeen[:3]
			}
			if !slices.Equal(methods, wantSeen) {
				t.Errorf("server received %q, want %q", methods, wantSeen)
			}
		})
	}
}

// The ACP preflight runs in the protocol's direction: the E7 client is started
// with the probe agent in place of {agent}, launches it and sends initialize,
// which the agent answers. A client that exits nonzero after the round trip, or
// one that never launches the agent, fails.
func TestS39ACPProbeClientDrivesProbeAgent(t *testing.T) {
	path := spacedHelper(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, role, exit, noise, client, want string
	}{
		{name: "round trip", role: "acp-client", client: `"` + path + `" --agent {agent}`},
		{name: "verbose client", role: "acp-client", noise: "5000", client: `"` + path + `" {agent}`},
		{name: "round trip then exit 3", role: "acp-client", exit: "3", client: `"` + path + `" {agent}`, want: "after initialize: exited 3"},
		{name: "never launches the agent", role: "acp-silent", client: `"` + path + `" {agent}`, want: "sent the probe agent no initialize"},
		{name: "no agent argument", role: "acp-client", client: `"` + path + `"`, want: "with an {agent} argument"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := helperProbe(map[string]string{ACPClientEnv: tc.client}, helperEnv+"="+tc.role, helperExit+"="+tc.exit, helperNoise+"="+tc.noise)
			p.ACPAgent = []string{exe}
			err := p.Check(context.Background(), ServiceACPClient)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("Check = %v, want %q", err, tc.want)
			}
		})
	}
}

// A process that exits while a process it started still holds its standard
// output: Close reports the output stayed open, and Close and Kill both close the
// output and return with the reader ended, no goroutine or pipe handle left
// behind for the life of that descendant.
func TestS39StdioOutputHeldByDescendant(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, kill := range []bool{false, true} {
		t.Run(fmt.Sprintf("kill=%v", kill), func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "pid.log")
			p, err := StartStdio([]string{exe}, append(os.Environ(), helperEnv+"=orphan", helperLog+"="+log))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				data, _ := os.ReadFile(log)
				if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
					if h, err := os.FindProcess(pid); err == nil {
						h.Kill()
						h.Release()
					}
				}
			})
			<-p.exit // the parent is gone; only its descendant holds the output
			start := time.Now()
			if kill {
				p.Kill()
			} else if err := p.Close(time.Second); err == nil || !strings.Contains(err.Error(), "output stayed open") {
				t.Fatalf("Close = %v, want the output reported held", err)
			}
			select {
			case <-p.read:
			default:
				t.Fatal("cleanup returned with the reader still waiting on the held output")
			}
			if d := time.Since(start); d > s39StdioGrace+10*time.Second {
				t.Errorf("cleanup took %s", d)
			}
		})
	}
}
