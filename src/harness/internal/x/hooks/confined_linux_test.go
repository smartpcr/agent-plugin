//go:build linux

package hooks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir/workdirtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubhook"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks/dialect"
)

// TestMain lets this binary be the launch stage of a confined hook.
func TestMain(m *testing.M) {
	if code, ok := launch.ServeIfAsked(os.Args[1:], os.Stderr); ok {
		os.Exit(code)
	}
	os.Exit(m.Run())
}

// Under bubblewrap a hook cannot write outside the workspace, and the failed
// write is in the session's record. The same hook from a source that says
// confine: none can, and is recorded as unconfined.
//
//dsh:test DH-T-XHOOKS-1
func TestConfinedHookCannotWriteOutsideTheWorkspace(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	// The limits are not under test, here and in confinedIn: the stage is this test
	// binary started again, which can take longer than the product's 5 s on a loaded
	// host.
	box := must(local.New(t.Context(), local.Config{ProbeTimeout: time.Minute, LaunchTimeout: time.Minute}, []local.Backend{local.Bwrap()}))
	t.Cleanup(func() { _ = box.Close() })
	if st := box.Describe(t.Context()); len(st) != 1 || !st[0].Available {
		t.Skipf("bubblewrap cannot confine here: %+v", st)
	}
	// The sandbox hides the host's temporary files, so the hook's program lies in
	// the workspace and the outside directory in the home.
	project := t.TempDir()
	plugin := filepath.Join(project, "plugin")
	must(0, os.Rename(pluginRoot(t), plugin))
	outside := must(os.MkdirTemp(must(os.UserHomeDir()), "dsh-hooks-outside-"))
	t.Cleanup(func() { _ = os.RemoveAll(outside) })
	held, free := filepath.Join(project, "held.json"), filepath.Join(project, "free.json")
	for path, name := range map[string]string{held: "held", free: "free"} {
		write(t, path, `"`+plugin+`/stub-hook" -record "`+project+`/`+name+`" -touch "`+outside+`/`+name+`"`)
	}
	p := newPlant(t, project, box, hooks.Config{Sources: []hooks.Source{
		{Dialect: dialect.ClaudeCode, Path: held}, {Dialect: dialect.ClaudeCode, Path: free, Confine: hooks.ConfineNone}}}, calls(1)...)
	p.ask("go")
	for name, wrote := range map[string]bool{"held": false, "free": true} {
		if !recorded(filepath.Join(project, name)) {
			t.Errorf("the %s hook did not run", name)
		}
		if _, err := os.Stat(filepath.Join(outside, name)); (err == nil) != wrote {
			t.Errorf("the %s hook's write outside: %v", name, err)
		}
	}
	in, out := p.results()
	if len(in) != 2 {
		t.Fatalf("results %+v", out)
	}
	for i := range in {
		t.Logf("hook/invoked %s", must(json.Marshal(in[i])))
		t.Logf("hook/result %s", must(json.Marshal(out[i])))
		want, failed := "none", false
		if in[i].Source == held {
			want, failed = "session", true
		}
		if in[i].Confine != want || strings.Contains(out[i].StderrSummary, "stub-hook: touch:") != failed {
			t.Errorf("%s: confine %s, stderr %q", in[i].Source, in[i].Confine, out[i].StderrSummary)
		}
	}
}

// confinedIn is a runner whose hooks run under policy by backend, with dir as the
// workspace; the test is skipped where that backend cannot confine.
func confinedIn(t *testing.T, dir string, policy sandbox.Mode, backend local.Backend) *hooks.Runner {
	t.Helper()
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	box := must(local.New(t.Context(), local.Config{ProbeTimeout: time.Minute, LaunchTimeout: time.Minute}, []local.Backend{backend}))
	t.Cleanup(func() { _ = box.Close() })
	if st := box.Describe(t.Context()); policy != sandbox.DangerFullAccess && (len(st) != 1 || !st[0].Available) {
		t.Skipf("%s cannot confine here: %+v", backend.Name(), st)
	}
	dirs := workdirtest.New()
	dirs.Set("s", dir, dir)
	resolver := &sandboxtest.Resolver{Default: policy, Workdir: dirs}
	return &hooks.Runner{Confine: func(ctx context.Context, id session.ID, argv []string) (sandbox.Launch, error) {
		return box.Prepare(ctx, must(resolver.Resolve(ctx, sandbox.Request{Session: id})), argv)
	}}
}

