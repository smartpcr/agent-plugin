package builtin_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fixture"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
)

// rehearsalReplay is the committed keyless rehearsal scenario (K8).
var rehearsalReplay = func() string {
	p, err := filepath.Abs(filepath.Join("..", "..", "testkit", "scenarios", "testdata", "rehearsal-replay"))
	if err != nil {
		panic(err)
	}
	return p
}()

// replayRun runs the release dsh headless --replay dir with HOME, the client
// homes and DSH_HOME at fresh empty directories and no model key, and returns
// its exit code and output.
func replayRun(t *testing.T, args ...string) (int, string) {
	t.Helper()
	bin := dshbin.Path(t)
	var env []string
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "CLAUDE_CONFIG_DIR", "COPILOT_HOME", "DSH_HOME"} {
		env = append(env, name+"="+t.TempDir())
	}
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "OPENAI_API_KEY", "GH_TOKEN", "GITHUB_TOKEN", "COPILOT_GITHUB_TOKEN"} {
		env = append(env, name+"=")
	}
	h, err := launcher.Run(t, releaseWithin, launcher.Program{
		Argv:      append([]string{bin, "headless", "--json"}, args...),
		Dir:       t.TempDir(),
		Env:       env,
		MaxOutput: 4 << 20,
	})
	out := h.Stdout.String() + h.Stderr.String()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return h.Process.ExitCode(), out
}

// tampered copies the rehearsal scenario and applies edit to the copy.
func tampered(t *testing.T, edit func(dir string)) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "rehearsal-replay")
	if err := replay.CopyTree(rehearsalReplay, dir); err != nil {
		t.Fatal(err)
	}
	edit(dir)
	return dir
}

// editSession rewrites the copy's session.jsonl with fn over its lines.
func editSession(t *testing.T, dir string, fn func(lines []string) []string) {
	t.Helper()
	p := filepath.Join(dir, "session.jsonl")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	lines := fn(strings.Split(strings.TrimRight(string(b), "\n"), "\n"))
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// messages returns the indexes of the assistant/message lines.
func messages(lines []string) []int {
	var at []int
	for i, l := range lines {
		if strings.Contains(l, `"type":"assistant/message"`) {
			at = append(at, i)
		}
	}
	return at
}

// TestReleaseReplayPassesKeyless (K6, INV-G4): a dsh built with no tags replays
// the committed rehearsal scenario with empty homes and no key, exits 0, plays
// the whole script and leaves the workspace copy equal to workspace.expected,
// without touching the committed directory.
func TestReleaseReplayPassesKeyless(t *testing.T) {
	before, err := fixture.Tree(rehearsalReplay)
	if err != nil {
		t.Fatal(err)
	}
	code, out := replayRun(t, "--replay", rehearsalReplay)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, reason := range []string{string(replay.Unscripted), string(replay.Unconsumed)} {
		if strings.Contains(out, reason) {
			t.Errorf("the run reports %s:\n%s", reason, out)
		}
	}
	after, err := fixture.Tree(rehearsalReplay)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != len(after) {
		t.Errorf("the committed scenario's files changed: %d, then %d", len(before), len(after))
	}
	for name, b := range before {
		if string(after[name]) != string(b) {
			t.Errorf("the replay changed the committed %s", name)
		}
	}
}

// TestReleaseReplayFailuresExitOne (architecture.md sec. 5.2): an extra recorded
// turn, a truncated recording and an edited workspace.expected each fail the
// run with exit 1 and name the failure.
func TestReleaseReplayFailuresExitOne(t *testing.T) {
	cases := []struct {
		name, want string
		edit       func(t *testing.T, dir string)
	}{
		{"extra turn", string(replay.Unconsumed), func(t *testing.T, dir string) {
			editSession(t, dir, func(lines []string) []string {
				at := messages(lines)
				last := at[len(at)-1]
				return append(lines[:len(lines)-1:len(lines)-1], lines[last], lines[len(lines)-1])
			})
		}},
		{"truncated session", string(replay.Unscripted), func(t *testing.T, dir string) {
			editSession(t, dir, func(lines []string) []string {
				at := messages(lines)
				return lines[:at[len(at)-1]]
			})
		}},
		{"edited workspace.expected", "README.md: differs", func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, replay.ExpectedWorkspaceDir, "README.md"), []byte("edited\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := tampered(t, func(dir string) { c.edit(t, dir) })
			code, out := replayRun(t, "--replay", dir)
			if code != 1 {
				t.Errorf("exit %d, want 1:\n%s", code, out)
			}
			if !strings.Contains(out, c.want) {
				t.Errorf("the run does not report %q:\n%s", c.want, out)
			}
		})
	}
}

// TestReleaseReplayBadUsageExits64: --replay with --session, a missing
// directory and a scenario.json with an unknown field are usage errors, exit 64,
// before any route starts.
func TestReleaseReplayBadUsageExits64(t *testing.T) {
	unknown := tampered(t, func(dir string) {
		p := filepath.Join(dir, replay.ScenarioFile)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(strings.Replace(string(b), "{", `{"extra":1,`, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	for name, args := range map[string][]string{
		"with --session":    {"--replay", rehearsalReplay, "--session", "s1"},
		"missing directory": {"--replay", filepath.Join(t.TempDir(), "absent")},
		"unknown field":     {"--replay", unknown},
	} {
		t.Run(name, func(t *testing.T) {
			code, out := replayRun(t, args...)
			if code != 64 {
				t.Errorf("exit %d, want 64:\n%s", code, out)
			}
			if !strings.Contains(out, "cli/usage") {
				t.Errorf("the run does not report cli/usage:\n%s", out)
			}
		})
	}
}
