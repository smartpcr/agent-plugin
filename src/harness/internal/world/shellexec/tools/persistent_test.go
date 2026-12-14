package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/bash"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/pwsh"
	shelltools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

// script is one dialect's text for the persistent scenarios.
type script struct {
	backend, path                string
	setState, readState, readVar func(string) string
	sleep, fail, emptyCheck      string
	echo                         func(string) string
}

// persistentShell is pwsh on Windows (required there) and bash elsewhere.
func persistentShell(t *testing.T) script {
	t.Helper()
	h := shellexec.LocalHost(os.Environ())
	if runtime.GOOS == "windows" {
		p, err := pwsh.Find("", false, h)
		if err != nil {
			t.Fatalf("pwsh is required on the Windows lane: %v", err)
		}
		return script{
			backend: "pwsh", path: p.Path,
			setState: func(dir string) string {
				return "Set-Location '" + dir + "'; $env:DSH_P = 'one'; function dshf { 'fn-ok' }"
			},
			readState:  func(string) string { return "(Get-Location).ProviderPath; $env:DSH_P; dshf" },
			readVar:    func(name string) string { return "\"[$env:" + name + "]\"" },
			sleep:      "Start-Sleep -Seconds 60",
			fail:       "cmd /c exit 3",
			echo:       func(s string) string { return "Write-Output 'echo-" + s + "'" },
			emptyCheck: "\"[$env:DSH_P]\"",
		}
	}
	p, err := bash.Find("", h)
	if err != nil {
		t.Skipf("no bash on this lane: %v", err)
	}
	return script{
		backend: "bash", path: p.Path,
		setState:   func(dir string) string { return "cd '" + dir + "' && export DSH_P=one && dshf() { echo fn-ok; }" },
		readState:  func(string) string { return "pwd; echo \"$DSH_P\"; dshf" },
		readVar:    func(name string) string { return "echo \"[$" + name + "]\"" },
		sleep:      "sleep 60",
		fail:       "(exit 3)",
		echo:       func(s string) string { return "echo echo-" + s },
		emptyCheck: "echo \"[$DSH_P]\"",
	}
}

func newPersistent(t *testing.T, sh script) (*shelltools.Persistent, *terminal.Service) {
	return newPersistentWith(t, sh, sandbox.DangerFullAccess, terminal.Options{}, nil)
}

// newPersistentWith: a nil sb is localSandbox (no confining backend).
func newPersistentWith(t *testing.T, sh script, mode sandbox.Mode, opts terminal.Options, sb sandbox.Service) (*shelltools.Persistent, *terminal.Service) {
	t.Helper()
	if sb == nil {
		sb = localSandbox(t)
	}
	if opts.OpenTimeout == 0 {
		opts.OpenTimeout = openHangBound
	}
	terms := terminal.New(nil, opts)
	t.Cleanup(func() { _ = terms.Shutdown(context.Background()) })
	wd := dirs{t.TempDir()}
	p, err := shelltools.NewPersistent(shelltools.PersistentDeps{
		Terminals: terms,
		Resolver:  &sandboxtest.Resolver{Default: mode, Workdir: wd},
		Sandbox:   sb,
		Workdir:   wd,
	}, shelltools.PersistentConfig{Backend: sh.backend, Path: sh.path, Grace: 5 * time.Second, OpenTimeout: openHangBound})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close(context.Background()) })
	return p, terms
}

func call(id session.ID, inc uint64) htools.Run {
	return htools.Run{CallID: "c", Agent: agent.Ref{Session: id, Incarnation: inc}}
}

func runP(t *testing.T, p *shelltools.Persistent, run htools.Run, in shelltools.PersistentIn) shelltools.PersistentResult {
	t.Helper()
	res, err := p.Run(context.Background(), in, run)
	if err != nil {
		t.Fatalf("%q: %v", in.Command, err)
	}
	return res
}

