package builtin_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
)

// releaseHome is the environment of a release dsh run with every home at dir's
// subdirectories (so two runs share DSH_HOME) and no model key.
func releaseHome(dir string, extra ...string) []string {
	var env []string
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "CLAUDE_CONFIG_DIR", "COPILOT_HOME", "DSH_HOME"} {
		env = append(env, name+"="+filepath.Join(dir, strings.ToLower(name)))
	}
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "OPENAI_API_KEY", "GH_TOKEN", "GITHUB_TOKEN", "COPILOT_GITHUB_TOKEN"} {
		env = append(env, name+"=")
	}
	return append(env, extra...)
}

// headlessRun runs the release `dsh --layer layer headless --json args...` in
// workdir with env and returns its exit code and output.
func headlessRun(t *testing.T, workdir, layer string, env []string, args ...string) (int, string) {
	t.Helper()
	h, err := launcher.Run(t, releaseWithin, launcher.Program{
		Argv: append([]string{dshbin.Path(t), "--layer", layer, "headless", "--json"}, args...),
		Dir:  workdir, Env: env, MaxOutput: 4 << 20,
	})
	out := h.Stdout.String() + h.Stderr.String()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return h.Process.ExitCode(), out
}

// jsonQuote is s as a JSON string, which is also a YAML scalar.
func jsonQuote(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// writeFile writes text to p, creating its directory.
func writeFile(t *testing.T, p, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// replayScenario writes an authored one-reply scenario (a text answer, no tool
// call) under dir and returns its path.
func replayScenario(t *testing.T, dir string) string {
	t.Helper()
	sc := filepath.Join(dir, "scenario")
	writeFile(t, filepath.Join(sc, "scenario.json"), `{"profile":"headless","input":"hello","recording":"authored","route":"replay","model":"replay"}`+"\n")
	writeFile(t, filepath.Join(sc, "session.jsonl"),
		`{"dsh_export":1,"session":{"id":"<session:1>","created_at":"<time>","cwd":"<workspace>","preset":"standard"},"inherited":0}`+"\n"+
			`{"seq":0,"time":"<time>","type":"assistant/message","pv":4,"op":1,"data":"{\"message\":{\"blocks\":[{\"kind\":\"text\",\"text\":{\"text\":\"noted\"}}],\"id\":\"<msg:1>\",\"role\":\"assistant\"},\"request_digest\":\"<digest:1>\",\"served_by\":\"replay\"}"}`+"\n")
	return sc
}

// replayLayer writes the test layer of one release run: llm.replay over
// scenario writing its requests to requests, selected by cli.headless, and the
// standard preset's fs.tools and shellexec.tools removed (bundles/headless.yml's
// null-merge form), so the agent has no tool and the one reply ends the turn.
func replayLayer(t *testing.T, dir, scenario, requests string) string {
	t.Helper()
	text := fmt.Sprintf(`- insert:
    - id: replay
      name: llm.replay
      config:
        scenario: %s
        requests: %s
        route: replay
        model: replay
- id: cli.headless
  name: cli.headless
  merge:
    route: replay
    model: replay
- id: preset.standard
  name: agent.preset
  merge:
    children:
      shellexec.tools: null
      fs.tools: null
`, jsonQuote(t, scenario), jsonQuote(t, requests))
	p := filepath.Join(dir, "layer.yml")
	writeFile(t, p, text)
	return p
}

// readRequest is requests/000.json of a run.
func readRequest(t *testing.T, requests string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(requests, "000.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// resultSession is the session id of a --json run's run/result line.
func resultSession(t *testing.T, out string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		var r struct{ Type, Session string }
		if json.Unmarshal([]byte(line), &r) == nil && r.Type == "run/result" && r.Session != "" {
			return r.Session
		}
	}
	t.Fatalf("no run/result line:\n%s", out)
	return ""
}

// K13, G6 of DSH-M2-GAPS: a dsh built with no tags sends the working
// directory's AGENTS.md in an <instructions> block, and a resumed session sends
// the edited text. headless runs one task per process, so each turn is its own
// run with its own requests directory: requests1/000.json is turn one's,
// requests2/000.json turn two's (the plan's 000.json and 001.json).
func TestReleaseInstructionFilesReachTheModel(t *testing.T) {
	root := t.TempDir()
	workdir := filepath.Join(root, "work")
	writeFile(t, filepath.Join(workdir, "AGENTS.md"), "T1: always answer in haiku.\n")
	env := releaseHome(root)
	sc := replayScenario(t, root)

	req1 := filepath.Join(root, "requests1")
	writeFile(t, filepath.Join(req1, ".keep"), "")
	code, out := headlessRun(t, workdir, replayLayer(t, filepath.Join(root, "l1"), sc, req1), env, "hello")
	if code != 0 {
		t.Fatalf("turn one: exit %d:\n%s", code, out)
	}
	if strings.Contains(out, "agentpreset/") {
		t.Fatalf("turn one: the standard revision is not usable:\n%s", out)
	}
	id := resultSession(t, out)
	if r := readRequest(t, req1); !strings.Contains(r, "<instructions>") || !strings.Contains(r, "T1: always answer in haiku.") {
		t.Fatalf("turn one's request lacks the AGENTS.md block:\n%s", r)
	}

	writeFile(t, filepath.Join(workdir, "AGENTS.md"), "T2: answer in prose.\n")
	req2 := filepath.Join(root, "requests2")
	writeFile(t, filepath.Join(req2, ".keep"), "")
	code, out = headlessRun(t, workdir, replayLayer(t, filepath.Join(root, "l2"), sc, req2), env, "--session", id, "again")
	if code != 0 {
		t.Fatalf("turn two: exit %d:\n%s", code, out)
	}
	if r := readRequest(t, req2); !strings.Contains(r, "T2: answer in prose.") {
		t.Fatalf("turn two's request lacks the edited AGENTS.md:\n%s", r)
	}
}

// K13: with no instruction file in the workdir or the user homes the request
// has no <instructions> block and the turn succeeds.
func TestReleaseNoInstructionFileNoBlock(t *testing.T) {
	root := t.TempDir()
	workdir := filepath.Join(root, "work")
	writeFile(t, filepath.Join(workdir, "README.md"), "no instructions here\n")
	req := filepath.Join(root, "requests")
	writeFile(t, filepath.Join(req, ".keep"), "")
	code, out := headlessRun(t, workdir, replayLayer(t, root, replayScenario(t, root), req), releaseHome(root), "hello")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if r := readRequest(t, req); strings.Contains(r, "<instructions>") {
		t.Fatalf("the request carries an instructions block:\n%s", r)
	}
}

// K13 (shared with Stage 2.2): against the release catalogue the shipped
// standard preset resolves persona and context.instructions, and its only
// issues are the pre-existing unbuilt fs.tools and shellexec.tools children, so
// a change to the shipped defaults shows here.
func TestReleaseStandardPresetChildren(t *testing.T) {
	std, err := agentpreset.Shipped(agentpreset.Standard)
	if err != nil {
		t.Fatal(err)
	}
	cat, err := builtin.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, is := range agentpreset.Validate(agentpreset.Config{Default: std.ID}, []agentpreset.Declaration{std}, cat) {
		got = append(got, fmt.Sprint(is))
	}
	text := strings.Join(got, "\n")
	for _, child := range []string{"persona", builtin.InstructionsName} {
		if strings.Contains(text, "children."+child+":") {
			t.Errorf("standard's %s child has an issue:\n%s", child, text)
		}
	}
	if len(got) != 2 || !strings.Contains(text, "children.fs.tools:") || !strings.Contains(text, "children.shellexec.tools:") {
		t.Errorf("standard's issues = %q, want exactly the unbuilt fs.tools and shellexec.tools", got)
	}
}
