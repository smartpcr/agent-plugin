package cliaccount_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/cliaccount"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	shtools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// fakeCLI, set in a child's environment, makes the test binary a vendor CLI
// whose first argument says what it does.
const fakeCLI = "CLIACCOUNT_FAKE_CLI"

func TestMain(m *testing.M) {
	if os.Getenv(fakeCLI) == "" {
		os.Exit(m.Run())
	}
	switch os.Args[1] {
	case "print":
		fmt.Print(os.Args[2])
	case "flood":
		chunk := bytes.Repeat([]byte("x"), 64<<10)
		for {
			if _, err := os.Stdout.Write(chunk); err != nil {
				os.Exit(1)
			}
		}
	case "hang":
		<-time.NewTimer(time.Hour).C
	case "fail":
		os.Exit(3)
	}
	os.Exit(0)
}

// seam prepares a plan that runs argv as is, recording each policy's mode and
// write roots.
type seam struct {
	mu    sync.Mutex
	modes []sandbox.Mode
	roots [][]sandbox.WriteRoot
}

func (s *seam) Describe(context.Context) []sandbox.Status { return nil }
func (s *seam) Reprobe(context.Context) []sandbox.Status  { return nil }
func (s *seam) Prepare(_ context.Context, p sandbox.Policy, _ []string) (sandbox.Launch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.modes, s.roots = append(s.modes, p.Mode()), append(s.roots, p.WriteRoots())
	return sandbox.Trusted("cliaccount test: the seam's plan of the fake CLI"), nil
}