func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// Scenario: Persistent shell keeps state (DH-D-EXEC-10). Given an agent's
// persistent shell, When one call changes the directory, sets a variable and
// defines a function, Then the next call sees all three, reports the directory
// as cwd, and another owner's shell sees none of them; restart starts fresh.
//
//dsh:test DH-T-EXEC-11
func TestPersistentShellKeepsStatePerOwner(t *testing.T) {
	sh := persistentShell(t)
	p, terms := newPersistent(t, sh)
	target, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, b := call("s-a", 1), call("s-b", 1)

	first := runP(t, p, a, shelltools.PersistentIn{Command: sh.setState(target)})
	if first.Outcome != shelltools.OutcomeExited || first.ExitCode != 0 || first.ShellState != shelltools.ShellStarted {
		t.Fatalf("first = %+v", first)
	}
	if !samePath(first.Cwd, target) {
		t.Fatalf("cwd = %q, want %q", first.Cwd, target)
	}
	second := runP(t, p, a, shelltools.PersistentIn{Command: sh.readState(target)})
	if second.ShellState != shelltools.ShellKept || second.ExitCode != 0 || !samePath(second.Cwd, target) {
		t.Fatalf("second = %+v", second)
	}
	lines := strings.Split(second.Output, "\n")
	if len(lines) != 3 || !samePath(lines[0], target) || lines[1] != "one" || lines[2] != "fn-ok" {
		t.Fatalf("output = %q, want the directory, one and fn-ok, nothing else", second.Output)
	}
	if got := runP(t, p, a, shelltools.PersistentIn{Command: sh.fail}); got.ExitCode != 3 || got.Outcome != shelltools.OutcomeExited {
		t.Fatalf("failing command = %+v, want exit 3", got)
	}

	other := runP(t, p, b, shelltools.PersistentIn{Command: sh.emptyCheck})
	if other.ShellState != shelltools.ShellStarted || other.Output != "[]" {
		t.Fatalf("other owner = %+v, want a fresh shell without DSH_P", other)
	}
	if n := len(terms.List(terminal.Owner(a.Agent.String()))); n != 1 {
		t.Fatalf("owner a has %d terminals, want 1", n)
	}

	fresh := runP(t, p, a, shelltools.PersistentIn{Command: sh.emptyCheck, Restart: true})
	if fresh.ShellState != shelltools.ShellStarted || fresh.Output != "[]" {
		t.Fatalf("restart = %+v, want a fresh shell without DSH_P", fresh)
	}

	// The per-call values are set for the command and unset after it.
	v := "a b'c"
	withEnv, err := p.RunWithEnv(context.Background(), shelltools.PersistentIn{Command: sh.readVar("DSH_CALL_V")}, a, []string{"DSH_CALL_V=" + v})
	if err != nil || withEnv.Output != "["+v+"]" {
		t.Fatalf("with env = %+v, %v", withEnv, err)
	}
	if after := runP(t, p, a, shelltools.PersistentIn{Command: sh.readVar("DSH_CALL_V")}); after.Output != "[]" {
		t.Fatalf("after = %+v, want the per-call value unset", after)
	}
	if left, _ := os.ReadDir(p.RunDir()); len(left) != 0 {
		t.Fatalf("command files left behind: %v", left)
	}
}

// Scenario: An owner's calls are queued. Given three calls of one owner
// arriving together, When the first is still running, Then the second and
// third wait and finish in arrival order, each in the same shell.
//
//dsh:test DH-T-EXEC-11
func TestPersistentCallsQueueInOrder(t *testing.T) {
	sh := persistentShell(t)
	p, _ := newPersistent(t, sh)
	a := call("s-q", 1)
	runP(t, p, a, shelltools.PersistentIn{Command: sh.echo("0")}) // open the shell first

	slow := map[string]string{"bash": "sleep 1; echo echo-1", "pwsh": "Start-Sleep -Milliseconds 1000; 'echo-1'"}[sh.backend]
	cmds := []string{slow, sh.echo("2"), sh.echo("3")}
	var mu sync.Mutex
	var order []string
	var wg sync.WaitGroup
	queued, exited := make(chan struct{}, len(cmds)), make(chan struct{}, len(cmds))
	p.OnEnqueue(func() { queued <- struct{}{} })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		for range cmds {
			joinWithin(t, exited)
		}
	})
	for _, c := range cmds {
		wg.Add(1)
		go func() {
			defer func() { exited <- struct{}{} }()
			defer wg.Done()
			res, err := p.Run(ctx, shelltools.PersistentIn{Command: c}, a)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				order = append(order, "error: "+err.Error())
				return
			}
			order = append(order, res.Output)
			if res.ShellState != shelltools.ShellKept {
				order = append(order, "state "+res.ShellState)
			}
		}()
		<-queued // in the queue before the next arrives
	}
	wg.Wait()
	if strings.Join(order, ",") != "echo-1,echo-2,echo-3" {
		t.Fatalf("order = %q", order)
	}
}

// Scenario: A timed-out persistent command is interrupted. Given a command
// past its timeout, When the tool interrupts it, Then the result is timed-out,
// the shell reaches its prompt within the grace and is kept with its state.
//
//dsh:test DH-T-EXEC-11
func TestPersistentTimeoutInterruptsAndKeepsTheShell(t *testing.T) {
	sh := persistentShell(t)
	p, _ := newPersistent(t, sh)
	a := call("s-t", 1)
	runP(t, p, a, shelltools.PersistentIn{Command: map[string]string{"bash": "export DSH_P=kept", "pwsh": "$env:DSH_P = 'kept'"}[sh.backend]})
	start := time.Now()
	res := runP(t, p, a, shelltools.PersistentIn{Command: sh.sleep, TimeoutMs: 1500})
	if res.Outcome != shelltools.OutcomeTimedOut || res.Stop == nil || res.Stop.Reason != shelltools.StopTimeout || res.ShellState != shelltools.ShellKept {
		t.Fatalf("timed out = %+v", res)
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Fatalf("the timed-out call took %v", d)
	}
	if next := runP(t, p, a, shelltools.PersistentIn{Command: sh.emptyCheck}); next.Output != "[kept]" || next.ShellState != shelltools.ShellKept {
		t.Fatalf("after the interrupt = %+v, want the same shell", next)
	}
}

