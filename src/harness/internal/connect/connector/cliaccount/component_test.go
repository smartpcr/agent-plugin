package cliaccount_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/cliaccount"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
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