// connector.cli runs account commands through the host starter under a
// confined helper plan with network and the registration's write roots: a
// command's stdout comes back, one past its deadline or its stdout cap is
// stopped, a failing one is command-failed, and two commands of one CLI run
// one after the other. With no sandbox mounted nothing starts.
func TestComponentRunsThroughTheHostStarter(t *testing.T) {
	t.Setenv(fakeCLI, "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	f, err := root.Use(cliaccount.Component, cliaccount.Limits{MaxStdoutBytes: 1 << 10})
	if err == nil {
		t.Cleanup(f.Dispose)
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	svc, err := cliaccount.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(t.TempDir(), "store")
	reg := cliaccount.Registration{Name: "vendor", Path: exe, WriteRoots: []string{store}}
	if err := svc.Register(reg); err != nil {
		t.Fatal(err)
	}
	if err := svc.Register(cliaccount.Registration{Name: "slow", Path: exe, Limits: cliaccount.Limits{CommandTimeout: 500 * time.Millisecond}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Run(ctx, "vendor", []string{"print", "signed in"}, false); !herr.Has(err, sandbox.CodeUnavailable) {
		t.Fatalf("with no sandbox = %v, want %s", err, sandbox.CodeUnavailable)
	}

	res := &sandboxtest.Resolver{}
	if _, err := sandbox.ResolverKey.Provide(root, sandbox.Resolver(res)); err != nil {
		t.Fatal(err)
	}
	s := &seam{}
	if _, err := sandbox.ServiceKey.Provide(root, sandbox.Service(s)); err != nil {
		t.Fatal(err)
	}
	if out, err := svc.Run(ctx, "vendor", []string{"print", "signed in"}, false); err != nil || string(out) != "signed in" {
		t.Fatalf("print = %q, %v", out, err)
	}
	h := res.Helpers()
	if len(h) != 1 || h[0].Kind != cliaccount.HelperKind || h[0].Unconfined || !h[0].Network || !slices.Equal(h[0].WriteRoots, []string{store}) {
		t.Fatalf("helper requests %+v; want one confined %s request with network and the store", h, cliaccount.HelperKind)
	}
	if s.modes[0] != sandbox.WorkspaceWrite || len(s.roots[0]) != 1 || s.roots[0][0].Path != store {
		t.Fatalf("prepared %v %v; want workspace-write over the store", s.modes, s.roots)
	}
	if _, err := svc.Run(ctx, "vendor", []string{"flood"}, false); !herr.Has(err, cliaccount.ReasonOutputTooLarge) {
		t.Fatalf("flood = %v, want %s", err, cliaccount.ReasonOutputTooLarge)
	}
	if _, err := svc.Run(ctx, "vendor", []string{"fail"}, false); !herr.Has(err, cliaccount.ReasonCommandFailed) {
		t.Fatalf("fail = %v, want %s", err, cliaccount.ReasonCommandFailed)
	}

	start := time.Now()
	errs := make(chan error, 2)
	for range 2 {
		go func() { _, err := svc.Run(ctx, "slow", []string{"hang"}, false); errs <- err }()
	}
	for range 2 {
		if err := <-errs; !herr.Has(err, cliaccount.ReasonTimeout) {
			t.Fatalf("hang = %v, want %s", err, cliaccount.ReasonTimeout)
		}
	}
	if d := time.Since(start); d < time.Second || d > 30*time.Second {
		t.Fatalf("two 500ms hangs took %s; want them one after the other and stopped", d)
	}
}

// fakeShell is a pwsh the shell registry lists; nothing runs it.
type fakeShell struct{ path string }

func (fakeShell) Dialect() shellexec.Dialect   { return shellexec.Pwsh }
func (f fakeShell) Program() shellexec.Program { return shellexec.Program{Path: f.path} }
func (fakeShell) Limits() shellexec.Limits     { return shellexec.Limits{} }
func (fakeShell) Argv(string, func() (string, error)) ([]string, error) {
	return nil, nil
}
func (fakeShell) Defaults() []string { return nil }
func (fakeShell) Unset() []string    { return nil }

type noEnv struct{}

func (noEnv) Environ(context.Context, []string) (subprocess.Env, error) { return nil, nil }

// connector.cli tells the model each registered CLI's absolute path as
// runtime context, rendered for the shells the agent's tools provide and
// absent while none is mounted, and its shaper appends the path to a bash or
// pwsh result that failed calling the CLI by its bare name.
func TestComponentTellsTheModelTheCLIPath(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	// A fiber's Wait covers its own load only. connector.cli registers its
	// runtime context and its shaper from ctx.Inject, and an inject fiber loads
	// on its own goroutine, which may run after the component's Wait has
	// returned. settle waits for every fiber the tree has created, so the checks
	// below read the registrations and not the moment before them.
	var mu sync.Mutex
	var created []*cordis.Fiber
	t.Cleanup(root.Internal().OnPlugin(func(f *cordis.Fiber) {
		mu.Lock()
		defer mu.Unlock()
		created = append(created, f)
	}))
	settle := func() {
		t.Helper()
		for i := 0; ; i++ {
			mu.Lock()
			if i >= len(created) {
				mu.Unlock()
				return
			}
			f := created[i]
			mu.Unlock()
			if err := f.Wait(); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, use := range []func() (*cordis.Fiber, error){
		func() (*cordis.Fiber, error) { return root.Use(scope.Component, cordis.None{}) },
		func() (*cordis.Fiber, error) { return root.Use(core.Component, cordis.None{}) },
		func() (*cordis.Fiber, error) { return root.Use(prompt.Component, prompt.Defaults()) },
		func() (*cordis.Fiber, error) { return root.Use(cliaccount.Component, cliaccount.Limits{}) },
	} {
		fb, err := use()
		if err == nil {
			err = fb.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
		settle()
	}
	svc, err := cliaccount.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Register(cliaccount.Registration{Name: "vendor", Path: exe}); err != nil {
		t.Fatal(err)
	}
	ts, err := tools.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	ps, err := prompt.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	// Without the registration the "no shell" check below would pass on an
	// empty prompt.
	if _, ok := ps.RuntimeContextOf(scope.Of(root), cliaccount.ComponentName); !ok {
		t.Fatalf("runtime context %s is not registered once the tree has settled", cliaccount.ComponentName)
	}
	runtimeText := func() string {
		t.Helper()
		v, err := ts.Resolve(ctx, tools.Target{Agent: agent.Ref{Session: session.ID("cli"), Incarnation: 1}})
		if err != nil {
			t.Fatal(err)
		}
		defer v.Release()
		a, err := ps.Assemble(ctx, prompt.Input{View: v})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range a.Contexts {
			if c.Name == cliaccount.ComponentName {
				return c.Text
			}
		}
		return ""
	}
	if got := runtimeText(); got != "" {
		t.Fatalf("with no shell mounted the runtime context is %q; want none", got)
	}
	shells := shellexec.NewRegistry()
	e, err := shellexec.New(fakeShell{exe}, shellexec.Options{Sandbox: &seam{}, Env: noEnv{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shells.Register(e); err != nil {
		t.Fatal(err)
	}
	if _, err := shellexec.Key.Provide(root, shells); err != nil {
		t.Fatal(err)
	}
	if got := runtimeText(); !strings.Contains(got, "In pwsh,") || !strings.Contains(got, "& '"+exe+"'") || strings.Contains(got, "bash") {
		t.Fatalf("runtime context %q; want the path for pwsh only", got)
	}

	call := func(name string) tools.Call {
		return tools.NewCall("c1", name, nil, tools.OriginModel, "", agent.Ref{}, nil, nil)
	}
	failed := tools.Outcome{IsError: true, Value: shtools.Result{Command: "vendor auth login", ExitCode: 1,
		Stderr: shtools.Stream{Tail: "vendor: The term 'vendor' is not recognized as a name of a cmdlet, function, script file, or executable program."}}}
	if d := cliaccount.Shape(svc, call(shtools.PwshName), failed); d.Kind != tools.PostAppend || !strings.Contains(d.Text, exe) {
		t.Fatalf("failed bare-name call: %+v; want a notice with the path", d)
	}
	for _, c := range []struct {
		tool string
		o    tools.Outcome
	}{
		{shtools.BashName, tools.Outcome{Value: shtools.Result{Command: "vendor auth login"}}},
		{shtools.BashName, tools.Outcome{Value: shtools.Result{Command: "other x", ExitCode: 1}}},
		{shtools.PwshName, tools.Outcome{IsError: true, Value: shtools.Result{Command: "vendor auth status", ExitCode: 1,
			Stderr: shtools.Stream{Tail: "vendor: not logged in"}}}},
		{"read", failed},
	} {
		if d := cliaccount.Shape(svc, call(c.tool), c.o); d.Kind != tools.PostAccept {
			t.Errorf("%s %+v: %+v; want it accepted", c.tool, c.o.Value, d)
		}
	}
}