// Scenario: A redefined prompt does not break completion (DH-ADR-EXEC-6,
// DH-E-EXEC-6). Given a persistent pwsh, When a command redefines prompt, Then
// it and the next command complete as exited in the same shell.
func TestPersistentPromptRedefinitionStillCompletes(t *testing.T) {
	sh := persistentShell(t)
	if sh.backend != "pwsh" {
		t.Skip("the prompt function is pwsh's; bash's prompt is PS1")
	}
	p, _ := newPersistent(t, sh)
	a := call("s-prompt", 1)
	for _, cmd := range []string{"function prompt { 'X> ' }; 'redefined'", "'after'"} {
		res := runP(t, p, a, shelltools.PersistentIn{Command: cmd, TimeoutMs: 20000})
		if res.Outcome != shelltools.OutcomeExited || res.ShellState == shelltools.ShellReset {
			t.Fatalf("%q = %+v, want exited in the kept shell", cmd, res)
		}
	}
}

// Scenario: Owner end closes its shell (M4-C-10). Given the tool mounted in the
// real pipeline and a call that opened a shell, When the agent is disposed, Then
// its terminal is closed; When the scope unloads, Then every shell is closed.
//
//dsh:test DH-T-EXEC-11
func TestPersistentShellsEndWithTheirOwner(t *testing.T) {
	sh := persistentShell(t)
	terms := terminal.New(nil, terminal.Options{OpenTimeout: openHangBound})
	t.Cleanup(func() { _ = terms.Shutdown(context.Background()) })
	var root *cordis.Context
	var p *shelltools.Persistent
	r := newRigMounted(t, shellexec.NewRegistry(), sandbox.DangerFullAccess, func(c *cordis.Context, svc htools.Service, deps shelltools.Deps) error {
		var err error
		root = c
		p, err = shelltools.MountPersistent(c, svc, shelltools.PersistentDeps{Terminals: terms, Resolver: deps.Resolver, Sandbox: localSandbox(t), Workdir: deps.Workdir},
			shelltools.PersistentConfig{Backend: sh.backend, Path: sh.path, OpenTimeout: openHangBound})
		return err
	})
	res, _ := r.run(sh.backend, map[string]any{"command": sh.echo("x")})
	if res.IsError || !strings.Contains(res.Text, `"output":"echo-x"`) || !strings.Contains(res.Text, `"shellState":"started"`) {
		t.Fatalf("result = %+v", res)
	}
	first, second := agent.Ref{Session: "s-shell-tools-1", Incarnation: 1}, agent.Ref{Session: "s-shell-tools-2", Incarnation: 1}
	// The pipeline ended the first call's context; the shell outlives it.
	kept := shellOf(t, terms, terminal.Owner(first.String()))
	if again := runP(t, p, htools.Run{CallID: "c2", Agent: first}, shelltools.PersistentIn{Command: sh.echo("again")}); again.ShellState != shelltools.ShellKept || again.Output != "echo-again" {
		t.Fatalf("the same agent's next call = %+v, want its kept shell", again)
	}
	if id := shellOf(t, terms, terminal.Owner(first.String())); id != kept {
		t.Fatalf("the next call ran in terminal %s; want the first call's %s", id, kept)
	}
	r.run(sh.backend, map[string]any{"command": sh.echo("y")})
	if len(terms.List(terminal.Owner(first.String()))) != 1 || len(terms.List(terminal.Owner(second.String()))) != 1 {
		t.Fatal("each call's agent should own one shell")
	}
	agent.Disposed.Notify(root, scope.Key{}, agent.DisposedNotice{Ref: first})
	if n := len(terms.List(terminal.Owner(first.String()))); n != 0 {
		t.Fatalf("the disposed agent still has %d terminals", n)
	}
	root.Dispose()
	if n := len(terms.List(terminal.Owner(second.String()))); n != 0 {
		t.Fatalf("after unload %d terminals remain", n)
	}
	if _, err := os.Stat(p.RunDir()); !os.IsNotExist(err) {
		t.Fatalf("the run directory outlived the unload: %v", err)
	}
}