// The sandbox turns a signal into an exit code. A confined hook, whether a line, what
// a line's exec put in its place, or a program without a shell, still tells a signal,
// which fails as onFailure says, from the same code chosen by the program; so do its
// input and a missing program's failure.
func TestConfinedHookTellsASignalFromACode(t *testing.T) {
	dir := t.TempDir()
	r := confinedIn(t, dir, sandbox.WorkspaceWrite, local.Bwrap())
	for name, body := range map[string]string{"int": "kill -INT $$; sleep 1", "pipe": "kill -PIPE $$; sleep 1", "kill": "kill -9 $$",
		"own": "exit $1", "echo": "cat; exit 0"} {
		must(0, os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700))
	}
	must(0, os.WriteFile(filepath.Join(dir, "bad"), []byte("#!/no/such/interpreter\n"), 0o700))
	argv := func(name string, args ...string) hooks.Command {
		return hooks.Command{Argv: append([]string{filepath.Join(dir, name)}, args...)}
	}
	for _, c := range []struct {
		line string
		argv hooks.Command
		exit int
		want hooks.Failure
	}{
		{line: "./int", want: hooks.FailureKilled}, {line: "./pipe", want: hooks.FailureKilled}, {line: "./kill", want: hooks.FailureKilled},
		{line: "./own 130", exit: 130}, {line: "./own 141", exit: 141}, {line: "./own 137", exit: 137}, {line: "./own 2", exit: 2},
		{line: "./own 127", exit: 127}, {line: "./no-such", want: hooks.FailureStart},
		{line: "./echo"},
		{line: "./int; exit $?", want: hooks.FailureKilled}, {line: "set -o pipefail; ./pipe | cat", want: hooks.FailureKilled},
		{line: "true && ./kill", want: hooks.FailureKilled},
		{line: "./own 130; exit $?", exit: 130}, {line: "set -o pipefail; ./own 141 | cat", exit: 141},

		{line: "exec ./int", want: hooks.FailureKilled}, {line: "exec ./own 130", exit: 130},
		{line: "exec ./pipe", want: hooks.FailureKilled}, {line: "exec ./own 141", exit: 141},
		{line: "exec ./kill", want: hooks.FailureKilled}, {line: "exec ./own 137", exit: 137},
		{line: "true; exec ./int 2>/dev/null", want: hooks.FailureKilled}, {line: "./int; exec ./own 130 2>/dev/null", exit: 130},
		{line: "exec ./own 2", exit: 2}, {line: "exec ./no-such", want: hooks.FailureStart},
		{line: "true; kill -9 $$", want: hooks.FailureKilled}, {line: "true; exit 137", exit: 137},

		{argv: argv("kill"), want: hooks.FailureKilled}, {argv: argv("own", "137"), exit: 137},
		{argv: argv("int"), want: hooks.FailureKilled}, {argv: argv("own", "130"), exit: 130},
		{argv: argv("pipe"), want: hooks.FailureKilled}, {argv: argv("own", "141"), exit: 141},
		{argv: argv("own", "2"), exit: 2}, {argv: argv("own", "127"), exit: 127},
		{argv: argv("bad"), want: hooks.FailureStart}, {argv: argv("echo")},
	} {
		hook := c.argv
		hook.Line, hook.Dir, hook.Session = c.line, dir, "s"
		name := c.line + strings.Join(hook.Argv, " ")
		out, _ := r.Run(t.Context(), hook, []byte(`{"systemMessage":"read"}`), hooks.RunOptions{Point: hooks.PreToolUse})
		if out.Failure != c.want || c.want == "" && (out.Exit == nil || *out.Exit != c.exit) {
			t.Errorf("%s: %+v", name, out)
		}
		if strings.Contains(out.Stderr, "[1]") || strings.Contains(out.Stderr+out.Detail, "dsh-hook-") {
			t.Errorf("%s: the job's status or the shell's name shows in %+v", name, out)
		}
		if strings.HasSuffix(name, "/echo") && !strings.Contains(fmt.Sprintf("%+v", out), "read") {
			t.Errorf("%s did not read its input: %+v", name, out)
		}
	}
}

// Without bash nothing in the sandbox can tell a signal from a code. A program that
// the sandbox confines is then refused before it starts; one that it does not, or
// whose source says confine: none, runs, and its own end tells the two apart.
func TestProgramWithoutBash(t *testing.T) {
	for name, c := range map[string]struct {
		policy     sandbox.Mode
		unconfined bool
		refused    bool
	}{
		"confined":              {policy: sandbox.WorkspaceWrite, refused: true},
		"an unconfined session": {policy: sandbox.DangerFullAccess},
		"confine: none":         {policy: sandbox.WorkspaceWrite, unconfined: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			prog, ran := filepath.Join(dir, "prog"), filepath.Join(dir, "ran")
			must(0, os.WriteFile(prog, []byte("#!/bin/sh\necho >>'"+ran+"'\n[ $1 = exit ] && exit $2\nkill -$2 $$; sleep 1\n"), 0o700))
			r := confinedIn(t, dir, c.policy, local.Bwrap())
			r.Shell = func(shellexec.Host) (shellexec.Program, error) {
				return shellexec.Program{}, errors.New("no bash here")
			}
			for _, end := range []struct {
				how, n string
				exit   int
				want   hooks.Failure
			}{
				{"exit", "7", 7, ""}, {"exit", "130", 130, ""}, {"exit", "137", 137, ""}, {"exit", "141", 141, ""},
				{"kill", "INT", 0, hooks.FailureKilled}, {"kill", "KILL", 0, hooks.FailureKilled}, {"kill", "PIPE", 0, hooks.FailureKilled},
			} {
				_ = os.Remove(ran)
				out, _ := r.Run(t.Context(), hooks.Command{Argv: []string{prog, end.how, end.n}, Dir: dir, Session: "s", Unconfined: c.unconfined}, nil,
					hooks.RunOptions{Point: hooks.PreToolUse})
				_, err := os.Stat(ran)
				if (err == nil) == c.refused {
					t.Errorf("%s %s: the program ran: %v", end.how, end.n, err == nil)
				}
				want := end.want
				if c.refused {
					want = hooks.FailureStart
				}
				if out.Failure != want || want == "" && (out.Exit == nil || *out.Exit != end.exit) || c.refused && !strings.Contains(out.Detail, "no bash here") {
					t.Errorf("%s %s: %+v", end.how, end.n, out)
				}
			}
		})
	}
}

