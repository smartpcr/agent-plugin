package hooks_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubhook"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks"
)

// Whether a command line's exit code is the hook's own answer or bash's word for
// a program that is missing or was killed, whatever else the line did and
// however it redirected bash's messages.
func TestShellLineOutcome(t *testing.T) {
	dir := t.TempDir()
	script := func(name, body string, mode os.FileMode) {
		must(0, os.WriteFile(filepath.Join(dir, name), []byte(body), mode))
	}
	script("own137", "#!/bin/sh\nexit 137\n", 0o755)
	script("own130", "#!/bin/sh\nexit 130\n", 0o755)
	script("own141", "#!/bin/sh\nexit 141\n", 0o755)
	script("own127", "#!/bin/sh\nexit 127\n", 0o755)
	script("killed", "#!/bin/sh\nkill -9 $$\n", 0o755)
	script("int", "#!/bin/sh\nkill -INT $$\nsleep 1\n", 0o755)
	script("pipe", "#!/bin/sh\nkill -PIPE $$\nsleep 1\n", 0o755)
	stub := "'" + filepath.ToSlash(stubhook.Build(t)) + "'"
	r := &hooks.Runner{Shell: gitBash(t)}
	for _, c := range []struct {
		line string
		exit int // the hook's own answer, when failure is ""
		want hooks.Failure
	}{
		{line: "exit 137", exit: 137},
		{line: "no-such; exit 137", exit: 137},
		{line: "./killed; exit 137", exit: 137},
		{line: "echo 'line 1: 12 Killed' >&2; exit 137", exit: 137},
		{line: "no-such; ./own137", exit: 137},
		{line: "./own137", exit: 137},
		{line: "./own130", exit: 130},
		{line: "./own141", exit: 141},
		{line: "./own130; exit $?", exit: 130},
		{line: "true && ./own141 --flag", exit: 141},
		{line: "./own127", exit: 127},
		{line: "FOO=1 ./own127", exit: 127},
		{line: "no-such; ./own127", exit: 127},
		{line: "exec ./own127", exit: 127},
		{line: "(exit 137)", exit: 137},
		{line: "f() { return 126; }; f", exit: 126},
		{line: "no-such || exit 1", exit: 1},

		{line: "no-such", want: hooks.FailureStart},
		{line: "no-such 2>/dev/null", want: hooks.FailureStart},
		{line: "exec 2>/dev/null; no-such", want: hooks.FailureStart},
		{line: "no-such 2>/dev/null; exit $?", want: hooks.FailureStart},
		{line: "./no-such 2>/dev/null", want: hooks.FailureStart},
		{line: `P="$PWD"; "$P/no such" 2>/dev/null`, want: hooks.FailureStart},
		{line: "FOO=1 '" + filepath.ToSlash(dir) + "/no-such' --flag 2>/dev/null", want: hooks.FailureStart},
		{line: "exec no-such 2>/dev/null", want: hooks.FailureStart},
		{line: "cat | no-such 2>/dev/null", want: hooks.FailureStart},
		{line: "./killed", want: hooks.FailureKilled},
		{line: "./int", want: hooks.FailureKilled},
		{line: "./pipe --flag", want: hooks.FailureKilled},
		{line: `FOO="$PWD/x" ./int 'a b'`, want: hooks.FailureKilled},
		{line: stub + " -interrupt", want: hooks.FailureKilled},
		{line: stub + " -exit=130", exit: 130},
		{line: "FOO=1 ./own141 'a b'", exit: 141},
		{line: "./killed; exit $?", want: hooks.FailureKilled},
		{line: "cat | ./killed", want: hooks.FailureKilled},
	} {
		t.Run(c.line, func(t *testing.T) {
			out, _ := r.Run(t.Context(), hooks.Command{Line: c.line, Dir: dir, Unconfined: true}, []byte("{}"), hooks.RunOptions{Point: hooks.PreToolUse})
			if out.Failure != c.want || c.want == "" && (out.Exit == nil || *out.Exit != c.exit) {
				t.Errorf("%+v", out)
			}
			if strings.Contains(out.Stderr+out.Detail, "dsh-hook-") {
				t.Errorf("the shell's name shows: %+v", out)
			}
		})
	}
}

// The prologue's copy of standard error does not make a run wait for a process
// the hook left behind.
func TestShellLineDoesNotWaitForItsBackground(t *testing.T) {
	out, took := (&hooks.Runner{Shell: gitBash(t)}).Run(t.Context(), hooks.Command{Line: "sleep 60 >/dev/null 2>&1 </dev/null & exit 0", Unconfined: true},
		nil, hooks.RunOptions{Point: hooks.PreToolUse})
	if out.Exit == nil || *out.Exit != 0 || took > 30*time.Second {
		t.Fatalf("%+v after %v", out, took)
	}
}

// The output bound counts the hook's bytes, not the shell's reports beside them.
func TestShellReportsAreOutsideTheBound(t *testing.T) {
	const bound = 4096
	r := &hooks.Runner{Shell: gitBash(t)}
	for _, stream := range []string{"", " >&2"} {
		for size, want := range map[int]hooks.Failure{bound: "", bound + 1: hooks.FailureOversize} {
			// (exit 137) makes the prologue report on standard error.
			line := fmt.Sprintf("printf '%%%ds' x%s; (exit 137)", size, stream)
			out, _ := r.Run(t.Context(), hooks.Command{Line: line, Unconfined: true}, nil, hooks.RunOptions{Point: hooks.PreToolUse, MaxOutput: bound})
			if out.Failure != want || want == "" && (out.Exit == nil || *out.Exit != 137) {
				t.Errorf("%s: %q (%s), exit %v", line, out.Failure, out.Detail, out.Exit)
			}
		}
	}
}

// A hook that hangs after it wrote one byte too many is stopped for that, long
// before its time is up.
func TestFloodThenHangIsStoppedAtTheBound(t *testing.T) {
	const bound = 4096
	r := &hooks.Runner{Shell: gitBash(t)}
	for name, c := range map[string]hooks.Command{
		"program":        stub(stubhook.Build(t), stubhook.Options{Flood: bound + 1, Hang: true}),
		"shell":          {Line: fmt.Sprintf("printf '%%%ds' x; sleep 100", bound+1), Unconfined: true},
		"shell's stderr": {Line: fmt.Sprintf("printf '%%%ds' x >&2; sleep 100", bound+1), Unconfined: true},
	} {
		t.Run(name, func(t *testing.T) {
			out, took := r.Run(t.Context(), c, nil, hooks.RunOptions{Point: hooks.PreToolUse, MaxOutput: bound, Timeout: 90 * time.Second})
			if out.Failure != hooks.FailureOversize || took > 60*time.Second {
				t.Errorf("%s (%s) after %v", out.Failure, out.Detail, took)
			}
		})
	}
}
