package computermcp_test

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/computermcp"
)

// trustedSeam plans every start trusted and records the argv it was asked to plan.
type trustedSeam struct {
	mu    sync.Mutex
	argvs [][]string
}

func (*trustedSeam) Describe(context.Context) []sandbox.Status { return nil }
func (*trustedSeam) Reprobe(context.Context) []sandbox.Status  { return nil }
func (s *trustedSeam) Prepare(_ context.Context, _ sandbox.Policy, argv []string) (sandbox.Launch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.argvs = append(s.argvs, slices.Clone(argv))
	return sandbox.Trusted("computermcp test: the stub MCP server built by the test"), nil
}

func (s *trustedSeam) planned() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.argvs)
}

// mounted is a root with the computer seam, the policy resolver r and the
// sandbox seam provided, and a channel of the computer seam's published statuses.
func mounted(t *testing.T, r *sandboxtest.Resolver, sb *trustedSeam) (*cordis.Context, *computer.Seam, <-chan computer.Status) {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	pub := make(chan computer.Status, 64)
	seam, err := computer.New(computer.Options{Publish: func(st computer.Status) {
		select {
		case pub <- st:
		default:
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := computer.Key.Provide(root, computer.Service(seam)); err != nil {
		t.Fatal(err)
	}
	if _, err := sandbox.ResolverKey.Provide(root, sandbox.Resolver(r)); err != nil {
		t.Fatal(err)
	}
	if _, err := sandbox.ServiceKey.Provide(root, sandbox.Service(sb)); err != nil {
		t.Fatal(err)
	}
	return root, seam, pub
}

// until waits until the seam's status satisfies ok.
func until(t *testing.T, seam *computer.Seam, pub <-chan computer.Status, what string, ok func(computer.Status) bool) computer.Status {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		if st := seam.Status(); ok(st) {
			return st
		}
		select {
		case <-pub:
		case <-time.After(50 * time.Millisecond):
		case <-deadline:
			t.Fatalf("%s: still %+v", what, seam.Status())
		}
	}
}

// The component registers the adapter, plans the driver through the policy
// resolver and the sandbox seam, starts it and reports it available; unloading
// stops the driver and frees the slot.
func TestComponentStartsTheDriver(t *testing.T) {
	r := &sandboxtest.Resolver{}
	sb := &trustedSeam{}
	root, seam, pub := mounted(t, r, sb)
	prog := stubmcp.Build(t)
	args := stubmcp.Options{Computer: &stubmcp.Computer{}}.Flags()
	f, err := root.Use(computermcp.Component, computermcp.Config{Command: prog, Args: args, MaxRestarts: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	st := until(t, seam, pub, "start", func(st computer.Status) bool { return st.State == computer.StateAvailable })
	if st.Version != "0.28.0" {
		t.Fatalf("started: %+v", st)
	}
	if h := r.Helpers(); len(h) == 0 || h[0].Kind != "mcp" || h[0].Unconfined {
		t.Fatalf("helper requests %+v; want a confined mcp helper", h)
	}
	if p := sb.planned(); len(p) == 0 || !slices.Equal(p[0], append([]string{prog}, args...)) {
		t.Fatalf("planned %q; want %q with the configured arguments", p, prog)
	}
	f.Dispose()
	until(t, seam, pub, "unload", func(st computer.Status) bool { return st.Reason == computer.NoProvider })
}

// Unconfined asks the resolver for an unconfined helper and starts the driver
// on that plan, never asking the sandbox seam; a resolver that refuses it
// leaves the adapter unavailable.
func TestComponentUnconfinedDriver(t *testing.T) {
	prog := stubmcp.Build(t)
	args := stubmcp.Options{Computer: &stubmcp.Computer{}}.Flags()
	cfg := computermcp.Config{Command: prog, Args: args, Unconfined: true}

	r := &sandboxtest.Resolver{UnconfinedKinds: []string{"mcp"}}
	sb := &trustedSeam{}
	root, seam, pub := mounted(t, r, sb)
	f, err := root.Use(computermcp.Component, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Dispose)
	until(t, seam, pub, "unconfined start", func(st computer.Status) bool { return st.State == computer.StateAvailable })
	if h := r.Helpers(); len(h) == 0 || !h[0].Unconfined {
		t.Fatalf("helper requests %+v; want an unconfined one", h)
	}
	if p := sb.planned(); len(p) != 0 {
		t.Fatalf("the sandbox seam planned %q for an unconfined driver", p)
	}

	refusing := &sandboxtest.Resolver{}
	root, seam, pub = mounted(t, refusing, &trustedSeam{})
	f, err = root.Use(computermcp.Component, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Dispose)
	// The adapter is unavailable while it starts too, so wait for the refusal's
	// own diagnostic, not merely for a reason.
	st := until(t, seam, pub, "refused helper", func(st computer.Status) bool {
		return strings.Contains(st.Reason, `helper kind "mcp" may not run unconfined`)
	})
	if st.State != computer.StateUnavailable || !strings.Contains(st.Reason, computermcp.CuaDriver.Driver) {
		t.Fatalf("a refused unconfined helper: %+v; want unavailable naming %s", st, computermcp.CuaDriver.Driver)
	}
	if h := refusing.Helpers(); len(h) != 1 || !h[0].Unconfined {
		t.Fatalf("helper requests %+v; want the one unconfined request", h)
	}
}

// A driver program that is not there leaves the adapter unavailable, naming the
// program and the entry to set, and nothing is planned or started.
func TestComponentMissingProgram(t *testing.T) {
	r := &sandboxtest.Resolver{}
	sb := &trustedSeam{}
	root, seam, pub := mounted(t, r, sb)
	missing := filepath.Join(t.TempDir(), "no-such-driver")
	f, err := root.Use(computermcp.Component, computermcp.Config{Command: missing})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Dispose)
	st := until(t, seam, pub, "missing program", func(st computer.Status) bool {
		return strings.Contains(st.Reason, "install it or set command")
	})
	if st.State == computer.StateAvailable || !strings.Contains(st.Reason, "no-such-driver") || !strings.Contains(st.Reason, computermcp.Name) {
		t.Fatalf("missing program: %+v", st)
	}
	if len(r.Helpers()) != 0 || len(sb.planned()) != 0 {
		t.Fatalf("a missing program was planned: %+v, %q", r.Helpers(), sb.planned())
	}
}

// Program checks an absolute command exists and names the recipe's driver when
// it does not.
func TestProgram(t *testing.T) {
	prog := stubmcp.Build(t)
	if got, err := computermcp.Program(prog, computermcp.CuaDriver); err != nil || got != prog {
		t.Fatalf("Program(%q) = %q, %v", prog, got, err)
	}
	missing := filepath.Join(t.TempDir(), "absent")
	if _, err := computermcp.Program(missing, computermcp.CuaDriver); err == nil ||
		!strings.Contains(err.Error(), computermcp.CuaDriver.Driver) || !strings.Contains(err.Error(), "absent") {
		t.Fatalf("Program(%q) = %v; want an error naming the driver and the program", missing, err)
	}
}

// A configuration naming an unknown recipe or a negative limit fails the load;
// the catalogue item names the component and its configuration type.
func TestComponentRefusesBadConfig(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  computermcp.Config
		want string
	}{
		{"recipe", computermcp.Config{Recipe: "other-driver"}, "unknown recipe"},
		{"nodes", computermcp.Config{SnapshotMaxNodes: -1}, "a limit is negative"},
		{"depth", computermcp.Config{SnapshotMaxDepth: -1}, "a limit is negative"},
		{"restarts", computermcp.Config{MaxRestarts: -1}, "a limit is negative"},
		{"timeout", computermcp.Config{CallTimeout: -time.Second}, "a limit is negative"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, seam, _ := mounted(t, &sandboxtest.Resolver{}, &trustedSeam{})
			f, err := root.Use(computermcp.Component, tc.cfg)
			if err == nil {
				t.Cleanup(f.Dispose)
				err = f.Wait()
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("load = %v; want %q", err, tc.want)
			}
			if st := seam.Status(); st.Reason != computer.NoProvider {
				t.Fatalf("a refused configuration registered a provider: %+v", st)
			}
		})
	}
	it := computermcp.Item()
	if it.Name != computermcp.Name || it.Component != computermcp.Component || it.Config != reflect.TypeFor[computermcp.Config]() {
		t.Fatalf("Item() = %+v", it)
	}
}
