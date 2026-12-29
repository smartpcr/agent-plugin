//go:build linux

package tools_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/plan"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	spilllocal "github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill/local"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/bash"
	shelltools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
)

// DH-T-JOBS-27 under real bubblewrap: in plan mode the bash tool passes the
// plan guard, is clamped to read-only and started confined; it reads the
// workspace, and its writes into it fail, so the planned file is not created
// and the existing file keeps its contents. With plan mode left, the same
// command writes (the session is workspace-write), so the denial is the clamp.
// The WSL half of "the write fails on bwrap (WSL) and on the restricted token
// (Windows)".
//
//dsh:test DH-T-JOBS-27
func TestPlanModeWriteFailsUnderBubblewrap(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	// The limits are not under test: the stage is this test binary started again,
	// which can take longer than the product's 5 s on a loaded host.
	sb, err := local.New(bg, local.Config{ProbeTimeout: time.Minute, LaunchTimeout: time.Minute}, []local.Backend{local.Bwrap()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Close() })
	if st := sb.Describe(bg); len(st) != 1 || !st[0].Available {
		t.Skipf("bubblewrap cannot confine here: %+v", st)
	}
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	sp, err := spilllocal.New(l, spilllocal.DefaultConfig)
	if err != nil {
		t.Fatal(err)
	}
	h := shellexec.LocalHost(os.Environ())
	if _, err := bash.Find("", h); err != nil {
		t.Fatalf("bash is required on the Linux lane: %v", err)
	}
	e, err := bash.New(bash.Config{Timeout: 60 * time.Second}, h, shellexec.Options{Sandbox: sb, Env: builder(), Spill: sp})
	if err != nil {
		t.Fatal(err)
	}
	reg := shellexec.NewRegistry()
	if _, err := reg.Register(e); err != nil {
		t.Fatal(err)
	}
	var resolver *sandboxtest.Resolver
	var workspace string
	r := newRigAt(t, l, reg, sandbox.WorkspaceWrite, func(root *cordis.Context, svc htools.Service, deps shelltools.Deps) error {
		workspace = deps.Workdir.(dirs).root
		resolver = &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: deps.Workdir}
		deps.Resolver = resolver
		_, err := shelltools.Mount(root, svc, deps, shelltools.OneShotConfig{})
		return err
	})
	existing := filepath.Join(workspace, "README.md")
	if err := os.WriteFile(existing, []byte("before plan mode"), 0o600); err != nil {
		t.Fatal(err)
	}
	var planning atomic.Bool
	planning.Store(true)
	state := func(context.Context, session.ID) (plan.State, error) {
		return plan.State{Active: planning.Load()}, nil
	}
	g, err := plan.NewGuard(plan.DefaultConfig(), state, resolver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Close() })
	if _, err := r.svc.Guard(r.root, plan.GuardID, g.Check); err != nil {
		t.Fatal(err)
	}
	write := `cat README.md; echo planned > planned.txt; p=$?; echo changed > README.md; exit $((p + $?))`
	planned := filepath.Join(workspace, "planned.txt")

	got, _ := r.run(shelltools.BashName, map[string]any{"command": write})
	if got.Stage == htools.StageGuards {
		t.Fatalf("plan mode denied a command it can clamp: %+v", got)
	}
	out, ok := got.Value.(shelltools.Result)
	if !ok {
		t.Fatalf("plan-mode write: %+v", got)
	}
	if c := out.Confinement; c.Backend != string(sandbox.BackendBwrap) {
		t.Fatalf("Confinement = %+v; want bubblewrap", c)
	}
	if !strings.Contains(out.Stdout.Tail, "before plan mode") {
		t.Errorf("the plan-mode read: stdout %q, stderr %q; want the workspace file", out.Stdout.Tail, out.Stderr.Tail)
	}
	if out.ExitCode == 0 || !strings.Contains(out.Stderr.Tail, "Read-only file system") {
		t.Errorf("the plan-mode write: exit %d, stderr %q; want a read-only file system", out.ExitCode, out.Stderr.Tail)
	}
	if _, err := os.Stat(planned); !os.IsNotExist(err) {
		t.Errorf("plan mode created %s (stat: %v)", planned, err)
	}
	if b, err := os.ReadFile(existing); err != nil || string(b) != "before plan mode" {
		t.Errorf("plan mode changed %s: %q, %v", existing, b, err)
	}

	planning.Store(false)
	got, _ = r.run(shelltools.BashName, map[string]any{"command": write})
	if out, ok := got.Value.(shelltools.Result); !ok || out.ExitCode != 0 {
		t.Fatalf("out of plan mode the write = %+v; want it to succeed", got)
	}
	if b, err := os.ReadFile(planned); err != nil || strings.TrimSpace(string(b)) != "planned" {
		t.Errorf("out of plan mode %s = %q, %v; want it written", planned, b, err)
	}
}
