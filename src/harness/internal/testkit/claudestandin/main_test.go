package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// update rewrites the goldens under testdata from this run.
var update = flag.Bool("update", false, "rewrite the goldens under testdata")

// roleEnv selects what a re-executed test binary plays: standin runs the
// command under test, mcp a stub listing server; unset runs the tests.
const roleEnv = "CLAUDESTANDIN_TEST_ROLE"

// recordEnv names the file the mcp role appends "started" and "exited" to.
const recordEnv = "CLAUDESTANDIN_TEST_RECORD"

func TestMain(m *testing.M) {
	switch os.Getenv(roleEnv) {
	case "standin":
		os.Exit(run(os.Args[1:]))
	case "mcp":
		os.Exit(serveMCP())
	case "mcp-exit":
		os.Exit(exitMCP())
	}
	os.Exit(m.Run())
}

// serveMCP answers initialize and tools/list on standard input and output with
// the tools alpha and beta, recording its start and its end of input.
func serveMCP() int {
	record := func(s string) {
		f, err := os.OpenFile(os.Getenv(recordEnv), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		_, _ = f.WriteString(s + "\n")
		_ = f.Close()
	}
	record("started")
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var req struct {
			ID     *int   `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil || req.ID == nil {
			continue
		}
		switch req.Method {
		case "tools/list":
			fmt.Printf(`{"jsonrpc":"2.0","id":%d,"result":{"tools":[{"name":"alpha"},{"name":"beta"}]}}`+"\n", *req.ID)
		default:
			fmt.Printf(`{"jsonrpc":"2.0","id":%d,"result":{}}`+"\n", *req.ID)
		}
	}
	record("exited")
	return 0
}

// exitMCP reads the first request and leaves without answering it.
func exitMCP() int {
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	return 0
}

// stream is the canned answer: an init line with every placeholder, one
// assistant line and the result.
const stream = `{"type":"system","subtype":"init","session_id":"{{session_id}}","cwd":"{{cwd}}","tools":"{{tools}}","mcp_servers":"{{mcp_servers}}","claude_code_version":"{{version}}"}
{"type":"assistant","session_id":"{{session_id}}","message":{"role":"assistant","content":[{"type":"text","text":"hi"}]}}
{"type":"result","subtype":"success","session_id":"{{session_id}}","result":"hi"}
`

// answers is the loopback response-stream server: it keeps every Run POSTed to
// it and answers each with stream.
type answers struct {
	mu   sync.Mutex
	runs []Run
}

func (a *answers) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var got Run
	if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	a.runs = append(a.runs, got)
	a.mu.Unlock()
	_, _ = w.Write([]byte(stream))
}

func (a *answers) seen() []Run {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.runs)
}

// serve starts the response-stream server, closed when the test ends.
func serve(t *testing.T) (*answers, string) {
	t.Helper()
	a := &answers{}
	srv := httptest.NewServer(a)
	t.Cleanup(srv.Close)
	return a, srv.URL
}

// mcpConfig writes an --mcp-config whose stdio server dsh is command, run as
// the mcp role recording to record.
func mcpConfig(t *testing.T, command, record string) string {
	t.Helper()
	return mcpConfigRole(t, command, "mcp", record)
}

// mcpConfigRole is mcpConfig with the server playing role.
func mcpConfigRole(t *testing.T, command, role, record string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"dsh": map[string]any{
		"type": "stdio", "command": command, "args": []string{},
		"env": map[string]string{roleEnv: role, recordEnv: record},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "mcp.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// result is one run of the stand-in as a process.
type result struct {
	code           int
	stdout, stderr string
}

// standin runs this test binary as the stand-in in dir with args, stdin and the
// response server at url.
func standin(t *testing.T, dir, url, stdin string, args ...string) result {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	env := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Entries: []string{roleEnv + "=standin", URLEnv + "=" + url}})
	p := subprocesstest.Start(t, subprocess.Spec{
		Argv: append([]string{exe}, args...), Dir: dir, Env: env,
		Stdin: subprocess.StdinData([]byte(stdin)), Stdout: &stdout, Stderr: &stderr,
		Grace: 2 * time.Second, Launch: subprocesstest.Launch,
	})
	_ = p.Wait()
	return result{code: p.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
}

// golden compares got with testdata/name, or rewrites it under -update.
func golden(t *testing.T, name, got string) string {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(want), "\r\n", "\n")
}

// With --mcp-config the stand-in starts the listing server, lists its tools,
// stops it at the end of the run, POSTs the run and copies the answer to
// standard output with the placeholders filled in.
func TestListingChildAndStream(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(t.TempDir(), "record")
	cfg := mcpConfig(t, exe, record)
	a, url := serve(t)
	dir := t.TempDir()
	args := []string{"--mcp-config", cfg, "--session-id", "s-1", "-p"}

	r := standin(t, dir, url, "hello", args...)
	if r.code != 0 {
		t.Fatalf("exit %d, stderr %q", r.code, r.stderr)
	}
	want := Run{Args: args, Stdin: "hello", Tools: []string{"mcp__dsh__alpha", "mcp__dsh__beta"}}
	if runs := a.seen(); len(runs) != 1 || !slices.Equal(runs[0].Args, want.Args) || runs[0].Stdin != want.Stdin || !slices.Equal(runs[0].Tools, want.Tools) {
		t.Fatalf("server saw %+v, want one %+v", runs, want)
	}
	cwdJSON, err := json.Marshal(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.ReplaceAll(r.stdout, string(cwdJSON), `"<CWD>"`)
	if want := golden(t, "stream.golden.jsonl", got); got != want {
		t.Errorf("stdout:\n%s\nwant:\n%s", got, want)
	}
	rec, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if string(rec) != "started\nexited\n" {
		t.Errorf("listing server record = %q, want started then exited", rec)
	}
}

// A listing server that cannot start fails the run before anything is POSTed.
func TestStartFailure(t *testing.T) {
	cfg := mcpConfig(t, filepath.Join(t.TempDir(), "missing"), filepath.Join(t.TempDir(), "record"))
	a, url := serve(t)

	r := standin(t, t.TempDir(), url, "hello", "--mcp-config", cfg, "-p")
	if r.code != 1 || r.stdout != "" {
		t.Fatalf("exit %d, stdout %q; want 1 and none", r.code, r.stdout)
	}
	// The cause after the prefix names a host path, so the golden is the prefix.
	prefix := r.stderr
	if i := strings.Index(prefix, "listing server:"); i >= 0 {
		prefix = prefix[:i+len("listing server:")]
	}
	if want := golden(t, "start_failure.golden.txt", prefix+"\n"); !strings.HasPrefix(r.stderr, strings.TrimSuffix(want, "\n")) || strings.Count(strings.TrimSuffix(r.stderr, "\n"), "\n") != 0 {
		t.Errorf("stderr %q, want one line starting %q", r.stderr, strings.TrimSuffix(want, "\n"))
	}
	if runs := a.seen(); len(runs) != 0 {
		t.Errorf("server was called: %+v", runs)
	}
}

// A listing server that leaves before answering fails the run with the listing
// error: its end of output reaches the stand-in without waiting on the reaping.
func TestListingServerExitsEarly(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := mcpConfigRole(t, exe, "mcp-exit", filepath.Join(t.TempDir(), "record"))
	a, url := serve(t)

	r := standin(t, t.TempDir(), url, "hello", "--mcp-config", cfg, "-p")
	if r.code != 1 || r.stdout != "" || !strings.HasPrefix(r.stderr, "claudestandin: listing server:") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 1, none and claudestandin: listing server:", r.code, r.stdout, r.stderr)
	}
	if runs := a.seen(); len(runs) != 0 {
		t.Errorf("server was called: %+v", runs)
	}
}

// A response server that cannot be reached fails the run.
func TestPostFailure(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// The listener is closed below, before the run; this release covers a test
	// that stops before reaching that close.
	t.Cleanup(func() { _ = ln.Close() })
	url := "http://" + ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}

	r := standin(t, t.TempDir(), url, "hello", "-p")
	if r.code != 1 || !strings.HasPrefix(r.stderr, "claudestandin:") {
		t.Fatalf("exit %d, stderr %q; want 1 and claudestandin:", r.code, r.stderr)
	}
}
