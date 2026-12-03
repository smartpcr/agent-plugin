package remoteexec_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakessh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/remote"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/remoteexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

var fake string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "fakessh")
	if err != nil {
		panic(err)
	}
	if fake, err = fakessh.BuildTo(dir); err != nil {
		_ = os.RemoveAll(dir)
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func open(t *testing.T, ws string) *ssh.Connection {
	t.Helper()
	c, err := ssh.Open(ssh.Config{Host: "scratch", HelperPath: "/opt/dsh/bin/dsh", Workspace: ws, Program: fake, Env: fakessh.Options{}.Env(), Lease: 5 * time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func policy(p sandbox.Policy, err error) func(context.Context, terminal.StartRequest) (sandbox.Policy, error) {
	return func(context.Context, terminal.StartRequest) (sandbox.Policy, error) { return p, err }
}

// A remote terminal opened under a danger-full-access policy echoes what is
// typed, and an interrupt sent through the seam ends its program (Exited). A
// workspace-write opener's policy reaches the helper, which confines it on its
// host (off Linux, it refuses it with sandbox/unavailable), and the seam
// reports no backend of its own.
func TestARemoteTerminalIsSignalledThroughTheSeam(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	ws := t.TempDir()
	c := open(t, ws)

	bounded, err := remoteexec.NewBackend(c, remoteexec.TermConfig{Argv: []string{fake, "fake-echo"}, Policy: policy(remote.Workspace(ws))})
	if err != nil {
		t.Fatal(err)
	}
	bc, err := bounded.Start(ctx, terminal.StartRequest{Size: proc.Size{Cols: 80, Rows: 24}})
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "linux" {
		// Refused by the helper: the terminal ends with nothing to read.
		select {
		case <-bc.Exited():
		case <-ctx.Done():
			t.Fatal("a refused remote terminal did not end")
		}
		if n, _ := bc.Read(make([]byte, 64)); n != 0 {
			t.Fatalf("a refused remote terminal printed %d bytes", n)
		}
	}
	_ = bc.Close(ctx)
	if st := (remoteexec.Sandbox{}).Describe(ctx); len(st) != 1 || st[0].Available || st[0].Backend != sandbox.BackendNone || st[0].Reason == "" {
		t.Fatalf("remote sandbox status %+v, want one unavailable backend with a reason", st)
	}

	b, err := remoteexec.NewBackend(c, remoteexec.TermConfig{Argv: []string{fake, "fake-echo"}, Policy: policy(remote.Unbounded())})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := b.Start(ctx, terminal.StartRequest{Size: proc.Size{Cols: 80, Rows: 24}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if err := conn.Resize(proc.Size{Cols: 100, Rows: 30}); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("hello\r")); err != nil {
		t.Fatal(err)
	}
	var seen bytes.Buffer
	buf := make([]byte, 4096)
	for !strings.Contains(seen.String(), "echo: hello") {
		n, err := conn.Read(buf)
		seen.Write(buf[:n])
		if err != nil {
			t.Fatalf("terminal output %q: %v", seen.String(), err)
		}
	}
	go func() {
		for {
			if _, err := conn.Read(buf); err != nil {
				return
			}
		}
	}()
	select {
	case <-conn.Exited():
		t.Fatal("the program ended before it was signalled")
	default:
	}
	if err := conn.Signal(subprocess.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case <-conn.Exited():
	case <-ctx.Done():
		t.Fatal("the interrupted remote program did not end")
	}
}

// A command the shellexec starter runs on the host gets its plan from the
// world's sandbox seam: danger-full-access runs there and reports unconfined,
// StopTree stops the remote tree, and a confined policy gets a plan that only\n// the helper confines (refused off Linux), never one that starts on this host.
func TestTheStarterRunsAndStopsARemoteCommand(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	ws := t.TempDir()
	c := open(t, ws)
	start := remoteexec.Start(c)
	if _, err := start(ctx, subprocess.Spec{Argv: []string{fake, "fake-echo"}}); !herr.Has(err, sandbox.CodeUnavailable) {
		t.Fatalf("a start with no plan: %v, want %s", err, sandbox.CodeUnavailable)
	}
	// A confined plan carries its policy to the helper and never starts here.
	echo := []string{fake, "fake-echo"}
	bounded, err := (remoteexec.Sandbox{}).Prepare(ctx, must(remote.Workspace(ws)), echo)
	if err != nil {
		t.Fatal(err)
	}
	if pr, err := subprocess.Start(ctx, subprocess.Spec{Argv: echo, Launch: bounded}); !herr.Has(err, sandbox.CodeUnavailable) {
		if pr != nil {
			_ = pr.Stop(ctx, nil)
		}
		t.Fatalf("the ssh world's confined plan started on this host: %v", err)
	}
	if _, err := start(ctx, subprocess.Spec{Argv: echo, Launch: sandbox.Untrusted("not the ssh world's")}); err == nil {
		t.Fatal("a plan not made by the ssh world's seam started")
	}
	if runtime.GOOS != "linux" {
		bp, err := start(ctx, subprocess.Spec{Argv: echo, Launch: bounded})
		if err != nil {
			t.Fatal(err)
		}
		if err := bp.Wait(); !herr.Has(err, sandbox.CodeUnavailable) {
			t.Fatalf("a workspace-write command off Linux: %v, want the helper's %s", err, sandbox.CodeUnavailable)
		}
	}

	count := filepath.Join(ws, "count")
	argv := []string{fake, "fake-hold", count}
	plan, err := (remoteexec.Sandbox{}).Prepare(ctx, must(remote.Unbounded()), argv)
	if err != nil {
		t.Fatal(err)
	}
	var out syncBuffer
	p, err := start(ctx, subprocess.Spec{Argv: argv, Stdout: &out, Launch: plan})
	if err != nil {
		t.Fatal(err)
	}
	for !strings.Contains(out.String(), "ready") {
		select {
		case <-ctx.Done():
			t.Fatalf("the remote command never said ready: %q", out.String())
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := p.StopTree(ctx, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := p.Wait(); err == nil {
		t.Fatal("a stopped remote command reported no error")
	}
	before, _ := os.ReadFile(count)
	time.Sleep(200 * time.Millisecond)
	if after, _ := os.ReadFile(count); !bytes.Equal(before, after) {
		t.Fatalf("the remote command still counts after StopTree: %s then %s", before, after)
	}

	plan, err = (remoteexec.Sandbox{}).Prepare(ctx, must(remote.Unbounded()), []string{fake, "fake-echo"})
	if err != nil {
		t.Fatal(err)
	}
	p, err = start(ctx, subprocess.Spec{Argv: []string{fake, "fake-echo"}, Launch: plan})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Wait(); err != nil || p.ExitCode() != 0 || p.Confinement().State != sandbox.StateUnconfined {
		t.Fatalf("a remote run: %v, exit %d, confinement %+v", err, p.ExitCode(), p.Confinement())
	}
}

func must(p sandbox.Policy, err error) sandbox.Policy {
	if err != nil {
		panic(err)
	}
	return p
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// A run whose ssh transport dies is never reported stopped: StopTree returns
// the lost run's outcome-unknown error, since nothing confirmed the remote
// tree is gone.
func TestStopTreeAcrossATransportLossIsNotSuccess(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	ws := t.TempDir()
	rec := filepath.Join(t.TempDir(), "record")
	c, err := ssh.Open(ssh.Config{Host: "scratch", HelperPath: "/opt/dsh/bin/dsh", Workspace: ws, Program: fake, Env: fakessh.Options{Record: rec}.Env(), Lease: 5 * time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	// The orphaned program is no child of the test's directories: a killed
	// helper cannot stop it, and it ends on its own.
	hold, err := os.MkdirTemp("", "remoteexec-hold")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(hold)
	argv := []string{fake, "fake-hold", filepath.Join(hold, "count")}
	plan, err := (remoteexec.Sandbox{}).Prepare(ctx, must(remote.Unbounded()), argv)
	if err != nil {
		t.Fatal(err)
	}
	var out syncBuffer
	p, err := remoteexec.Start(c)(ctx, subprocess.Spec{Argv: argv, Stdout: &out, Launch: plan})
	if err != nil {
		t.Fatal(err)
	}
	for !strings.Contains(out.String(), "ready") {
		select {
		case <-ctx.Done():
			t.Fatalf("the remote command never said ready: %q", out.String())
		case <-time.After(10 * time.Millisecond):
		}
	}
	var pid int
	for _, l := range fakessh.Records(t, rec) {
		if _, err := fmt.Sscanf(l, "start %d", &pid); err == nil {
			break
		}
	}
	ps, err := os.FindProcess(pid)
	if pid == 0 || err != nil {
		t.Fatalf("the ssh child's pid: %d, %v", pid, err)
	}
	if err := ps.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := p.StopTree(ctx, time.Second); !herr.Has(err, ssh.ReasonOutcomeUnknown) || !herr.Has(err, ssh.ReasonConnectionLost) {
		t.Fatalf("StopTree across a lost transport: %v, want %s over %s", err, ssh.ReasonOutcomeUnknown, ssh.ReasonConnectionLost)
	}
}

// A stop the helper reports as failed is not success either: StopTree carries
// the helper's failure as ssh/outcome-unknown.
func TestStopTreeOfAFailedRemoteStopIsNotSuccess(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	ws := t.TempDir()
	c, err := ssh.Open(ssh.Config{Host: "scratch", HelperPath: "/opt/dsh/bin/dsh", Workspace: ws, Program: fake, Env: fakessh.Options{StopFault: "fake: the tree would not stop"}.Env()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	argv := []string{fake, "fake-hold", filepath.Join(ws, "count")}
	plan, err := (remoteexec.Sandbox{}).Prepare(ctx, must(remote.Unbounded()), argv)
	if err != nil {
		t.Fatal(err)
	}
	var out syncBuffer
	p, err := remoteexec.Start(c)(ctx, subprocess.Spec{Argv: argv, Stdout: &out, Launch: plan})
	if err != nil {
		t.Fatal(err)
	}
	for !strings.Contains(out.String(), "ready") {
		select {
		case <-ctx.Done():
			t.Fatalf("the remote command never said ready: %q", out.String())
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := p.StopTree(ctx, time.Second); !herr.Has(err, ssh.ReasonOutcomeUnknown) || !strings.Contains(err.Error(), "would not stop") {
		t.Fatalf("StopTree of a failed remote stop: %v, want %s carrying the helper's failure", err, ssh.ReasonOutcomeUnknown)
	}
}