// The watcher's reports share standard error with a confined program. They neither
// raise its bound nor let it hang past it, also when the byte too many could begin one.
func TestConfinedProgramIsStoppedAtTheBound(t *testing.T) {
	const bound = 4096
	dir := t.TempDir()
	r := confinedIn(t, dir, sandbox.WorkspaceWrite, local.Bwrap())
	for tail, want := range map[string]hooks.Failure{"; exit 137": "", "x; sleep 100": hooks.FailureOversize, "d; sleep 100": hooks.FailureOversize} {
		out, took := r.Run(t.Context(), hooks.Command{Argv: []string{"/bin/sh", "-c", fmt.Sprintf("printf '%%%ds' x >&2; printf %%s >&2 ", bound) + tail}, Dir: dir, Session: "s"},
			nil, hooks.RunOptions{Point: hooks.PreToolUse, MaxOutput: bound, Timeout: 90 * time.Second})
		if out.Failure != want || took > 60*time.Second {
			t.Errorf("%s: %s (%s) after %v", tail, out.Failure, out.Detail, took)
		}
	}
}

// Without bubblewrap no pid namespace ends what a hook started: Landlock has none
// and a session may be unconfined. Where a tree is owned by its process group, only
// a program that stays in the hook's group ends with it, so it must; and a hook
// that times out leaves neither its program nor that program's child behind.
func TestLineStaysInTheHooksProcessGroup(t *testing.T) {
	for name, c := range map[string]struct {
		policy  sandbox.Mode
		backend local.Backend
	}{
		"an unconfined session": {sandbox.DangerFullAccess, local.Bwrap()},
		"landlock":              {sandbox.WorkspaceWrite, landlock(t)},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "stub")
			must(0, os.WriteFile(bin, must(os.ReadFile(stubhook.Build(t))), 0o700))
			group := "#!/bin/sh\ngroup() { set -- $(cat /proc/$1/stat); echo $5; }\n[ \"$(group $$)\" = \"$(group $1)\" ] && exit 7\nexit 8\n"
			must(0, os.WriteFile(filepath.Join(dir, "group"), []byte(group), 0o700))
			r := confinedIn(t, dir, c.policy, c.backend)
			for _, line := range []string{"./group $$", "true; ./group $$; exit $?"} {
				out, _ := r.Run(t.Context(), hooks.Command{Line: line, Dir: dir, Session: "s"}, nil, hooks.RunOptions{Point: hooks.PreToolUse})
				if out.Exit == nil || *out.Exit != 7 {
					t.Errorf("%s: the program left the hook's process group: %+v", line, out)
				}
			}
			for i, tail := range []string{"", "; exit $?", "argv"} {
				rec := filepath.Join(dir, fmt.Sprintf("rec%d", i))
				run := whenRunning(t, rec)
				run.Confine = r.Confine
				hook := line(bin, stubhook.Options{Record: rec, Hang: true, Child: true})
				hook.Line, hook.Dir, hook.Session, hook.Unconfined = hook.Line+tail, dir, "s", false
				if tail == "argv" {
					hook.Line, hook.Argv = "", stub(bin, stubhook.Options{Record: rec, Hang: true, Child: true}).Argv
				}
				out, _ := run.Run(t.Context(), hook, nil, hooks.RunOptions{Point: hooks.PreToolUse, Timeout: limit})
				runs := stubhook.Records(t, rec)
				if out.Failure != hooks.FailureTimeout || len(runs) != 1 || runs[0].Child == 0 {
					t.Fatalf("%+v, runs %+v", out, runs)
				}
				procwait.Until(t.Context(), t, func() bool {
					return !subprocesstest.Alive(runs[0].PID) && !subprocesstest.Alive(runs[0].Child)
				})
			}
		})
	}
}

// landlock is this kernel's Landlock from the platform's chain.
func landlock(t *testing.T) local.Backend {
	t.Helper()
	for _, b := range local.Platform() {
		if b.Name() == sandbox.BackendLandlock {
			return b
		}
	}
	t.Fatal("the Linux chain has no Landlock")
	return nil
}