// Scenario: The shell is the owner's, not the call's. Given a call whose
// context ends once it settled, When the same owner calls again, Then the
// shell and its state are still there.
//
//dsh:test DH-T-EXEC-11
func TestPersistentShellOutlivesTheCallContext(t *testing.T) {
	sh := persistentShell(t)
	p, terms := newPersistent(t, sh)
	a := call("s-life", 1)
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := p.Run(ctx, shelltools.PersistentIn{Command: map[string]string{"bash": "export DSH_P=kept", "pwsh": "$env:DSH_P = 'kept'"}[sh.backend]}, a); err != nil {
		t.Fatal(err)
	}
	cancel()
	kept := shellOf(t, terms, terminal.Owner(a.Agent.String()))
	if next := runP(t, p, a, shelltools.PersistentIn{Command: sh.emptyCheck}); next.Output != "[kept]" || next.ShellState != shelltools.ShellKept {
		t.Fatalf("after the first call's context ended = %+v, want the same shell", next)
	}
	if id := shellOf(t, terms, terminal.Owner(a.Agent.String())); id != kept {
		t.Fatalf("the next call ran in terminal %s; want %s", id, kept)
	}
}

// joinWithin waits for one exit signal of a test goroutine, bounded so a
// stuck one fails the test instead of hanging it.
func joinWithin(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Error("a test goroutine did not end")
	}
}

// shellOf returns owner's one shell.
func shellOf(t *testing.T, terms *terminal.Service, owner terminal.Owner) string {
	t.Helper()
	open := terms.List(owner)
	if len(open) != 1 {
		t.Fatalf("%s has %d shells; want 1", owner, len(open))
	}
	return open[0].ID
}

// Scenario: Output past the screen history. Given a command printing more rows
// than the history keeps (its start line is gone), Then the result still has
// the exit status, the directory and the retained tail, marked truncated.
//
//dsh:test DH-T-EXEC-11
func TestPersistentLongOutputKeepsTailAndStatus(t *testing.T) {
	sh := persistentShell(t)
	p, _ := newPersistentWith(t, sh, sandbox.DangerFullAccess, terminal.Options{History: 30}, nil)
	cmd := map[string]string{
		"bash": "for i in $(seq 1 300); do echo line-$i; done; (exit 4)",
		"pwsh": "1..300 | ForEach-Object { \"line-$_\" }; cmd /c exit 4",
	}[sh.backend]
	res := runP(t, p, call("s-long", 1), shelltools.PersistentIn{Command: cmd})
	if res.Outcome != shelltools.OutcomeExited || res.ExitCode != 4 || res.Cwd == "" || !res.Truncated {
		t.Fatalf("long output = %+v", res)
	}
	if !strings.HasSuffix(res.Output, "line-300") || strings.Contains(res.Output, "line-1\n") {
		t.Fatalf("output is not the tail: %q", res.Output)
	}
}

// Scenario: A prompt is not proof of recovery (DH-ADR-EXEC-6). Given a
// foreground program that ignores the interrupt and prints the controlled
// prompt, When its command is interrupted, Then the shell is reset rather than
// kept, and the next call runs in a fresh shell. The interrupt comes once the
// program printed that it ignores it: an interrupt before that ends the
// program, and the shell then rightly keeps. A cancelled call and a timed-out
// one take the same recovery.
//
//dsh:test DH-T-EXEC-11
func TestPersistentInterruptResetsAForegroundPrompt(t *testing.T) {
	sh := persistentShell(t)
	p, terms := newPersistentWith(t, sh, sandbox.DangerFullAccess, terminal.Options{}, nil)
	cmd := map[string]string{
		"bash": "bash <<'EOF'\ntrap 'printf \"\\033]133;D\\007dsh$ \"' INT\necho dsh-''armed\nwhile :; do sleep 0.1; done\nEOF",
		"pwsh": "[Console]::TreatControlCAsInput = $true; 'dsh-' + 'armed'; while ($true) { if ([Console]::KeyAvailable) { [void][Console]::ReadKey($true); [Console]::Write([char]27 + ']133;D' + [char]7 + 'dsh> ') }; Start-Sleep -Milliseconds 50 }",
	}[sh.backend]
	a := call("s-fg", 1)
	runP(t, p, a, shelltools.PersistentIn{Command: sh.echo("open")})
	owner := terminal.Owner(a.Agent.String())
	att, err := terms.Attach(owner, shellOf(t, terms, owner), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer att.Close()
	ctx, cancel := context.WithCancel(context.Background())
	type ran struct {
		res shelltools.PersistentResult
		err error
	}
	got, done := make(chan ran, 1), make(chan struct{})
	t.Cleanup(func() { cancel(); joinWithin(t, done) })
	go func() {
		defer close(done)
		res, err := p.Run(ctx, shelltools.PersistentIn{Command: cmd, TimeoutMs: 60_000}, a)
		got <- ran{res, err}
	}()
	var seen strings.Builder
	for armed := time.After(30 * time.Second); !strings.Contains(seen.String(), "dsh-armed"); {
		select {
		case ev := <-att.C:
			seen.Write(ev.Bytes)
			att.Ack(len(ev.Bytes))
		case <-armed:
			t.Fatalf("the program never armed; the terminal printed %q", seen.String())
		}
	}
	cancel()
	r := <-got
	if res := r.res; r.err != nil || res.Outcome != shelltools.OutcomeCancelled || res.ShellState != shelltools.ShellReset {
		t.Fatalf("interrupt of a prompting foreground program = %+v, %v; want reset", res, r.err)
	}
	if next := runP(t, p, a, shelltools.PersistentIn{Command: sh.echo("z")}); next.ShellState != shelltools.ShellStarted || next.Output != "echo-z" {
		t.Fatalf("after the reset = %+v", next)
	}
}

// Scenario: Delivery under confinement. Given the workspace-write policy, whose
// sandbox replaces /tmp with a private one, When a persistent command runs,
// Then its file is delivered and it runs in the confined shell.
//
//dsh:test DH-T-EXEC-11
func TestPersistentRunsUnderWorkspaceWrite(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("workspace-write confinement (bubblewrap) is the Linux lane's")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skipf("no bubblewrap: %v", err)
	}
	sh := persistentShell(t)
	sb, err := local.New(bg, local.Config{}, local.Platform())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Close() })
	p, _ := newPersistentWith(t, sh, sandbox.WorkspaceWrite, terminal.Options{}, sb)
	if strings.HasPrefix(p.RunDir(), os.TempDir()) {
		t.Fatalf("run directory %s is under the temporary directory the sandbox hides", p.RunDir())
	}
	a := call("s-ww", 1)
	res := runP(t, p, a, shelltools.PersistentIn{Command: "export DSH_P=ww; echo echo-ww; touch " + p.RunDir() + "/x 2>/dev/null || echo ro"})
	if res.Outcome != shelltools.OutcomeExited || res.ExitCode != 0 || res.Output != "echo-ww\nro" {
		t.Fatalf("confined command = %+v", res)
	}
	if next := runP(t, p, a, shelltools.PersistentIn{Command: sh.emptyCheck}); next.Output != "[ww]" {
		t.Fatalf("confined shell state = %+v", next)
	}
}

