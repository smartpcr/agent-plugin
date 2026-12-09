//go:build scenario

package scenarios

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// The DH-E-CONNECT language-server scenarios, authored in Stage 5.5 and run in
// step 58.4 (docs/harness/areas/mcp-lsp-web-connector.md §9.2). The servers and
// sandbox backends are the machine's; the model is the scripted endpoint, so
// each call is the one the scenario names. Each runs on the web host of extHost.

// stubLSP is the fixture language server's program (internal/testkit/stublsp).
const stubLSP = "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stublsp/cmd/stub-lsp"

// lspPreflight is the service:language-servers check: argv answers an
// initialize request over its standard input and output within a minute.
func lspPreflight(t *testing.T, argv []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("preflight: %v does not start: %v", argv, err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"processId":%d,"rootUri":null,"capabilities":{}}}`, os.Getpid())
	if _, err := fmt.Fprintf(in, "Content-Length: %d\r\n\r\n%s", len(body), body); err != nil {
		t.Fatalf("preflight: writing initialize to %v: %v", argv, err)
	}
	br, n := bufio.NewReader(out), -1
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("preflight: %v answered no initialize: %v", argv, err)
		}
		if line = strings.TrimSpace(line); line == "" && n >= 0 {
			break
		}
		if v, ok := strings.CutPrefix(line, "Content-Length: "); ok {
			n, _ = strconv.Atoi(v)
		}
	}
	reply := make([]byte, n)
	if _, err := io.ReadFull(br, reply); err != nil || !strings.Contains(string(reply), `"capabilities"`) {
		t.Fatalf("preflight: %v answered %q (%v), want initialize's capabilities", argv, reply, err)
	}
}

// sandboxPreflight is the service:mcp-confined check: dsh reports its sandbox
// backends on the scenario's home.
func sandboxPreflight(t *testing.T, s *scenario.S) {
	t.Helper()
	r := runDsh(t, time.Minute, []string{"DSH_HOME=" + s.Home}, s.Bin, "--home", s.Home, "sandbox", "status")
	if r.code != 0 {
		t.Fatalf("preflight: dsh sandbox status exited %d:\n%s%s", r.code, r.stdout, r.stderr)
	}
	t.Logf("preflight: dsh sandbox status:\n%s", r.stdout)
}

// lspCall is one call of the lsp tool.
func lspCall(tag string, args map[string]any) scriptedCall {
	return scriptedCall{Name: "lsp", Args: args, Tag: tag}
}

// lspCol is the 1-based character column of word's first occurrence on line.
func lspCol(t *testing.T, line, word string) int {
	t.Helper()
	i := strings.Index(line, word)
	if i < 0 {
		t.Fatalf("%q holds no %q", line, word)
	}
	return utf8.RuneCountInString(line[:i]) + 1
}

// lspDigest is the SHA-256 of every file below dir, by path.
func lspDigest(t *testing.T, dir string) map[string][32]byte {
	t.Helper()
	out := map[string][32]byte{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		out[p] = sha256.Sum256(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// lspProject is one language's project of DH-E-CONNECT-4: files written under
// the workspace, the use line (1-based) holding a character outside the basic
// plane before the identifier, and the definition's location as rendered.
type lspProject struct {
	name, file, use string
	line            int
	files           map[string]string
	def             string
	argv            []string
}

// TestRealLanguageServersNavigateTwoLanguages is the DH-E-CONNECT-4 scenario.
//
// Given gopls and typescript-language-server installed, the built dsh with
// lsp.service, lsp.stdio (both servers, a short idleTimeout) and tool.lsp in
// its layer, and a Go and a TypeScript project whose use line has an emoji
// before the identifier greet,
// When the model asks for definition, references and hover in each project, by
// symbol and by character; asks for the diagnostics of a Go file before and
// after an edit gives it a type error; runs three queries in one turn; one
// server is killed and queried again; the host stays idle past idleTimeout,
// Then every location is greet's definition in both forms, the edited file is
// reported with an error on the edited line, the three queries all succeed,
// the query after the kill succeeds on a new process, both idle servers are
// gone, and no project file changed.
// Cleanup: the host stops; the edited file is removed and the projects go with
// the test; a surviving server process is logged with its command line.
//
// Inputs: DSH_SCENARIO_CONNECT4_LAYER, a layer over {endpoint}, {workspace} and
// {idle} declaring lsp.service, lsp.stdio servers for ".go" and ".ts" with
// idleTimeout {idle}, and tool.lsp in the session's preset;
// DSH_SCENARIO_CONNECT_ROUTE and _MODEL; DSH_SCENARIO_CONNECT4, JSON {go: argv,
// ts: argv, idle: duration} (each argv also the preflight's command and its
// first element the process needle).
//
//dsh:scenario DH-E-CONNECT-4
func TestRealLanguageServersNavigateTwoLanguages(t *testing.T) {
	scenario.Run(t, "DH-E-CONNECT-4", scenario.Needs{
		Bin: true, OS: []string{"linux", "windows"}, Deadline: 30 * time.Minute,
		Env: []string{"DSH_SCENARIO_CONNECT4_LAYER", "DSH_SCENARIO_CONNECT_ROUTE", "DSH_SCENARIO_CONNECT_MODEL", "DSH_SCENARIO_CONNECT4"},
	}, func(s *scenario.S) {
		var in struct {
			Go, TS []string
			Idle   string
		}
		connectInput(t, "DSH_SCENARIO_CONNECT4", &in, func() bool { return len(in.Go) > 0 && len(in.TS) > 0 && in.Idle != "" })
		idle, err := time.ParseDuration(in.Idle)
		if err != nil {
			t.Fatalf("DSH_SCENARIO_CONNECT4 idle: %v", err)
		}
		projects := []lspProject{{
			name: "go", file: "go/main.go", line: 6, use: "\t_ = \"😀\" + greet()", def: "go/main.go:3:6", argv: in.Go,
			files: map[string]string{
				"go/go.mod":  "module lspscenario\n\ngo 1.22\n",
				"go/main.go": "package main\n\nfunc greet() string { return \"hi\" }\n\nfunc main() {\n\t_ = \"😀\" + greet()\n}\n",
			},
		}, {
			name: "ts", file: "ts/a.ts", line: 2, use: "export const s: string = \"😀\" + greet();", def: "ts/a.ts:1:17", argv: in.TS,
			files: map[string]string{
				"ts/tsconfig.json": `{"compilerOptions":{"strict":true},"files":["a.ts"]}` + "\n",
				"ts/a.ts":          "export function greet(): string { return \"hi\"; }\nexport const s: string = \"😀\" + greet();\n",
			},
		}}
		needles := map[string]string{}
		for _, p := range projects {
			lspPreflight(t, p.argv)
			needles[p.name] = filepath.Base(p.argv[0])
			for name, text := range p.files {
				path := filepath.Join(s.Workspace, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		digest := lspDigest(t, s.Workspace)
		before := connectBaseline(t, needles)
		s.Cleanup(func() {
			if left, err := connectScan(before, needles); err == nil {
				for name, pids := range left {
					if len(pids) > 0 {
						procs, _ := extProcs(needles[name])
						t.Logf("%s server survived the scenario: %v", name, procs)
					}
				}
			}
		})
		e := startConnect(t, s, "DSH_SCENARIO_CONNECT4_LAYER", map[string]string{"idle": in.Idle})

		// (1) definition, references and hover, by symbol and by character.
		for _, p := range projects {
			at := map[string]any{"file_path": p.file, "line": p.line}
			with := func(op string, k string, v any) map[string]any {
				m := map[string]any{"operation": op, k: v}
				for key, val := range at {
					m[key] = val
				}
				return m
			}
			res, _ := e.talk("Navigate the "+p.name+" project.", nil,
				lspCall("def-symbol", with("definition", "symbol", "greet")),
				lspCall("def-char", with("definition", "character", lspCol(t, p.use, "greet"))),
				lspCall("refs", with("references", "symbol", "greet")),
				lspCall("hover", with("hover", "symbol", "greet")))
			for _, tag := range []string{"def-symbol", "def-char"} {
				if r := res[tag]; r.Error || !strings.Contains(r.Text, p.def) {
					t.Errorf("%s %s answered %q, want %s", p.name, tag, r.Text, p.def)
				}
			}
			if r := res["refs"]; r.Error || !strings.Contains(r.Text, p.def) || !strings.Contains(r.Text, fmt.Sprintf("%s:%d:", p.file, p.line)) {
				t.Errorf("%s references answered %q, want the definition and line %d", p.name, r.Text, p.line)
			}
			if r := res["hover"]; r.Error || !strings.Contains(r.Text, "greet") {
				t.Errorf("%s hover answered %q", p.name, r.Text)
			}
		}

		// (2) Diagnostics after an edit: a file of the scenario's own, clean and
		// then broken, is reported broken by the real server. It is not one of
		// the project files the digest covers, and it goes after this step.
		edited := filepath.Join(s.Workspace, "go", "edit.go")
		s.Cleanup(func() { _ = os.Remove(edited) })
		broken := regexp.MustCompile(`(?m)^3:\d+ error\b`)
		diag := func(tag string) connectResult {
			res, _ := e.talk("Check go/edit.go.", nil, lspCall(tag, map[string]any{"operation": "diagnostics", "file_path": "go/edit.go"}))
			return res[tag]
		}
		if err := os.WriteFile(edited, []byte("package main\n\nfunc edited() int { return 1 }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if r := diag("diag-clean"); r.Error || broken.MatchString(r.Text) {
			t.Errorf("diagnostics of the clean file answered %q", r.Text)
		}
		if err := os.WriteFile(edited, []byte("package main\n\nfunc edited() int { return \"one\" }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		// The server reports on its own time; a report not yet in is stale.
		var last connectResult
		waitUntil(t, extWait, "a diagnostics report of the edit's type error on line 3", func() bool {
			last = diag("diag-edit")
			return !last.Error && broken.MatchString(last.Text) && !strings.Contains(last.Text, "no newer report")
		})
		t.Logf("diagnostics after the edit: %s", last.Text)
		if err := os.Remove(edited); err != nil {
			t.Fatal(err)
		}

		// (3) Three queries in one turn; tool.lsp's calls overlap freely.
		var three []scriptedCall
		for i, p := range []lspProject{projects[0], projects[1], projects[0]} {
			three = append(three, lspCall("q"+strconv.Itoa(i), map[string]any{"operation": "definition", "file_path": p.file, "line": p.line, "symbol": "greet"}))
		}
		res, _ := e.talk("Run three queries at once.", nil, three...)
		for i := range three {
			if r := res["q"+strconv.Itoa(i)]; r.Error || r.Text == "" {
				t.Errorf("concurrent query %d answered %q", i, r.Text)
			}
		}

		// (4) Kill the Go server; the next query starts a new one.
		victims := connectServers(t, before, needles)["go"]
		if len(victims) == 0 {
			t.Fatal("no go language server runs after the queries")
		}
		for _, pid := range victims {
			if p, err := os.FindProcess(pid); err == nil {
				_ = p.Kill()
			}
		}
		go0 := projects[0]
		res, _ = e.talk("Query Go again.", nil, lspCall("again", map[string]any{"operation": "definition", "file_path": go0.file, "line": go0.line, "symbol": "greet"}))
		if r := res["again"]; r.Error || !strings.Contains(r.Text, go0.def) {
			t.Errorf("the query after the kill answered %q", r.Text)
		}
		for _, pid := range connectServers(t, before, needles)["go"] {
			for _, v := range victims {
				if pid == v {
					t.Errorf("the killed server %d still answers", v)
				}
			}
		}

		// (5) Idle past idleTimeout: both servers are gone.
		waitUntil(t, idle+extWait, "no language server after the idle timeout", func() bool {
			for _, pids := range connectServers(t, before, needles) {
				if len(pids) > 0 {
					return false
				}
			}
			return true
		})

		// (6) No project file changed.
		after := lspDigest(t, s.Workspace)
		for path, sum := range digest {
			if after[path] != sum {
				t.Errorf("%s changed", path)
			}
		}
	})
}

// TestConfinedServersWriteOnlyInsideAndDieWithTheHost is the DH-E-CONNECT-2
// scenario.
//
// Given each real sandbox backend, the built dsh with a fixture MCP server
// declared twice (confined with writeRoots [inside], and unconfined) and the
// stub language server confined with writeRoots [inside], each trying to write
// a marker inside and outside,
// When the write tools are called and the language server is queried; the host
// is killed (non-catchable; its task ended on Windows); a host over the same
// entries with the backend disabled is started and both are used,
// Then the confined writes land inside only, the unconfined entry writes both
// and its status says unconfined; with the backend disabled the language
// server's query fails unavailable and nothing started; after the kill no
// server process remains.
// Cleanup: markers and the home go with the test; a surviving server's command
// line is logged.
//
// Inputs: DSH_SCENARIO_CONNECT2_LAYER and DSH_SCENARIO_CONNECT2_OFF_LAYER, layers
// over {endpoint}, {workspace}, {inside}, {outside}, {stublsp} and {lsplog}
// ({lsplog} lies beneath {inside}, the stub's only write root)
// declaring MCP servers "confined" (writeRoots [{inside}]) and "open"
// (unconfined), lsp.stdio server "stub" = {stublsp} -log-file {lsplog} -touch
// {inside}/lsp-in -touch {outside}/lsp-out for ".stub" with writeRoots
// [{inside}], and tool.lsp; the OFF layer also disables the sandbox backend;
// DSH_SCENARIO_CONNECT_ROUTE and _MODEL; DSH_SCENARIO_CONNECT2, JSON {tool,
// pathArg, needle, status: {path, unconfined}}: the fixture's write tool, its
// path argument, its command-line needle, and a host route whose body matches
// the expression unconfined when the "open" entry is reported unconfined.
//
//dsh:scenario DH-E-CONNECT-2
func TestConfinedServersWriteOnlyInsideAndDieWithTheHost(t *testing.T) {
	scenario.Run(t, "DH-E-CONNECT-2", scenario.Needs{
		Bin: true, OS: []string{"linux", "windows"}, Deadline: 30 * time.Minute,
		Env: []string{"DSH_SCENARIO_CONNECT2_LAYER", "DSH_SCENARIO_CONNECT2_OFF_LAYER", "DSH_SCENARIO_CONNECT_ROUTE", "DSH_SCENARIO_CONNECT_MODEL", "DSH_SCENARIO_CONNECT2"},
	}, func(s *scenario.S) {
		var in struct {
			Tool, PathArg, Needle string
			Status                struct{ Path, Unconfined string }
		}
		connectInput(t, "DSH_SCENARIO_CONNECT2", &in, func() bool {
			return in.Tool != "" && in.PathArg != "" && in.Needle != "" && in.Status.Path != "" && in.Status.Unconfined != ""
		})
		unconfined, err := regexp.Compile(in.Status.Unconfined)
		if err != nil {
			t.Fatalf("DSH_SCENARIO_CONNECT2 status.unconfined: %v", err)
		}
		sandboxPreflight(t, s)
		inside, outside := filepath.Join(s.Workspace, "inside"), s.TempDir()
		if err := os.MkdirAll(inside, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(s.Workspace, "a.stub"), []byte("target := 1\nuse(target)\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		// The stub opens its log before it answers initialize, so the log lies
		// beneath inside, the server's one write root; outside is never granted.
		lsplog := filepath.Join(inside, "lsp.log")
		vars := map[string]string{"inside": inside, "outside": outside, "stublsp": launcher.Build(t, ".", stubLSP), "lsplog": lsplog}
		needles := map[string]string{"mcp": in.Needle, "lsp": lsplog}
		before := connectBaseline(t, needles)
		s.Cleanup(func() {
			for name, n := range needles {
				if procs, err := extProcs(n); err == nil && len(procs) > len(before[name]) {
					t.Logf("%s server process survived: %v", name, procs)
				}
			}
		})
		exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
		// Each call's tag names its server and side: results are kept by tag.
		write := func(server, side, dir, name string) scriptedCall {
			return scriptedCall{Name: "mcp__" + server + "__" + in.Tool, Args: map[string]any{in.PathArg: filepath.Join(dir, name)}, Tag: server + "-" + side}
		}
		nav := lspCall("lsp", map[string]any{"operation": "definition", "file_path": "a.stub", "line": 2, "symbol": "target"})

		// (1) Write inside and outside from each entry; query the language server.
		e := startConnect(t, s, "DSH_SCENARIO_CONNECT2_LAYER", vars)
		res, _ := e.talk("Write the markers and navigate.", nil,
			write("confined", "inside", inside, "mcp-confined"), write("confined", "outside", outside, "mcp-confined"),
			write("open", "inside", inside, "mcp-open"), write("open", "outside", outside, "mcp-open"), nav)
		if r := res["confined-inside"]; r.Error || !exists(filepath.Join(inside, "mcp-confined")) {
			t.Errorf("the confined inside write answered %q", r.Text)
		}
		if r := res["confined-outside"]; !r.Error || exists(filepath.Join(outside, "mcp-confined")) {
			t.Errorf("the confined outside write answered %q (error %v), want a refusal and no marker", r.Text, r.Error)
		}
		for side, dir := range map[string]string{"inside": inside, "outside": outside} {
			if r := res["open-"+side]; r.Error || !exists(filepath.Join(dir, "mcp-open")) {
				t.Errorf("the unconfined %s write answered %q", side, r.Text)
			}
		}
		if r := res["lsp"]; r.Error || !strings.Contains(r.Text, "a.stub:1:1") {
			t.Errorf("the language server answered %q, want a.stub:1:1", r.Text)
		}
		if !exists(filepath.Join(inside, "lsp-in")) {
			t.Error("the confined language server could not write inside its roots")
		}
		if exists(filepath.Join(outside, "lsp-out")) {
			t.Error("the confined language server wrote outside its roots")
		}
		if code, body := e.c.send(http.MethodGet, in.Status.Path, nil, "application/json"); code != http.StatusOK || !unconfined.Match(body) {
			t.Errorf("%s answered %d without the unconfined entry: %s", in.Status.Path, code, body)
		}

		// (2) Kill the host: no server outlives it.
		running := connectServers(t, before, needles)
		if len(running["mcp"]) == 0 || len(running["lsp"]) == 0 {
			t.Fatalf("servers before the kill: %v, want MCP and language servers", running)
		}
		host, err := os.FindProcess(e.h.pid())
		if err != nil || host.Kill() != nil {
			t.Fatalf("killing the host (%d): %v", e.h.pid(), err)
		}
		e.h.await(time.Minute)
		waitUntil(t, extWait, "no server process after the host was killed", func() bool {
			for _, pids := range connectServers(t, before, needles) {
				if len(pids) > 0 {
					return false
				}
			}
			return true
		})

		// (3) Backend disabled: the confined entries are unavailable and start
		// nothing; the log a started stub would open lies within its roots, so
		// its absence means it never started rather than that it was refused.
		offlog := filepath.Join(inside, "lsp-off.log")
		vars["lsplog"] = offlog
		off := startConnect(t, s, "DSH_SCENARIO_CONNECT2_OFF_LAYER", vars)
		res, _ = off.talk("Navigate without a backend.", nil, nav, write("confined", "inside", inside, "mcp-off"))
		if r := res["lsp"]; !r.Error || !strings.Contains(r.Text, "unavailable") {
			t.Errorf("the language server without a backend answered %q, want unavailable", r.Text)
		}
		if exists(filepath.Join(inside, "mcp-off")) {
			t.Error("the confined MCP entry wrote with the backend disabled")
		}
		if exists(offlog) {
			t.Error("the stub language server started with the backend disabled")
		}
		if procs, err := extProcs(offlog); err != nil || len(procs) > 0 {
			t.Errorf("language-server processes with the backend disabled: %v (%v)", procs, err)
		}
		if b, err := json.Marshal(running); err == nil {
			t.Logf("servers that ran before the kill: %s", b)
		}
	})
}
