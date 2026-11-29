package standin

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// echoServerEnv re-executes this test binary as a minimal stdio MCP server that
// lists one tool and refuses every tools/call, so Run's listing path runs here.
const echoServerEnv = "STANDIN_TEST_SERVER"

func TestMain(m *testing.M) {
	if os.Getenv(echoServerEnv) == "1" {
		serve()
		return
	}
	os.Exit(m.Run())
}

func serve() {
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
			fmt.Printf(`{"jsonrpc":"2.0","id":%d,"result":{"tools":[{"name":"probe"}]}}`+"\n", *req.ID)
		case "tools/call":
			fmt.Printf(`{"jsonrpc":"2.0","id":%d,"error":{"code":-32000,"message":"no","data":{"code":"tool/refused"}}}`+"\n", *req.ID)
		default:
			fmt.Printf(`{"jsonrpc":"2.0","id":%d,"result":{}}`+"\n", *req.ID)
		}
	}
}

func readSeen(t *testing.T, dir string) Seen {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "seen.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s Seen
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// --version prints VersionEnv, or DefaultVersion when it is unset, and appends
// one probe line per call under RecordEnv.
func TestVersionProbe(t *testing.T) {
	rec := t.TempDir()
	t.Setenv(RecordEnv, rec)
	var out bytes.Buffer
	if code := Run([]string{"--version"}, nil, &out, &out); code != 0 || out.String() != DefaultVersion+"\n" {
		t.Fatalf("default --version = %d %q", code, out.String())
	}
	t.Setenv(VersionEnv, "9.9.9 (Claude Code)")
	out.Reset()
	if Run([]string{"--version"}, nil, &out, &out); out.String() != "9.9.9 (Claude Code)\n" {
		t.Fatalf("--version = %q", out.String())
	}
	if probes, err := os.ReadFile(filepath.Join(rec, "probes")); err != nil || string(probes) != "probe\nprobe\n" {
		t.Fatalf("probes = %q, %v", probes, err)
	}
}

// A run replays the fixture with the run's values filled in, writes StderrEnv,
// exits with ExitEnv and records what it saw; with RecordEnv unset it records
// nothing.
func TestRunReplaysAndRecords(t *testing.T) {
	fixture := filepath.Join(t.TempDir(), "f.jsonl")
	if err := os.WriteFile(fixture, []byte(`{"sid":"{{session_id}}","v":"{{version}}","cwd":"{{cwd}}","tools":"{{tools}}","mcp":"{{mcp_servers}}"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := t.TempDir()
	t.Setenv(FixtureEnv, fixture)
	t.Setenv(RecordEnv, rec)
	t.Setenv(StderrEnv, "warned")
	t.Setenv(ExitEnv, "3")
	t.Setenv("ANTHROPIC_MODEL", "m")
	var out, errOut bytes.Buffer
	code := Run([]string{"-p", "--session-id", "s-1"}, strings.NewReader("hello"), &out, &errOut)
	if code != 3 || errOut.String() != "warned" {
		t.Fatalf("exit %d, stderr %q", code, errOut.String())
	}
	var line struct {
		Sid, V, Cwd string
		Tools       []string
		Mcp         []any
	}
	if err := json.Unmarshal(out.Bytes(), &line); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	cwd, _ := os.Getwd()
	if line.Sid != "s-1" || line.V != "2.1.312" || line.Cwd != cwd || len(line.Tools) != 0 || len(line.Mcp) != 0 {
		t.Fatalf("filled line = %+v", line)
	}
	s := readSeen(t, rec)
	if !slices.Equal(s.Args, []string{"-p", "--session-id", "s-1"}) || s.Stdin != "hello" || s.Cwd != cwd ||
		s.Env["ANTHROPIC_MODEL"] != "m" || slices.Contains(s.Absent, "ANTHROPIC_MODEL") || s.Client != os.Getpid() {
		t.Fatalf("seen = %+v", s)
	}

	t.Setenv(RecordEnv, "")
	empty := t.TempDir()
	t.Chdir(empty)
	Run(nil, strings.NewReader(""), &out, &errOut)
	if entries, _ := os.ReadDir(empty); len(entries) != 0 {
		t.Fatalf("an unrecorded run wrote %v", entries)
	}
}

// With --mcp-config naming a stdio "dsh" server, the stand-in starts it, lists
// its tools into the fixture and seen.json, and in call mode records the tool
// call's refusal code; a missing or unusable configuration starts nothing.
func TestRunStartsTheListingServer(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cfg := filepath.Join(dir, "mcp.json")
	b, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"dsh": map[string]any{
		"type": "stdio", "command": self, "args": []string{}, "env": map[string]string{echoServerEnv: "1"},
	}}})
	if err := os.WriteFile(cfg, b, 0o600); err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(dir, "f.jsonl")
	if err := os.WriteFile(fixture, []byte(`{"tools":"{{tools}}","mcp":"{{mcp_servers}}"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := t.TempDir()
	t.Setenv(FixtureEnv, fixture)
	t.Setenv(RecordEnv, rec)
	t.Setenv(ModeEnv, "call")
	var out bytes.Buffer
	if code := Run([]string{"--mcp-config", cfg}, strings.NewReader(""), &out, &out); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if want := `{"tools":["mcp__dsh__probe"],"mcp":[{"name":"dsh","status":"connected"}]}`; out.String() != want {
		t.Fatalf("output %s, want %s", out.String(), want)
	}
	s := readSeen(t, rec)
	if !slices.Equal(s.Tools, []string{"probe"}) || s.CallErr != "tool/refused" || s.Server == 0 {
		t.Fatalf("seen = %+v", s)
	}

	for name, data := range map[string]string{
		"not json":  "{",
		"no dsh":    `{"mcpServers":{}}`,
		"not stdio": `{"mcpServers":{"dsh":{"type":"http"}}}`,
		"no binary": `{"mcpServers":{"dsh":{"type":"stdio","command":"` + filepath.ToSlash(filepath.Join(dir, "missing")) + `"}}}`,
	} {
		p := filepath.Join(dir, "bad.json")
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if srv := startServer(p); srv != nil {
			srv.close()
			t.Errorf("%s: started a server", name)
		}
	}
	if startServer(filepath.Join(dir, "absent.json")) != nil {
		t.Error("an absent configuration started a server")
	}
}

// Selected reads RoleEnv.
func TestSelected(t *testing.T) {
	t.Setenv(RoleEnv, "")
	if Selected() {
		t.Fatal("selected with no role")
	}
	t.Setenv(RoleEnv, Role)
	if !Selected() {
		t.Fatal("not selected with role claude")
	}
}
