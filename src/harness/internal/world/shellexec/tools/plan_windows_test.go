//go:build windows

package tools_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/plan"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	spilllocal "github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill/local"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	shelltools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
)

// cmdShell runs a command through cmd.exe. The shipped pwsh cannot start under
// the restricted token (TestRestrictedTokenShellCannotStartDotNet), and the
// clamp is the sandbox's, not the dialect's.
type cmdShell struct{ path string }

func (*cmdShell) Dialect() shellexec.Dialect { return shellexec.Bash }
func (s *cmdShell) Program() shellexec.Program {
	return shellexec.Program{Path: s.path, Edition: "cmd", Source: shellexec.SourceConfig}
}
func (*cmdShell) Limits() shellexec.Limits { return shellexec.Limits{} }
func (s *cmdShell) Argv(command string, _ func() (string, error)) ([]string, error) {
	return []string{s.path, "/d", "/c", command}, nil
}
func (*cmdShell) Defaults() []string { return []string{"SystemRoot=" + os.Getenv("SystemRoot")} }
func (*cmdShell) Unset() []string    { return nil }

// DH-T-JOBS-27 on the production restricted token (sandbox.local with the home
// database): in plan mode the shell tool passes the plan guard, is clamped to
// read-only and started confined, and its write into the session's workspace
// fails: the planned file is not created and the existing file keeps its
// contents. The Windows half of "the write fails on bwrap (WSL) and on the
// restricted token (Windows)".
//
//dsh:test DH-T-JOBS-27
func TestPlanModeWriteFailsUnderTheRestrictedToken(t *testing.T) {
	l, _, sb := restrictedSandbox(t)
	sp, err := spilllocal.New(l, spilllocal.DefaultConfig)
	if err != nil {
		t.Fatal(err)
	}
	cmd := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	e, err := shellexec.New(&cmdShell{path: cmd}, shellexec.Options{Sandbox: sb, Env: builder(), Spill: sp})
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
		resolver = &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: deps.Workdir, Network: true}
		deps.Resolver = resolver
		_, err := shelltools.Mount(root, svc, deps, shelltools.OneShotConfig{})
		return err
	})
	existing := filepath.Join(workspace, "README.md")
	if err := os.WriteFile(existing, []byte("before plan mode"), 0o600); err != nil {
		t.Fatal(err)
	}
	active := func(context.Context, session.ID) (plan.State, error) { return plan.State{Active: true}, nil }
	g, err := plan.NewGuard(plan.DefaultConfig(), active, resolver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Close() })
	if _, err := r.svc.Guard(r.root, plan.GuardID, g.Check); err != nil {
		t.Fatal(err)
	}

	// The confined shell starts and runs: what fails below is the write.
	got, _ := r.run(shelltools.BashName, map[string]any{"command": `echo started`})
	if out, ok := got.Value.(shelltools.Result); !ok || out.ExitCode != 0 || out.Stdout.Tail != "started\r\n" {
		t.Fatalf("plan-mode echo: %+v; want the confined shell to run", got)
	}

	planned := filepath.Join(workspace, "planned.txt")
	got, _ = r.run(shelltools.BashName, map[string]any{"command": `echo planned> planned.txt & echo changed> README.md`})
	if got.Stage == htools.StageGuards {
		t.Fatalf("plan mode denied a command it can clamp: %+v", got)
	}
	out, ok := got.Value.(shelltools.Result)
	if !ok {
		t.Fatalf("plan-mode write: %+v", got)
	}
	if c := out.Confinement; c.Backend != string(sandbox.BackendRestrictedToken) {
		t.Fatalf("Confinement = %+v; want the restricted token", c)
	}
	if out.ExitCode == 0 || !strings.Contains(out.Stderr.Tail, "Access is denied") {
		t.Errorf("the plan-mode write: exit %d, stdout %q, stderr %q; want access denied", out.ExitCode, out.Stdout.Tail, out.Stderr.Tail)
	}
	if _, err := os.Stat(planned); !os.IsNotExist(err) {
		t.Errorf("plan mode created %s (stat: %v)", planned, err)
	}
	if b, err := os.ReadFile(existing); err != nil || string(b) != "before plan mode" {
		t.Errorf("plan mode changed %s: %q, %v", existing, b, err)
	}
}
