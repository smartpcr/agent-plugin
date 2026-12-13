// Package standin is the recorded-line player of the Claude Code client
// (`claude`) for tests of the claude-code route (K23): it plays the client's
// print mode as the route starts it, so the real route adapter runs with no
// sign-in. The claudecode package tests re-execute their test binary into Run;
// cmd/claude-standin (build tag e2e) is the same player as a program a test
// builds and names as a route's program.
//
// Its settings are environment variables, passed through the route's Config.Env;
// none of the names is one the route removes. `--version` prints VersionEnv (and
// appends a line to <RecordEnv>/probes). A run records its argument list,
// standard input, working directory, environment and the listing server's tools
// in <RecordEnv>/seen.json, then replays FixtureEnv (a recorded stream-json file
// such as claudecode/testdata/text.jsonl) with {{session_id}}, {{cwd}},
// {{version}}, "{{tools}}" and "{{mcp_servers}}" filled in.
package standin

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// The stand-in's settings.
const (
	RoleEnv    = "STANDIN_ROLE"    // "claude" selects the stand-in in a re-executed test binary
	RecordEnv  = "STANDIN_RECORD"  // the directory it records what it saw in; unset records nothing
	FixtureEnv = "STANDIN_FIXTURE" // the recorded lines it replays
	VersionEnv = "STANDIN_VERSION" // its --version line; unset is DefaultVersion
	ModeEnv    = "STANDIN_MODE"    // "hang": stall after the lines; "call": ask the listing server to run a tool; "sleep": sleep after the lines until stopped
	StderrEnv  = "STANDIN_STDERR"  // its standard error
	ExitEnv    = "STANDIN_EXIT"    // its exit status
)

// Role is RoleEnv's value that selects the stand-in.
const Role = "claude"

// DefaultVersion is the --version line when VersionEnv is unset: the newest
// client the route was read against.
const DefaultVersion = "2.1.312 (Claude Code)"

// Watched are the variables the stand-in reports present or absent.
var Watched = []string{
	"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "GITHUB_TOKEN", "GH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
	"ANTHROPIC_BASE_URL", "ANTHROPIC_MODEL", "CLAUDE_CODE_USE_BEDROCK", "DSH_HOME",
	"CLAUDE_CODE_MAX_RETRIES", "CLAUDE_CODE_SKIP_PROMPT_HISTORY", "DISABLE_AUTOUPDATER", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC",
}

// Seen is what the stand-in recorded of one run (<RecordEnv>/seen.json).
type Seen struct {
	Args    []string          `json:"args"`
	Stdin   string            `json:"stdin"`
	Cwd     string            `json:"cwd"`
	Files   []string          `json:"files"`
	Env     map[string]string `json:"env"` // each watched name that is set, with its value
	Absent  []string          `json:"absent"`
	Tools   []string          `json:"tools"`
	CallErr string            `json:"call_err"`
	Client  int               `json:"client"`
	Server  int               `json:"server"`
}

// Selected reports whether this process was started as the stand-in
// (RoleEnv=claude), for a test binary's TestMain.
func Selected() bool { return os.Getenv(RoleEnv) == Role }

// Main runs the stand-in on the process's arguments and standard streams and
// returns its exit status.
func Main() int { return Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr) }

func record(name string, v any) {
	dir := os.Getenv(RecordEnv)
	if dir == "" {
		return
	}
	b, _ := json.Marshal(v)
	_ = os.WriteFile(filepath.Join(dir, name), b, 0o600)
}

func version() string {
	if v, ok := os.LookupEnv(VersionEnv); ok {
		return v
	}
	return DefaultVersion
}

