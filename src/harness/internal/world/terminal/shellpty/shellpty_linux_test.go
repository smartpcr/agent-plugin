package shellpty_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal/shellpty"
)

// Readiness on a real bash (execution.md sec. 6.1): a foreground program
// blocked reading the terminal is stdin_wait; a foreground child that prints
// the prompt's marker and text but keeps running is not the prompt; the shell's
// own prompt still is.
//
//dsh:test DH-T-EXEC-11
func TestBashReadinessNeedsTheForeground(t *testing.T) {
	env := subprocess.Env(os.Environ())
	if _, err := subprocess.Lookup("bash", env); err != nil {
		t.Skipf("no bash on PATH: %v", err)
	}
	b, err := shellpty.New(shellpty.Config{Dialect: shellpty.Bash, Env: env, Launch: subprocesstest.Launch})
	if err != nil {
		t.Fatal(err)
	}
	s := terminal.New(map[string]terminal.Backend{"shell": b}, terminal.Options{SendTimeout: 30 * time.Second})
	ctx := context.Background()
	info, err := s.Open(ctx, "shell", terminal.StartRequest{Owner: "run-1", Size: proc.Size{Cols: 100, Rows: 30}})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	send := func(in string, timeout time.Duration) terminal.Result {
		t.Helper()
		r, err := s.Send(ctx, "run-1", info.ID, terminal.SendRequest{Input: []byte(in), Timeout: timeout, Idle: time.Minute})
		if err != nil {
			t.Fatalf("Send %q: %v", in, err)
		}
		return r
	}
	interrupt := func() {
		t.Helper()
		if r := send("\x03", 10*time.Second); r.Ready != terminal.Prompt {
			t.Fatalf("interrupt = %s %q; want the prompt", r.Ready, r.Text)
		}
	}

	if r := send("cat\r", 10*time.Second); r.Ready != terminal.StdinWait {
		t.Fatalf("cat waiting for input = %s %q; want %s\nwhat /proc shows of this test's descendants:\n%s", r.Ready, r.Text, terminal.StdinWait, descendants())
	}
	interrupt()

	child := `bash -c 'printf "\033]133;D\007` + shellpty.BashPrompt + `"; sleep 30'` + "\r"
	if r := send(child, 2*time.Second); r.Ready != terminal.Timeout {
		t.Fatalf("a running child's prompt-shaped output = %s %q; want %s", r.Ready, r.Text, terminal.Timeout)
	}
	interrupt()

	if r := send("echo hi\r", 10*time.Second); r.Ready != terminal.Prompt {
		t.Fatalf("echo = %s %q; want %s", r.Ready, r.Text, terminal.Prompt)
	}
}

// descendants is what the stdin_wait probe reads for every process descended
// from this test (the shell and its job), and the ptrace setting that governs
// it, so a failure says which part of the proof was missing: a member not
// asleep, a read of /proc/<pid>/syscall refused, or a read on another
// descriptor than the terminal.
func descendants() string {
	var b strings.Builder
	if v, err := os.ReadFile("/proc/sys/kernel/yama/ptrace_scope"); err == nil {
		fmt.Fprintf(&b, "  yama ptrace_scope %s\n", bytes.TrimSpace(v))
	}
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return b.String() + "  /proc: " + err.Error()
	}
	parent := map[int]int{}
	stats := map[int]string{}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		st, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			continue
		}
		i := bytes.LastIndexByte(st, ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(string(st[i+1:]))
		if len(f) < 5 {
			continue
		}
		ppid, _ := strconv.Atoi(f[1])
		parent[pid] = ppid
		// comm, state, ppid, pgrp, session, tty_nr
		stats[pid] = string(st[:i+1]) + " " + strings.Join(f[:5], " ")
	}
	self := os.Getpid()
	for pid := range stats {
		p := parent[pid]
		for n := 0; n < 64 && p > 1 && p != self; n++ {
			p = parent[p]
		}
		if p != self || pid == self {
			continue
		}
		sc, err := os.ReadFile(fmt.Sprintf("/proc/%d/syscall", pid))
		syscall := strings.TrimSpace(string(sc))
		if err != nil {
			syscall = err.Error()
		}
		fd0, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/0", pid))
		if err != nil {
			fd0 = err.Error()
		}
		fmt.Fprintf(&b, "  %s; syscall %s; fd 0 %s\n", stats[pid], syscall, fd0)
	}
	return b.String()
}