// Scenario: The exit status is the command's (DH-D-EXEC-10). Given commands
// that fail without a native exit code (pwsh: Write-Error, a non-terminating
// cmdlet error, a throw), one whose native program exits 3, and ones that
// handle or follow a failure, Then each reports the status pwsh -Command or
// bash would.
//
//dsh:test DH-T-EXEC-11
func TestPersistentReportsCommandFailures(t *testing.T) {
	sh := persistentShell(t)
	p, _ := newPersistent(t, sh)
	a := call("s-status", 1)
	cases := map[string]int{
		sh.fail:             3,
		"bash -c 'exit 5'":  5,
		"false":             1,
		"false; true":       0,
		"nosuchcommand-dsh": 127,
	}
	if sh.backend == "pwsh" {
		cases = map[string]int{
			sh.fail:                                 3,
			"Write-Error boom":                      1,
			"Get-Item C:\\nosuch-dsh":               1,
			"throw 'boom'":                          1,
			"try { throw 'x' } catch { 'handled' }": 0,
			"Write-Error boom; 'after'":             0,
			"cmd /c exit 3; Write-Error boom":       3,
		}
	}
	for cmd, want := range cases {
		if res := runP(t, p, a, shelltools.PersistentIn{Command: cmd}); res.Outcome != shelltools.OutcomeExited || res.ExitCode != want || res.ShellState != shelltools.ShellKept && res.ShellState != shelltools.ShellStarted {
			t.Errorf("%q = %+v; want exit %d", cmd, res, want)
		}
	}
}

