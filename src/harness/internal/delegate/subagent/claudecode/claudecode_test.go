package claudecode_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/claudecode"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// refusingPrepare fails every plan and counts its calls, so a test sees
// whether Start reached the sandbox seam.
func refusingPrepare(calls *int) func(context.Context, subagent.RunRequest, []string) (sandbox.Launch, error) {
	return func(context.Context, subagent.RunRequest, []string) (sandbox.Launch, error) {
		*calls++
		return sandbox.Launch{}, errors.New("no plan")
	}
}

func TestNewRefusesAnUnknownModeAndNoSeam(t *testing.T) {
	var calls int
	if _, err := claudecode.New(claudecode.Options{Config: claudecode.Config{Mode: "yolo"}, Prepare: refusingPrepare(&calls)}); err == nil ||
		!strings.Contains(err.Error(), `mode "yolo"`) {
		t.Fatalf("an unknown mode = %v, want refused", err)
	}
	if _, err := claudecode.New(claudecode.Options{}); err == nil || !strings.Contains(err.Error(), "no sandbox seam") {
		t.Fatalf("no Prepare = %v, want refused", err)
	}
	r, err := claudecode.New(claudecode.Options{Prepare: refusingPrepare(&calls)})
	if err != nil || r.Provider() != "claude-code" {
		t.Fatalf("the defaults = %v, %v; want provider claude-code", r, err)
	}
}

func TestArgsFollowTheConfig(t *testing.T) {
	base := claudecode.Config{Mode: claudecode.ModeDontAsk}.Args()
	if slices.Contains(base, "--model") || slices.Contains(base, "ExitPlanMode") {
		t.Fatalf("dontAsk args %q carry a model or the plan-mode denial", base)
	}
	plan := claudecode.Config{Mode: claudecode.ModePlan, Model: "opus"}.Args()
	i := slices.Index(plan, "ExitPlanMode")
	if i < 1 || plan[i-1] != "--disallowedTools" {
		t.Fatalf("plan args %q do not deny ExitPlanMode", plan)
	}
	if n := len(plan); n < 2 || plan[n-2] != "--model" || plan[n-1] != "opus" {
		t.Fatalf("plan args %q do not end with the model", plan)
	}
	if j := slices.Index(plan, "--permission-mode"); j < 0 || plan[j+1] != string(claudecode.ModePlan) {
		t.Fatalf("plan args %q do not pass the mode", plan)
	}
}

// Start refuses each of these before it plans or runs anything, so no task
// text reaches a process (DH-LIB-CLAUDEAGENTSDK-R2, -R3).
func TestStartRefusesBeforeAnyProcess(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(t.TempDir(), "claude.cmd")
	if err := os.WriteFile(shim, []byte("@echo 2.1.312 (Claude Code)\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, command, prompt, want string
		unavailable, windowsOnly    bool
	}{
		{name: "blank task", command: self, prompt: " \n", want: "the task is empty"},
		{name: "relative command", command: "claude", prompt: "hi", want: "not an absolute path", unavailable: true},
		{name: "missing command", command: filepath.Join(t.TempDir(), "claude"), prompt: "hi", want: "claude-code", unavailable: true},
		{name: "batch shim", command: shim, prompt: "hi", want: "is a batch shim", unavailable: true, windowsOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.windowsOnly && runtime.GOOS != "windows" {
				t.Skip("batch shims exist on Windows only")
			}
			var calls int
			r, err := claudecode.New(claudecode.Options{Config: claudecode.Config{Command: tc.command}, Prepare: refusingPrepare(&calls)})
			if err != nil {
				t.Fatal(err)
			}
			_, err = r.Start(context.Background(), subagent.RunRequest{Prompt: tc.prompt})
			if err == nil || !strings.Contains(err.Error(), tc.want) || errors.Is(err, subagent.ErrUnavailable) != tc.unavailable {
				t.Fatalf("start = %v, want %q (unavailable %v)", err, tc.want, tc.unavailable)
			}
			if calls != 0 {
				t.Fatalf("the sandbox seam was asked %d times", calls)
			}
		})
	}
	t.Run("no sandbox plan", func(t *testing.T) {
		var calls int
		r, err := claudecode.New(claudecode.Options{Config: claudecode.Config{Command: self}, Prepare: refusingPrepare(&calls)})
		if err != nil {
			t.Fatal(err)
		}
		_, err = r.Start(context.Background(), subagent.RunRequest{Prompt: "hi"})
		if err == nil || !strings.Contains(err.Error(), "claudecode: sandbox: no plan") || errors.Is(err, subagent.ErrUnavailable) {
			t.Fatalf("start = %v, want the sandbox refusal", err)
		}
		if calls != 1 {
			t.Fatalf("the sandbox seam was asked %d times, want once (the version probe)", calls)
		}
	})
}
