//go:build replay

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	llmreplay "github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/claudestandin/standin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fixture"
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

// rehearsal is a copy of the committed rehearsal scenario with edit applied to
// its session.jsonl lines and its manifest text.
func rehearsal(t *testing.T, session func([]string) []string, manifest func(string) string) string {
	t.Helper()
	dir := copyScenario(t, filepath.Join("..", "..", "..", "..", "internal", "testkit", "scenarios", "testdata", "rehearsal-replay"))
	edit := func(name string, fn func(string) string) {
		p := filepath.Join(dir, name)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(fn(string(b))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if session != nil {
		edit("session.jsonl", func(s string) string {
			return strings.Join(session(strings.Split(strings.TrimRight(s, "\n"), "\n")), "\n") + "\n"
		})
	}
	if manifest != nil {
		edit("scenario.json", manifest)
	}
	return dir
}

// failsKeeping runs the front's replay and refresh on dir and asserts each
// exits 1 naming want and leaves every file of dir as it was.
func failsKeeping(t *testing.T, dir, home, want string) {
	t.Helper()
	before, err := fixture.Tree(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"replay", "refresh"} {
		args := []string{verb, "--bin", dshbin.Path(t), "--scenario", dir, "--home", home, "--workspace", filepath.Join(t.TempDir(), "ws")}
		code, out, errOut := front(args)
		if code != exitFailed || !strings.Contains(errOut, want) || strings.Contains(out, "executed") {
			t.Errorf("%s = %d, want %d naming %q:\n%s%s", verb, code, exitFailed, want, out, errOut)
		}
		after, err := fixture.Tree(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(after) != len(before) {
			t.Errorf("%s changed the scenario's files: %d, then %d", verb, len(before), len(after))
		}
		for name, b := range before {
			if !bytes.Equal(after[name], b) {
				t.Errorf("a failed %s rewrote %s", verb, name)
			}
		}
	}
}

// TestPlayFailsClosed (INV-G4): with a home whose user layer serves the
// scenario's route through a live Claude Code client, replay and refresh exit 1
// before any input reaches it, whether llm.replay cannot register the route or
// cannot load the recording, and write nothing.
func TestPlayFailsClosed(t *testing.T) {
	program := dshbin.Program(t, "./internal/testkit/claudestandin/cmd/claude-standin", "e2e")
	record := t.TempDir()
	t.Setenv(standin.RecordEnv, record)
	root := t.TempDir()
	if err := home.Ensure(home.New(root)); err != nil {
		t.Fatal(err)
	}
	layer, err := json.Marshal([]any{
		map[string]any{"insert": []any{map[string]any{"id": "claude", "name": "llm.claude-code", "config": map[string]any{"program": program, "models": []string{"replay"}}}}},
		map[string]any{"id": "cli.headless", "name": "cli.headless", "merge": map[string]any{"route": "claude-code", "model": "replay"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home.New(root).Config(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home.New(root).Config(), "layer.yml"), layer, 0o600); err != nil {
		t.Fatal(err)
	}
	onClaude := func(s string) string { return strings.Replace(s, `"route":"replay"`, `"route":"claude-code"`, 1) }
	noLiveInput := func(t *testing.T) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(record, "seen.json")); err == nil {
			t.Fatal("the live client received the replay's input")
		}
	}
	t.Run("invalid recording", func(t *testing.T) {
		failsKeeping(t, rehearsal(t, func(lines []string) []string {
			return []string{lines[0], `{"seq":0,"type":"assistant/message","data":"{}"}`}
		}, onClaude), root, "llm.replay")
		noLiveInput(t)
	})
	// Whichever registers the route first, the run is served by llm.replay or
	// fails closed naming it; the live client never runs. refresh goes first, so
	// a replay served by llm.replay meets oracles of its own route.
	t.Run("route held by the live client", func(t *testing.T) {
		dir := rehearsal(t, nil, onClaude)
		for _, verb := range []string{"refresh", "replay"} {
			code, out, errOut := front([]string{verb, "--bin", dshbin.Path(t), "--scenario", dir, "--home", root, "--workspace", filepath.Join(t.TempDir(), "ws")})
			if !(code == exitFailed && strings.Contains(errOut, "llm.replay")) && code != exitOK {
				t.Errorf("%s = %d, want 1 naming llm.replay or 0:\n%s%s", verb, code, out, errOut)
			}
		}
		noLiveInput(t)
	})
}

// TestPlayRejectsUnconsumedScript (replay/unconsumed): a recording with a third
// reply the run never asks for fails replay and refresh with exit 1, and the
// failed refresh keeps the three-reply recording and the oracles.
func TestPlayRejectsUnconsumedScript(t *testing.T) {
	dir := rehearsal(t, func(lines []string) []string {
		last := -1
		for i, l := range lines {
			if strings.Contains(l, `"type":"assistant/message"`) {
				last = i
			}
		}
		end := len(lines) - 1
		return append(lines[:end:end], lines[last], lines[end])
	}, nil)
	failsKeeping(t, dir, t.TempDir(), string(llmreplay.Unconsumed))
}

// TestHeadlessStopsTheTree: a run of the binary is bounded with its whole
// process tree. A binary that hangs past runWithin, and one that exits at once,
// each leaving a descendant that holds its standard output open for a minute,
// return well before that descendant would exit.
func TestHeadlessStopsTheTree(t *testing.T) {
	saved := runWithin
	runWithin = 2 * time.Second
	t.Cleanup(func() { runWithin = saved })
	script := func(name string, hang bool) string {
		p := filepath.Join(t.TempDir(), name)
		var body string
		if runtime.GOOS == "windows" {
			p += ".cmd"
			body = "@echo off\r\nstart /b \"\" ping -n 60 127.0.0.1\r\n"
			if hang {
				body += "ping -n 60 127.0.0.1 >nul\r\n"
			}
		} else {
			body = "#!/bin/sh\nsleep 60 &\n"
			if hang {
				body += "sleep 60\n"
			}
		}
		if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, hang := range map[string]bool{"hangs": true, "exits": false} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			_, err := headless(script(name, hang), t.TempDir(), os.Environ(), "headless", "--json")
			if took := time.Since(start); took > 30*time.Second {
				t.Errorf("headless returned after %s; the descendant kept it waiting", took)
			}
			if err == nil {
				t.Error("headless succeeded without a run/result")
			}
		})
	}
}