// Scenario: Output before an interrupt is kept. Given a command that prints a
// line and then blocks, When its timeout passes or its call is cancelled, Then
// the result carries the line printed before the interrupt.
//
//dsh:test DH-T-EXEC-11
func TestPersistentInterruptKeepsEarlierOutput(t *testing.T) {
	sh := persistentShell(t)
	p, terms := newPersistent(t, sh)
	a := call("s-partial", 1)
	res := runP(t, p, a, shelltools.PersistentIn{Command: sh.echo("before-block") + "; " + sh.sleep, TimeoutMs: 1500})
	if res.Outcome != shelltools.OutcomeTimedOut || !strings.Contains(res.Output, "echo-before-block") {
		t.Fatalf("timed out = %+v; want the output printed before it", res)
	}
	// The cancel comes once the terminal shows the command's line, never after
	// a fixed delay. The timed-out call may have reset the shell, and a fresh
	// one can take seconds to open on a loaded machine; a call cancelled while
	// its shell opens ran no command, so it fails with the cancelled setup
	// instead of reporting a cancelled command. So the shell is open before
	// the call, and the call prints a line the first one did not.
	runP(t, p, a, shelltools.PersistentIn{Command: sh.echo("open")})
	owner := terminal.Owner(a.Agent.String())
	att, err := terms.Attach(owner, shellOf(t, terms, owner), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer att.Close()
	ctx, cancel := context.WithCancel(context.Background())
	type ran struct {
		res shelltools.PersistentResult
		err error
	}
	got, done := make(chan ran, 1), make(chan struct{})
	t.Cleanup(func() { cancel(); joinWithin(t, done) })
	go func() {
		defer close(done)
		res, err := p.Run(ctx, shelltools.PersistentIn{Command: sh.echo("before-cancel") + "; " + sh.sleep}, a)
		got <- ran{res, err}
	}()
	awaitOutput(t, att, done, "echo-before-cancel")
	cancel()
	if r := <-got; r.err != nil || r.res.Outcome != shelltools.OutcomeCancelled || !strings.Contains(r.res.Output, "echo-before-cancel") {
		t.Fatalf("cancelled = %+v, %v; want the output printed before it", r.res, r.err)
	}
}

// awaitOutput reads att until the terminal has printed text, so a test acts
// on what a command has done, not on how long it was given to do it. It also
// returns once ended is closed: the call that should print text is over, and
// its result says why.
func awaitOutput(t *testing.T, att *terminal.Attachment, ended <-chan struct{}, text string) {
	t.Helper()
	var seen strings.Builder
	for limit := time.After(30 * time.Second); !strings.Contains(seen.String(), text); {
		select {
		case <-ended:
			return
		case ev, open := <-att.C:
			if !open || ev.Exit {
				t.Fatalf("the terminal ended before it printed %q; it printed %q", text, seen.String())
			}
			seen.Write(ev.Bytes)
			att.Ack(len(ev.Bytes))
		case <-limit:
			t.Fatalf("the terminal never printed %q; it printed %q", text, seen.String())
		}
	}
}

// Scenario: A shell whose reset failed is never reused. Given a foreground
// program the interrupt cannot recover, When closing its shell fails, Then the
// call reports the reset and the failure, the next call is refused rather than
// sent to that shell, and once the close succeeds a fresh shell starts.
// The interrupt comes once the program printed that it ignores it: an
// interrupt before that ends the program, the shell then rightly keeps and its
// close is never tried. A timeout counted from the call cannot promise that
// order, because how long the shell takes to reach the program is the host's
// to decide, so the call is cancelled instead; a cancelled call and a
// timed-out one take the same recovery.
//
//dsh:test DH-T-EXEC-11
func TestPersistentFailedResetIsNotReused(t *testing.T) {
	sh := persistentShell(t)
	p, terms := newPersistent(t, sh)
	cmd := map[string]string{
		"bash": "bash <<'EOF'\ntrap 'printf \"\\033]133;D\\007dsh$ \"' INT\necho dsh-''armed\nwhile :; do sleep 0.1; done\nEOF",
		"pwsh": "[Console]::TreatControlCAsInput = $true; 'dsh-' + 'armed'; while ($true) { if ([Console]::KeyAvailable) { [void][Console]::ReadKey($true); [Console]::Write([char]27 + ']133;D' + [char]7 + 'dsh> ') }; Start-Sleep -Milliseconds 50 }",
	}[sh.backend]
	a := call("s-doomed", 1)
	// The shell is opened by a call of its own, so its screen is watched from
	// before the program starts.
	runP(t, p, a, shelltools.PersistentIn{Command: sh.echo("open")})
	owner := terminal.Owner(a.Agent.String())
	att, err := terms.Attach(owner, shellOf(t, terms, owner), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer att.Close()
	restore := p.FailCloses(errors.New("close refused by the test"))
	// A run that fails below still lets the cleanup close the shell.
	defer restore()
	ctx, cancel := context.WithCancel(context.Background())
	type ran struct {
		res shelltools.PersistentResult
		err error
	}
	got, done := make(chan ran, 1), make(chan struct{})
	t.Cleanup(func() { cancel(); joinWithin(t, done) })
	go func() {
		defer close(done)
		res, err := p.Run(ctx, shelltools.PersistentIn{Command: cmd, TimeoutMs: 60_000}, a)
		got <- ran{res, err}
	}()
	var seen strings.Builder
	for armed := time.After(30 * time.Second); !strings.Contains(seen.String(), "dsh-armed"); {
		select {
		case ev, open := <-att.C:
			if !open {
				t.Fatalf("the terminal stopped reporting before the program armed; it printed %q", seen.String())
			}
			seen.Write(ev.Bytes)
			att.Ack(len(ev.Bytes))
		case r := <-got:
			t.Fatalf("the call ended before the program armed = %+v, %v; the terminal printed %q", r.res, r.err, seen.String())
		case <-armed:
			t.Fatalf("the program never armed; the terminal printed %q", seen.String())
		}
	}
	cancel()
	r := <-got
	res := r.res
	if r.err != nil || res.ShellState != shelltools.ShellReset || !strings.Contains(res.Notice, "close refused by the test") {
		t.Fatalf("reset with a failed close = %+v, %v", res, r.err)
	}
	if next, err := p.Run(context.Background(), shelltools.PersistentIn{Command: sh.echo("z")}, a); !herr.Has(err, terminal.ReasonSetupFailed) {
		t.Fatalf("the call after a failed reset = %+v, %v; want %s, not the old shell", next, err, terminal.ReasonSetupFailed)
	}
	restore()
	if next := runP(t, p, a, shelltools.PersistentIn{Command: sh.echo("z")}); next.ShellState != shelltools.ShellStarted || next.Output != "echo-z" {
		t.Fatalf("after the close succeeded = %+v, want a fresh shell", next)
	}
}

// Scenario: A persistent shell needs an owner (known limit
// shell.tool-bash-persistent.1, docs/harness/limits/execution.md). Given a call
// with no owning agent session, When it runs a command, Then the tool reports
// unavailable, saying a shell command needs a session, and opens no shell.
func TestPersistentWithoutASessionIsUnavailable(t *testing.T) {
	sh := persistentShell(t)
	p, terms := newPersistent(t, sh)
	var none htools.Run
	res, err := p.Run(context.Background(), shelltools.PersistentIn{Command: sh.echo("x")}, none)
	if !herr.Has(err, sandbox.CodeUnavailable) || !strings.Contains(err.Error(), "a shell command needs a session") {
		t.Fatalf("a call without a session = %+v, %v; want %s: a shell command needs a session", res, err, sandbox.CodeUnavailable)
	}
	if n := len(terms.List(terminal.Owner(none.Agent.String()))); n != 0 {
		t.Fatalf("%d shells opened for a call without a session, want 0", n)
	}
}

// Scenario: The call's token is masked (DH-ADR-TOOLS-6). Given the persistent
// tool hosting script calls in the real pipeline, When its command prints
// DSH_TOOL_TOKEN, Then neither the result nor the logged tool/result carries
// the value; the masked text stands in its place.
//
//dsh:test DH-T-TOOLS-10
func TestPersistentMasksTheToken(t *testing.T) {
	const tok = "tok-under-test"
	sh := persistentShell(t)
	terms := terminal.New(nil, terminal.Options{OpenTimeout: openHangBound})
	t.Cleanup(func() { _ = terms.Shutdown(context.Background()) })
	r := newRigMounted(t, shellexec.NewRegistry(), sandbox.DangerFullAccess, func(c *cordis.Context, svc htools.Service, deps shelltools.Deps) error {
		p, err := shelltools.MountPersistent(c, svc, shelltools.PersistentDeps{Terminals: terms, Resolver: deps.Resolver, Sandbox: localSandbox(t), Workdir: deps.Workdir},
			shelltools.PersistentConfig{Backend: sh.backend, Path: sh.path, OpenTimeout: openHangBound})
		if err == nil {
			_, err = svc.SetScriptHost(c, "test", &fakeHost{})
		}
		if err == nil {
			_, err = svc.AllowScriptCalls(c, p.Declaration().Name())
		}
		return err
	})
	cmd := map[string]string{"bash": `echo "t=$DSH_TOOL_TOKEN"; cd "/tmp/$DSH_TOOL_TOKEN" 2>/dev/null; true`, "pwsh": `"t=$env:DSH_TOOL_TOKEN"`}[sh.backend]
	got, logged := r.run(sh.backend, map[string]any{"command": cmd})
	if got.IsError || !strings.Contains(got.Text, "t="+subprocess.MaskText) {
		t.Fatalf("result = %+v; want the masked token", got)
	}
	for what, s := range map[string]string{"result text": got.Text, "logged result": logged} {
		if strings.Contains(s, tok) {
			t.Errorf("the %s carries the token: %s", what, s)
		}
	}
}

// mintHost hands every call a token of its own, as the real script host does.
type mintHost struct{ n atomic.Int32 }

type mintLease struct{ tok string }

func (l mintLease) Env() []string {
	return []string{"DSH_TOOL_ENDPOINT=/run/dsh/ep.sock", "DSH_TOOL_TOKEN=" + l.tok}
}
func (mintLease) Revoke() {}

func (h *mintHost) Open(htools.ScriptGrant) (htools.ScriptLease, error) {
	return mintLease{fmt.Sprintf("tok-minted-%d-secret", h.n.Add(1))}, nil
}
func (*mintHost) Limits() htools.ScriptLimits { return htools.ScriptLimits{} }
func (*mintHost) Dir() string                 { return fakeEndpointDir }

// runAgain runs a second call in the last run's session, as the same agent,
// and returns its result and every event the session log holds.
func (r *rig) runAgain(name string, args map[string]any) (htools.Result, []string) {
	r.t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		r.t.Fatal(err)
	}
	id := session.ID(fmt.Sprintf("s-shell-tools-%d", r.n))
	h := r.handles[len(r.handles)-1]
	c := htools.CallRequest{ID: "c2", Name: name, Arguments: string(raw)}
	asked, err := vocab.RestoreMessage("a2", vocab.RoleAssistant, nil, vocab.ToolUseBlock(c.ID, c.Name, json.RawMessage(c.Arguments)))
	if err != nil {
		r.t.Fatal(err)
	}
	for _, mk := range []func() (event.Draft, error){
		func() (event.Draft, error) { return event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: 1}) },
		func() (event.Draft, error) { return event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 2}) },
		func() (event.Draft, error) {
			return event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: asked})
		},
	} {
		d, err := mk()
		if err == nil {
			_, err = h.Append(bg, d)
		}
		if err != nil {
			r.t.Fatal(err)
		}
	}
	v, err := r.svc.Resolve(bg, htools.Target{Agent: agent.Ref{Session: id, Incarnation: 1}})
	if err != nil {
		r.t.Fatal(err)
	}
	defer v.Release()
	res, err := r.svc.ExecuteBatch(bg, htools.Batch{View: v, Log: h, Calls: []htools.CallRequest{c}})
	if err != nil || len(res.Results) != 1 {
		r.t.Fatalf("second call: %v, %+v", err, res)
	}
	evs, err := h.Read(bg, 0, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	var all []string
	for _, ev := range evs {
		all = append(all, ev.Type()+" "+ev.Raw())
	}
	return res.Results[0], all
}

