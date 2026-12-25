package builtin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// programLayer mounts the script-calling mode on the standard preset, the way
// optional.yml says a layer adds it (program.mode is off by default). No release
// profile mounts a shell yet (DSH-M2-GAPS R-10: shellexec.tools is built only
// with testhook), so the layer also inserts the testhook shell registry and the
// real shell tools over sandbox.local and gives standard the file and shell
// tools; sandbox.policy is opened as in the uiconv scenario, since the hosting
// call's endpoint, not the confinement, is under test.
func programLayer(t *testing.T) string {
	q := strconv.Quote
	return "- insert:\n" +
		"    - id: sandbox.local\n      name: sandbox.local\n      config:\n        canaryDir: " + q(t.TempDir()) + "\n" +
		"    - id: shells\n      name: shellexec.testkit-shells\n" +
		"    - id: shellexec.tools\n      name: shellexec.tools\n" +
		"- id: sandbox.policy\n  merge:\n    defaultMode: danger-full-access\n" +
		"- id: preset.standard\n  name: agent.preset\n  merge:\n    children:\n" +
		"      fs.tools: {}\n      shellexec.tools: {}\n      program.mode: {}\n"
}

// programNote is the workspace file the script reads back through the endpoint.
const programNote = "read through the tool endpoint\n"

// programScenario writes a keyless replay scenario whose one turn runs the
// lane's shell tool (pwsh on Windows, bash elsewhere) with a script that calls
// `dsh tool call read` and then `dsh tool list`, and then ends the turn. The
// digests are placeholders, so the replay does not pin the request bytes; the
// test checks what the run sent from its log.
func programScenario(t *testing.T) (dir, shell string) {
	t.Helper()
	shell, command := "bash", "dsh tool call read --arg file_path=note.txt --text || exit $?\ndsh tool list"
	if runtime.GOOS == "windows" {
		shell = "pwsh"
		command = "dsh tool call read --arg file_path=note.txt --text\nif ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }\ndsh tool list\nexit $LASTEXITCODE"
	}
	dir = filepath.Join(t.TempDir(), "program-replay")
	ws := filepath.Join(dir, replay.WorkspaceDir)
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "note.txt"), []byte(programNote), 0o600); err != nil {
		t.Fatal(err)
	}
	scenario := `{"profile":"headless","input":"read the note from a script","recording":"authored","route":"replay","model":"replay"}`
	if err := os.WriteFile(filepath.Join(dir, replay.ScenarioFile), []byte(scenario), 0o600); err != nil {
		t.Fatal(err)
	}
	line := func(typ string, data any) string {
		d, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(map[string]any{"type": typ, "pv": 4, "data": string(d)})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	text := func(s string) map[string]any {
		return map[string]any{"kind": "text", "text": map[string]any{"text": s}}
	}
	lines := []string{
		`{"dsh_export":1,"session":{"id":"<session:1>","created_at":"<time>","cwd":"<workspace>","preset":"standard"},"inherited":0}`,
		line("assistant/message", map[string]any{
			"request_digest": "<digest:1>",
			"usage":          map[string]any{"input": 10, "output": 5},
			"message": map[string]any{"id": "<msg:1>", "role": "assistant", "blocks": []any{
				text("I will read the note from a script."),
				map[string]any{"kind": "tool_use", "tool_use": map[string]any{"id": "<call:1>", "name": shell, "args": map[string]any{"command": command}}},
			}},
		}),
		line("assistant/message", map[string]any{
			"request_digest": "<digest:2>",
			"usage":          map[string]any{"input": 20, "output": 4},
			"message":        map[string]any{"id": "<msg:2>", "role": "assistant", "blocks": []any{text("The script read the note.")}},
		}),
	}
	if err := os.WriteFile(filepath.Join(dir, replay.SessionFile), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, shell
}

// TestReleaseProgramModeRunsDshTool (TC-10, DH-T-TOOLS-10, Stage 3.2): the
// release dsh headless on a temp home, with a layer adding program.mode to the
// standard preset, replays a turn whose shell script runs this dsh's own `dsh
// tool call read` and `dsh tool list`. The run exits 0; the step's system
// message carries the program section; the shell result holds the file's
// contents and the listed tools; the hosting call leaves exactly one
// tool/endpoint-call, the read; and the token is in no exported event.
//
//dsh:test DH-T-TOOLS-10
func TestReleaseProgramModeRunsDshTool(t *testing.T) {
	bin := dshbin.Path(t, "testhook")
	dir, shell := programScenario(t)
	layer := filepath.Join(t.TempDir(), "program-mode.yml")
	if err := os.WriteFile(layer, []byte(programLayer(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	// The script runs `dsh`: this very binary, first on PATH under that name.
	path := t.TempDir()
	self, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "dsh"+filepath.Ext(bin)), self, 0o700); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + path + string(os.PathListSeparator) + os.Getenv("PATH")}
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "OPENAI_API_KEY", "DSH_TOOL_ENDPOINT", "DSH_TOOL_TOKEN"} {
		env = append(env, name+"=")
	}
	h, root := repeatStart(t, launchLimit, func() (*launcher.Host, string) {
		root := temphome.New(t).Root()
		h, err := launcher.Run(t, releaseWithin, launcher.Program{
			Argv:      []string{bin, "--home", root, "--layer", layer, "headless", "--json", "--replay", dir},
			Dir:       t.TempDir(),
			Env:       env,
			MaxOutput: 4 << 20,
		})
		if err != nil {
			t.Fatalf("%v\nstdout:\n%s\nstderr:\n%s", err, h.Stdout.String(), h.Stderr.String())
		}
		return h, root
	})
	out, errOut := h.Stdout.String(), h.Stderr.String()
	if code := h.Process.ExitCode(); code != 0 {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var res struct{ Type, Session string }
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil || res.Type != "run/result" || res.Session == "" {
		t.Fatalf("the last stdout line is not a run/result (%v):\n%s", err, out)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, err := sqlite.Open(ctx, home.New(root).DB())
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	err = st.Export(ctx, &log, res.Session, sqlite.ExportOptions{})
	if cerr := st.Close(ctx); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
	var section, result bool
	var endpoint []string
	for _, l := range strings.Split(strings.TrimSpace(log.String()), "\n") {
		var ev struct{ Type, Data string }
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			t.Fatalf("export line %q: %v", l, err)
		}
		switch ev.Type {
		case "system/message":
			section = section || strings.Contains(ev.Data, "Calling tools from a script")
		case "tool/endpoint-call":
			endpoint = append(endpoint, ev.Data)
		case "tool/result":
			var d struct {
				IsError bool `json:"is_error"`
			}
			if err := json.Unmarshal([]byte(ev.Data), &d); err != nil {
				t.Fatal(err)
			}
			if d.IsError {
				t.Errorf("the %s call failed: %s", shell, ev.Data)
			}
			result = strings.Contains(ev.Data, strings.TrimSpace(programNote)) && strings.Contains(ev.Data, "glob")
		}
		if strings.Contains(l, "DSH_TOOL_TOKEN=") {
			t.Errorf("an exported event holds the token variable: %s", l)
		}
	}
	if !section {
		t.Errorf("no system message carries the program section:\n%s", log.String())
	}
	if !result {
		t.Errorf("the %s result lacks the note or the tool list:\n%s", shell, log.String())
	}
	if len(endpoint) != 1 || !strings.Contains(endpoint[0], `\"read\"`) && !strings.Contains(endpoint[0], `"read"`) {
		t.Errorf("want exactly one tool/endpoint-call, for read; got %d:\n%s", len(endpoint), strings.Join(endpoint, "\n"))
	}
}
