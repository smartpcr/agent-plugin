package subagent_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/claudecode"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/claudestandin/standin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// claudeRunner is the claude-code provider in mode over the test binary
// playing `claude` (testkit/claudestandin/standin): it replays the recorded
// fixture of the claude-code route and records into the returned directory.
func claudeRunner(t *testing.T, fixture string, mode claudecode.Mode, env ...string) (*claudecode.Runner, string) {
	t.Helper()
	dir := t.TempDir()
	path := fixture
	if !filepath.IsAbs(path) {
		path = must(filepath.Abs(filepath.Join("..", "..", "llm", "provider", "claudecode", "testdata", fixture)))
	}
	env = append([]string{standin.RoleEnv + "=" + standin.Role, standin.RecordEnv + "=" + dir, standin.FixtureEnv + "=" + path}, env...)
	return must(claudecode.New(claudecode.Options{
		Config: claudecode.Config{Command: must(os.Executable()), Env: env, Mode: mode},
		Prepare: func(context.Context, subagent.RunRequest, []string) (sandbox.Launch, error) {
			return subprocesstest.Launch, nil
		},
	})), dir
}

// DH-D-SUBAGENT-8 for Claude Code: the task reaches the child on its input
// in print mode with the fixed permission arguments; the result's text is the
// answer and its usage is copied into subagent/settled.
func TestClaudeCodeChildAnswersWithUsage(t *testing.T) {
	e := newEnv(t)
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	r, dir := claudeRunner(t, "text.jsonl", "")
	spec := e.childOf("x", lead)
	spec.Model, spec.Runner = nil, r
	res := settled(t, must(e.rt.Start(c, spec)))
	want := vocab.Usage{Input: 12, CacheRead: 4, Output: 5, Total: 21}
	if res.Stop != subagent.StopCompleted || res.Output != "Hello there." || res.Usage == nil || *res.Usage != want {
		t.Fatalf("result %+v (usage %+v)", res, res.Usage)
	}
	if run := e.ledgerOf("lead").Runs[0]; run.Provider != "claude-code" || run.Usage == nil || *run.Usage != want {
		t.Fatalf("settled run %+v", run)
	}
	var seen standin.Seen
	must(0, json.Unmarshal(must(os.ReadFile(filepath.Join(dir, "seen.json"))), &seen))
	args := []string{"-p", "--output-format", "stream-json", "--verbose", "--permission-mode", "dontAsk",
		"--permission-prompts", "none", "--disallowedTools", "AskUserQuestion", "--no-session-persistence"}
	if !slices.Equal(seen.Args, args) || seen.Stdin != spec.Prompt {
		t.Fatalf("the stand-in saw args %q and input %q", seen.Args, seen.Stdin)
	}
}

// Scenario "Claude Code child cancel cleans up": the stand-in sleeps mid-
// answer; the parent's stop ends the run aborted ("cancelled" in the plan's
// words: StopAborted, stopped by its parent) and no process of the stand-in
// survives.
func TestClaudeCodeChildCancelCleansUp(t *testing.T) {
	e := newEnv(t)
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	r, dir := claudeRunner(t, "no-result.jsonl", "", standin.ModeEnv+"=sleep")
	spec := e.childOf("x", lead)
	spec.Model, spec.Runner = nil, r
	act := must(e.rt.Start(c, spec))
	wctx, done := context.WithTimeout(t.Context(), 20*time.Second)
	defer done()
	var pid int
	procwait.Until(wctx, t, func() bool {
		b, err := os.ReadFile(filepath.Join(dir, "sleeping"))
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(string(b))
		return err == nil && pid > 0
	})
	must(0, e.rt.Interrupt(lead, "x"))
	res := settled(t, act)
	if res.Stop != subagent.StopAborted || res.Diagnostic != "stopped: parent" || res.Cleanup != subagent.CleanupOK || res.Output != "" {
		t.Fatalf("result %+v", res)
	}
	if !subprocesstest.Exited(pid) {
		t.Fatalf("the stand-in %d survived its stop", pid)
	}
}