// openHangBound is how long the tests of this file let a shell's start take, in
// place of the product's 30 s defaults (the tool's OpenTimeout and the terminal
// service's wait for the first prompt). None of them is about how fast a shell
// starts, and every rig here sets it. It bounds a hang, not a speed: a start
// takes one to two and a half seconds on an idle host, most of it pwsh's own
// start-up, and took more than 30 s once on a lane host that ran everything
// about twenty times slower than idle, which failed a test of token masking.
// Five minutes is over a hundred idle starts, so only a shell that never
// prompts reaches it; that still fails the test, and the error says how far
// the start got.
const openHangBound = 5 * time.Minute

// Scenario: An earlier call's token stays masked (tools.md: a token is never
// written to the session log). Given two calls of one agent through the real
// pipeline, each minted its own token, When call 1 keeps its token in a shell
// variable and call 2 prints it beside its own, Then neither token is in call
// 2's result or anywhere in the session log.
//
//dsh:test DH-T-TOOLS-10
func TestPersistentMasksEarlierCallsTokens(t *testing.T) {
	sh := persistentShell(t)
	terms := terminal.New(nil, terminal.Options{OpenTimeout: openHangBound})
	t.Cleanup(func() { _ = terms.Shutdown(context.Background()) })
	host := &mintHost{}
	r := newRigMounted(t, shellexec.NewRegistry(), sandbox.DangerFullAccess, func(c *cordis.Context, svc htools.Service, deps shelltools.Deps) error {
		p, err := shelltools.MountPersistent(c, svc, shelltools.PersistentDeps{Terminals: terms, Resolver: deps.Resolver, Sandbox: localSandbox(t), Workdir: deps.Workdir},
			shelltools.PersistentConfig{Backend: sh.backend, Path: sh.path, OpenTimeout: openHangBound})
		if err == nil {
			_, err = svc.SetScriptHost(c, "test", host)
		}
		if err == nil {
			_, err = svc.AllowScriptCalls(c, p.Declaration().Name())
		}
		return err
	})
	keep := map[string]string{"bash": `export DSH_KEEP="$DSH_TOOL_TOKEN"; echo kept`, "pwsh": `$global:keep = $env:DSH_TOOL_TOKEN; 'kept'`}[sh.backend]
	show := map[string]string{"bash": `echo "old=$DSH_KEEP new=$DSH_TOOL_TOKEN"`, "pwsh": `"old=$global:keep new=$env:DSH_TOOL_TOKEN"`}[sh.backend]
	if got, _ := r.run(sh.backend, map[string]any{"command": keep}); got.IsError || !strings.Contains(got.Text, "kept") {
		t.Fatalf("call 1 = %+v", got)
	}
	got, log := r.runAgain(sh.backend, map[string]any{"command": show})
	if host.n.Load() != 2 {
		t.Fatalf("%d tokens minted; want one per call", host.n.Load())
	}
	want := "old=" + subprocess.MaskText + " new=" + subprocess.MaskText
	if got.IsError || !strings.Contains(got.Text, want) || !strings.Contains(got.Text, `"shellState":"kept"`) {
		t.Fatalf("call 2 = %+v; want %q from the same shell", got, want)
	}
	for _, ev := range append(log, got.Text) {
		for _, tok := range []string{"tok-minted-1-secret", "tok-minted-2-secret"} {
			if strings.Contains(ev, tok) {
				t.Errorf("%s is written: %s", tok, ev)
			}
		}
	}
}
