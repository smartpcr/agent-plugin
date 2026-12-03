package tools_test

import (
	"context"
	"os"
	"slices"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/plan"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	shelltools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
)

// modeSeam records the mode of every policy a command is prepared under and
// grants no plan, so nothing starts.
type modeSeam struct {
	mu    sync.Mutex
	modes []sandbox.Mode
}

func (*modeSeam) Describe(context.Context) []sandbox.Status { return nil }
func (*modeSeam) Reprobe(context.Context) []sandbox.Status  { return nil }
func (s *modeSeam) Prepare(_ context.Context, p sandbox.Policy, _ []string) (sandbox.Launch, error) {
	s.mu.Lock()
	s.modes = append(s.modes, p.Mode())
	s.mu.Unlock()
	return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "the mode seam grants no plan")
}

func (s *modeSeam) seen() []sandbox.Mode {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.modes)
}

// DH-T-JOBS-27 through the executor with the shipped shell declaration (files,
// process and network effects) and the sandbox resolver: in plan mode the
// command passes the plan guard and is prepared under a read-only policy, so
// reads run and writes fail inside the sandbox, though the session's own mode
// is workspace-write; leaving plan mode lifts the clamp; with a resolver that
// cannot clamp, the command is denied plan/read-only before the sandbox.
//
//dsh:test DH-T-JOBS-27
func TestPlanModeRunsTheShellReadOnly(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	seam := &modeSeam{}
	e, err := shellexec.New(&fakeShell{path: exe}, shellexec.Options{Sandbox: seam, Env: builder()})
	if err != nil {
		t.Fatal(err)
	}
	reg := shellexec.NewRegistry()
	if _, err := reg.Register(e); err != nil {
		t.Fatal(err)
	}
	var resolver sandbox.Resolver
	r := newRigMounted(t, reg, sandbox.WorkspaceWrite, func(root *cordis.Context, svc htools.Service, deps shelltools.Deps) error {
		resolver = deps.Resolver
		_, err := shelltools.Mount(root, svc, deps, shelltools.OneShotConfig{})
		return err
	})
	clamper, ok := resolver.(sandbox.Clamper)
	if !ok {
		t.Fatal("the test resolver cannot clamp")
	}
	active := func(context.Context, session.ID) (plan.State, error) { return plan.State{Active: true}, nil }
	g, err := plan.NewGuard(plan.DefaultConfig(), active, clamper)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Close() })
	if _, err := r.svc.Guard(r.root, plan.GuardID, g.Check); err != nil {
		t.Fatal(err)
	}

	res, _ := r.run(shelltools.BashName, map[string]any{"command": "cat README.md"})
	if res.Stage == htools.StageGuards {
		t.Fatalf("plan mode denied a command it can clamp: %+v", res)
	}
	if got := seam.seen(); !slices.Equal(got, []sandbox.Mode{sandbox.ReadOnly}) {
		t.Fatalf("the command was prepared under %v, want [read-only]", got)
	}
	s1 := session.ID("s-shell-tools-1")
	g.Changed(s1, plan.State{})
	if p, err := resolver.Resolve(bg, sandbox.Request{Session: s1}); err != nil || p.Mode() != sandbox.WorkspaceWrite {
		t.Fatalf("after leaving plan mode the session resolves %v, %v, want workspace-write", p.Mode(), err)
	}

	unclamped, err := plan.NewGuard(plan.DefaultConfig(), active, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Guard(r.root, plan.GuardID+".unclamped", unclamped.Check); err != nil {
		t.Fatal(err)
	}
	res, _ = r.run(shelltools.BashName, map[string]any{"command": "cat README.md"})
	if res.Stage != htools.StageGuards || res.By != plan.GuardID+".unclamped" || res.Code != plan.CodeReadOnly {
		t.Fatalf("a command without a clamp = %+v, want denied at the guards", res)
	}
	if n := len(seam.seen()); n != 1 {
		t.Fatalf("the denied command reached the sandbox (%d preparations)", n)
	}
}