// DH-LIB-CLAUDEAGENTSDK-R2, -R3, -R5: an old Claude Code is unavailable and
// a blank task is refused, both before the stand-in sees a task; a stream
// with no result, or a failed result, settles StopError with no output.
func TestClaudeCodeChildRefusals(t *testing.T) {
	t.Run("too old", func(t *testing.T) {
		e := newEnv(t)
		lead := e.rootAgent("lead")
		_, c := e.component("C")
		r, dir := claudeRunner(t, "text.jsonl", "", standin.VersionEnv+"=2.1.200 (Claude Code)")
		spec := e.childOf("x", lead)
		spec.Model, spec.Runner = nil, r
		if _, err := e.rt.Start(c, spec); !errors.Is(err, subagent.ErrUnavailable) {
			t.Fatalf("start of an old Claude Code = %v, want %s", err, subagent.CodeUnavailable)
		}
		if _, err := os.Stat(filepath.Join(dir, "seen.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the stand-in ran a task: %v", err)
		}
	})
	t.Run("blank task", func(t *testing.T) {
		e := newEnv(t)
		lead := e.rootAgent("lead")
		_, c := e.component("C")
		r, dir := claudeRunner(t, "text.jsonl", "")
		spec := e.childOf("x", lead)
		spec.Model, spec.Runner, spec.Prompt = nil, r, " "
		if _, err := e.rt.Start(c, spec); err == nil {
			t.Fatal("a blank task started")
		}
		if _, err := os.Stat(filepath.Join(dir, "probes")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the stand-in was probed: %v", err)
		}
	})
	for _, tc := range []struct{ fixture, diag string }{
		{"no-result.jsonl", "broke its protocol"},
		{"rate-limit.jsonl", "claude-code: the task failed (product-error)"},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			e := newEnv(t)
			lead := e.rootAgent("lead")
			_, c := e.component("C")
			r, _ := claudeRunner(t, tc.fixture, "")
			spec := e.childOf("x", lead)
			spec.Model, spec.Runner = nil, r
			res := settled(t, must(e.rt.Start(c, spec)))
			if res.Stop != subagent.StopError || res.Diagnostic == "" || res.Output != "" ||
				!strings.Contains(res.Diagnostic, tc.diag) {
				t.Fatalf("result %+v, want error %q", res, tc.diag)
			}
		})
	}
}

// DH-LIB-CLAUDEAGENTSDK-R5, DH-T-CLAUDEAGENTSDK-3: a success needs an
// explicit is_error false (missing or null is a malformed result), and each
// unsuccessful subtype is classified limit, product-error or unknown.
func TestClaudeCodeChildClassifiesResults(t *testing.T) {
	for _, tc := range []struct{ name, result, diag string }{
		{"explicit false", `"subtype":"success","is_error":false`, ""},
		{"is_error missing", `"subtype":"success"`, "(invalid-result)"},
		{"is_error null", `"subtype":"success","is_error":null`, "(invalid-result)"},
		{"is_error true", `"subtype":"success","is_error":true`, "claude-code: the task failed (product-error)"},
		{"max turns", `"subtype":"error_max_turns","is_error":true`, "claude-code: the task failed (limit)"},
		{"max budget", `"subtype":"error_max_budget_usd","is_error":true`, "claude-code: the task failed (limit)"},
		{"structured retries", `"subtype":"error_max_structured_output_retries","is_error":true`, "claude-code: the task failed (limit)"},
		{"during execution", `"subtype":"error_during_execution","is_error":true`, "claude-code: the task failed (product-error)"},
		{"unknown subtype", `"subtype":"error_from_the_future","is_error":true`, "claude-code: the task failed (unknown)"},
		{"no subtype", `"is_error":false`, "claude-code: the task failed (unknown)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := filepath.Join(t.TempDir(), "result.jsonl")
			must(0, os.WriteFile(fixture, []byte(`{"type":"result",`+tc.result+`,"result":"Hello there.","usage":{"input_tokens":3,"output_tokens":2}}`+"\n"), 0o600))
			e := newEnv(t)
			lead := e.rootAgent("lead")
			_, c := e.component("C")
			r, _ := claudeRunner(t, fixture, "")
			spec := e.childOf("x", lead)
			spec.Model, spec.Runner = nil, r
			res := settled(t, must(e.rt.Start(c, spec)))
			if tc.diag == "" {
				if res.Stop != subagent.StopCompleted || res.Output != "Hello there." {
					t.Fatalf("result %+v, want completed", res)
				}
				return
			}
			if res.Stop != subagent.StopError || res.Output != "" || !strings.Contains(res.Diagnostic, tc.diag) {
				t.Fatalf("result %+v, want error %q", res, tc.diag)
			}
		})
	}
}

// DH-LIB-CLAUDEAGENTSDK-R5: a success result is not enough. A process that
// exits nonzero after it, or a stream that breaks its framing after it (a
// trailing line past the bound), settles StopError with no output.
func TestClaudeCodeChildNeedsACleanEnd(t *testing.T) {
	text := must(os.ReadFile(filepath.Join("..", "..", "llm", "provider", "claudecode", "testdata", "text.jsonl")))
	long := filepath.Join(t.TempDir(), "long.jsonl")
	must(0, os.WriteFile(long, append(append(text, '\n'), strings.Repeat("x", 16<<20+1)+"\n"...), 0o600))
	for _, tc := range []struct {
		name, fixture, diag string
		env                 []string
	}{
		{"nonzero exit", "text.jsonl", "the external child failed (exit code 7)", []string{standin.ExitEnv + "=7"}},
		{"oversized trailing line", long, "broke its protocol", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			lead := e.rootAgent("lead")
			_, c := e.component("C")
			r, _ := claudeRunner(t, tc.fixture, "", tc.env...)
			spec := e.childOf("x", lead)
			spec.Model, spec.Runner = nil, r
			res := settled(t, must(e.rt.Start(c, spec)))
			if res.Stop != subagent.StopError || res.Output != "" || !strings.Contains(res.Diagnostic, tc.diag) {
				t.Fatalf("result %+v, want error %q", res, tc.diag)
			}
		})
	}
}