// Run plays `claude` with args: --version prints the version line; a run
// records what it saw, then replays the fixture with the run's values filled in.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if slices.Equal(args, []string{"--version"}) {
		if dir := os.Getenv(RecordEnv); dir != "" {
			f, err := os.OpenFile(filepath.Join(dir, "probes"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
			if err == nil {
				_, _ = f.WriteString("probe\n")
				_ = f.Close()
			}
		}
		fmt.Fprintln(stdout, version())
		return 0
	}
	in, _ := io.ReadAll(stdin)
	cwd, _ := os.Getwd()
	var files []string
	entries, _ := os.ReadDir(cwd)
	for _, e := range entries {
		files = append(files, e.Name())
	}
	s := Seen{Args: args, Stdin: string(in), Cwd: cwd, Files: files, Env: map[string]string{}, Client: os.Getpid()}
	for _, n := range Watched {
		if v, ok := os.LookupEnv(n); ok {
			s.Env[n] = v
		} else {
			s.Absent = append(s.Absent, n)
		}
	}
	// The listing server, started as the real client starts it: from the MCP
	// configuration, with pipes of its own.
	var srv *server
	mcpServers := "[]"
	tools := []string{}
	if i := slices.Index(args, "--mcp-config"); i >= 0 && i+1 < len(args) {
		srv = startServer(args[i+1])
		if srv != nil {
			s.Server = srv.proc.Pid()
			srv.call(1, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "standin"}})
			_, _ = srv.in.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n"))
			list := srv.call(2, "tools/list", map[string]any{})
			if res, ok := list["result"].(map[string]any); ok {
				ts, _ := res["tools"].([]any)
				for _, t := range ts {
					if m, ok := t.(map[string]any); ok {
						name, _ := m["name"].(string)
						s.Tools = append(s.Tools, name)
						tools = append(tools, "mcp__dsh__"+name)
					}
				}
			}
			if os.Getenv(ModeEnv) == "call" {
				resp := srv.call(3, "tools/call", map[string]any{"name": "probe", "arguments": map[string]any{"text": "ping"}})
				if e, ok := resp["error"].(map[string]any); ok {
					data, _ := e["data"].(map[string]any)
					s.CallErr, _ = data["code"].(string)
				}
			}
			mcpServers = `[{"name":"dsh","status":"connected"}]`
		}
	}
	record("seen.json", s)
	sid := ""
	if i := slices.Index(args, "--session-id"); i >= 0 && i+1 < len(args) {
		sid = args[i+1]
	}
	ver, _, _ := strings.Cut(version(), " ")
	toolsJSON, _ := json.Marshal(tools)
	cwdJSON, _ := json.Marshal(cwd)
	raw, _ := os.ReadFile(os.Getenv(FixtureEnv))
	text := strings.NewReplacer(`"{{tools}}"`, string(toolsJSON), `"{{mcp_servers}}"`, mcpServers, `"{{cwd}}"`, string(cwdJSON),
		"{{session_id}}", sid, "{{version}}", ver).Replace(string(raw))
	_, _ = io.WriteString(stdout, text)
	fmt.Fprint(stderr, os.Getenv(StderrEnv))
	if os.Getenv(ModeEnv) == "hang" && srv != nil {
		// Stall like a client waiting on a slow model: the server never writes
		// unasked, so this read lasts until the tree is stopped.
		_, _ = srv.out.ReadBytes('\n')
	}
	if os.Getenv(ModeEnv) == "sleep" {
		// Mid-answer with no listing server: a client waiting on its model,
		// which only the stop ladder ends. A sleep, not a blocked select, so
		// the runtime's deadlock check does not end it first.
		record("sleeping", os.Getpid())
		sleepUntilStopped()
	}
	if srv != nil {
		srv.close()
	}
	code, _ := strconv.Atoi(os.Getenv(ExitEnv))
	return code
}

// sleepUntilStopped returns never: only a signal or the kill ends the process.
func sleepUntilStopped() {
	for {
		time.Sleep(time.Hour)
	}
}

// server is the listing server the stand-in started.
type server struct {
	proc *subprocess.Process
	in   *io.PipeWriter
	out  *bufio.Reader
	rd   *io.PipeReader
}

// startServer starts the "dsh" stdio server of the MCP configuration at path,
// through world/subprocess (the one place a program starts) with the stand-in's
// environment plus the server's; nil when there is none or it cannot start.
func startServer(path string) *server {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var cfg struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return nil
	}
	srv, ok := cfg.MCPServers["dsh"]
	if !ok || srv.Type != "stdio" {
		return nil
	}
	env := subprocess.Env(os.Environ())
	for k, v := range srv.Env {
		env = env.With(k, v)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	p, err := subprocess.Start(context.Background(), subprocess.Spec{
		Argv:   append([]string{srv.Command}, srv.Args...),
		Env:    env,
		Stdin:  inR,
		Stdout: outW,
		Launch: sandbox.Trusted("the claude-code stand-in's listing server is the dsh binary the route named (test kit)"),
	})
	if err != nil {
		_ = inW.Close()
		_ = outR.Close()
		return nil
	}
	go func() {
		_ = p.Wait()
		_ = outW.Close()
	}()
	return &server{proc: p, in: inW, out: bufio.NewReader(outR), rd: outR}
}

// call sends one JSON-RPC request and reads its one-line answer.
func (s *server) call(id int, method string, params any) map[string]any {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	_, _ = s.in.Write(append(b, '\n'))
	line, _ := s.out.ReadBytes('\n')
	var resp map[string]any
	_ = json.Unmarshal(line, &resp)
	return resp
}

func (s *server) close() {
	_ = s.in.Close()
	<-s.proc.Exited()
	_ = s.rd.Close()
}
