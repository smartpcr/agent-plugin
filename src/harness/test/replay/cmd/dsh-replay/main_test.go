//go:build replay

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	llmreplay "github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/claudestandin/standin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
)

func TestMain(m *testing.M) { dshbin.Main(m) }

// The scenario runner's canonical templates, as the package doc pins them.
const (
	recordTemplate = "dsh-replay record --bin {bin} --scenario {scenario} --home {home} --workspace {workspace} --route {route} --model {model}"
	replayTemplate = "dsh-replay replay --bin {bin} --scenario {scenario} --home {home} --workspace {workspace}"
)

// expand splits template into its argv and fills each placeholder from vals.
func expand(t *testing.T, template string, vals map[string]string) []string {
	t.Helper()
	argv := strings.Fields(template)
	for i, a := range argv {
		if strings.HasPrefix(a, "{") {
			v, ok := vals[strings.Trim(a, "{}")]
			if !ok {
				t.Fatalf("no value for %s", a)
			}
			argv[i] = v
		}
	}
	if argv[0] != "dsh-replay" {
		t.Fatalf("template %q does not run the front", template)
	}
	return argv[1:]
}

// copyScenario copies the scenario directory at src into a temp directory.
func copyScenario(t *testing.T, src string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), filepath.Base(src))
	if err := llmreplay.CopyTree(src, dst); err != nil {
		t.Fatal(err)
	}
	return dst
}

// front runs the front on args and returns its status and output.
func front(args []string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// recordWith expands the record template for the copy at scenario, run with the
// release dsh and claude-standin playing text.jsonl (tool-ran.jsonl is the
// client-contract violation dsh refuses, so it records nothing).
func recordWith(t *testing.T, scenario string) []string {
	t.Helper()
	bin := dshbin.Path(t)
	program := dshbin.Program(t, "./internal/testkit/claudestandin/cmd/claude-standin", "e2e")
	fixture, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "internal", "llm", "provider", "claudecode", "testdata", "text.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(standin.FixtureEnv, fixture)
	m, err := llmreplay.ReadScenario(scenario)
	if err != nil {
		t.Fatal(err)
	}
	args := expand(t, recordTemplate, map[string]string{
		"bin": bin, "scenario": scenario, "home": t.TempDir(), "workspace": filepath.Join(t.TempDir(), "ws"),
		"route": m.Route, "model": m.Model,
	})
	return append(args, "--program", program)
}

// TestTemplatesRunTheFront (K7): the two canonical TOOLCHAIN-1 templates run
// this front. The record template, with the release dsh and claude-standin as
// its --program, writes the seed's first recording and oracles into the copy;
// the replay template then replays that recording keyless against them, and the
// committed rehearsal scenario too.
func TestTemplatesRunTheFront(t *testing.T) {
	seed := copyScenario(t, filepath.Join("..", "..", "testdata", "toolchain-1"))
	code, out, errOut := front(recordWith(t, seed))
	if code != exitOK || !strings.Contains(out, "toolchain-1 executed") {
		t.Fatalf("record = %d:\n%s%s", code, out, errOut)
	}
	for _, name := range []string{"session.jsonl", "log.expected.jsonl", "requests.expected", "scenario.json", "workspace"} {
		if _, err := os.Stat(filepath.Join(seed, name)); err != nil {
			t.Errorf("the recorded copy lacks %s: %v", name, err)
		}
	}
	left, err := filepath.Glob(filepath.Join(filepath.Dir(seed), ".*"))
	if err != nil || len(left) > 0 {
		t.Errorf("record left %v (%v)", left, err)
	}

	bin := dshbin.Path(t)
	for _, dir := range []string{seed, copyScenario(t, filepath.Join("..", "..", "..", "..", "internal", "testkit", "scenarios", "testdata", "rehearsal-replay"))} {
		t.Setenv("ANTHROPIC_API_KEY", "planted-front-key")
		args := expand(t, replayTemplate, map[string]string{"bin": bin, "scenario": dir, "home": t.TempDir(), "workspace": filepath.Join(t.TempDir(), "ws")})
		code, out, errOut := front(args)
		if want := filepath.Base(dir) + " executed"; code != exitOK || !strings.Contains(out, want) {
			t.Errorf("replay of %s = %d:\n%s%s", dir, code, out, errOut)
		}
	}
}

// TestRecordPublishesOnlyAfterTheComparison (K7): a recording whose workspace
// differs from workspace.expected exits 1 and leaves the scenario as it was.
func TestRecordPublishesOnlyAfterTheComparison(t *testing.T) {
	seed := copyScenario(t, filepath.Join("..", "..", "testdata", "toolchain-1"))
	want := filepath.Join(seed, "workspace.expected")
	if err := os.MkdirAll(want, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(want, "README.md"), []byte("not what the run leaves\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := front(recordWith(t, seed))
	if code != exitFailed || !strings.Contains(errOut, "toolchain-1 failed: recorded workspace") {
		t.Fatalf("record = %d, want %d:\n%s%s", code, exitFailed, out, errOut)
	}
	entries, err := os.ReadDir(seed)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if got := strings.Join(names, " "); got != "scenario.json workspace workspace.expected" {
		t.Errorf("the scenario holds %s after a failed record", got)
	}
	left, err := filepath.Glob(filepath.Join(filepath.Dir(seed), ".*"))
	if err != nil || len(left) > 0 {
		t.Errorf("record left %v (%v)", left, err)
	}
}

// TestFrontUsage: an unknown verb, a missing flag and a record flag on replay
// are usage errors (2).
func TestFrontUsage(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"play", "--bin", "b"},
		{"replay", "--bin", "b", "--scenario", "s", "--home", "h"},
		{"replay", "--bin", "b", "--scenario", "s", "--home", "h", "--workspace", "w", "--program", "p"},
	} {
		if code, out, errOut := front(args); code != exitUsage {
			t.Errorf("%q = %d, want %d:\n%s%s", args, code, exitUsage, out, errOut)
		}
	}
}
