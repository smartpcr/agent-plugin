package host_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// seam records the policies it plans for; the plan it returns runs trusted.
type seam struct {
	mu       sync.Mutex
	policies []sandbox.Policy
	argv     [][]string
}

func (s *seam) Describe(context.Context) []sandbox.Status { return nil }
func (s *seam) Reprobe(context.Context) []sandbox.Status  { return nil }
func (s *seam) Prepare(_ context.Context, p sandbox.Policy, argv []string) (sandbox.Launch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.policies, s.argv = append(s.policies, p), append(s.argv, argv)
	return sandbox.Trusted("plan_test: the recording seam"), nil
}

// Without a resolver or a seam a confined plugin is refused, never started
// unconfined.
func TestConfinedRefusesWithoutSandbox(t *testing.T) {
	root := testkit.Tree(t)
	prepare := host.Confined(root, t.TempDir(), plugin.Entry{})
	if _, err := prepare(context.Background(), []string{"x"}); herr.Kind(err) != sandbox.CodeUnavailable {
		t.Fatalf("no resolver: %v", err)
	}
	if _, err := sandbox.ResolverKey.Provide(root, sandbox.Resolver(&sandboxtest.Resolver{})); err != nil {
		t.Fatal(err)
	}
	if _, err := prepare(context.Background(), []string{"x"}); herr.Kind(err) != sandbox.CodeUnavailable {
		t.Fatalf("no seam: %v", err)
	}
}

// Every start of a plugin asks the resolver for its helper policy (its state
// directory the one write root, the network only with net.outbound) and the seam
// for the plan of its argv.
func TestConfinedPlanEachStart(t *testing.T) {
	m, e, code := approved(t, stubplugin.Options{Name: "stub", Version: "1.0.0", ExitAfter: 300 * time.Millisecond})
	e.Grants = append(e.Grants, plugin.Capability{Name: plugin.CapNetOutbound})
	root := testkit.Tree(t)
	res, sm := &sandboxtest.Resolver{}, &seam{}
	if _, err := sandbox.ResolverKey.Provide(root, sandbox.Resolver(res)); err != nil {
		t.Fatal(err)
	}
	if _, err := sandbox.ServiceKey.Provide(root, sandbox.Service(sm)); err != nil {
		t.Fatal(err)
	}
	rec := listen(t, root)
	s := spec(t, root, m, e, code, host.Budget{MaxRestarts: 1, InitialDelay: 10 * time.Millisecond})
	s.Launch, s.Prepare = sandbox.Launch{}, host.Confined(root, s.StateDir, e)
	launch(t, s, nil)
	rec.await(t, plugin.StateFailed, 60*time.Second)

	helpers := res.Helpers()
	if len(helpers) != 2 {
		t.Fatalf("ForHelper asked %d times, want once per start (2)", len(helpers))
	}
	for _, h := range helpers {
		if h.Kind != host.HelperKind || !slices.Equal(h.WriteRoots, []string{s.StateDir}) || !h.Network || h.Unconfined {
			t.Errorf("helper request = %+v", h)
		}
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	for i, p := range sm.policies {
		if p.Mode() != sandbox.WorkspaceWrite || !p.Network() || len(p.WriteRoots()) != 1 || sm.argv[i][0] == "" {
			t.Errorf("plan %d: mode %s, network %v, roots %v, argv %v", i, p.Mode(), p.Network(), p.WriteRoots(), sm.argv[i])
		}
	}
}

// netlessSeam cannot deny the network, as the Windows restricted token: it
// refuses a network-denied policy and plans any other.
type netlessSeam struct{ seam }

func (s *netlessSeam) Prepare(ctx context.Context, p sandbox.Policy, argv []string) (sandbox.Launch, error) {
	if !p.Network() {
		return sandbox.Launch{}, herr.New(sandbox.CodeNetworkUnenforceable, "the policy denies the network")
	}
	return s.seam.Prepare(ctx, p, argv)
}

// Where the network denial cannot be enforced a plugin without acceptUnenforced
// is refused; one with it is planned once more with the network allowed
// (DH-D-EXT-4).
func TestConfinedNetworkUnenforceableNeedsAcceptUnenforced(t *testing.T) {
	root := testkit.Tree(t)
	res, sm := &sandboxtest.Resolver{}, &netlessSeam{}
	if _, err := sandbox.ResolverKey.Provide(root, sandbox.Resolver(res)); err != nil {
		t.Fatal(err)
	}
	if _, err := sandbox.ServiceKey.Provide(root, sandbox.Service(sm)); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Confined(root, t.TempDir(), plugin.Entry{})(context.Background(), []string{"x"}); herr.Kind(err) != sandbox.CodeNetworkUnenforceable {
		t.Fatalf("without acceptUnenforced: %v, want %s", err, sandbox.CodeNetworkUnenforceable)
	}
	if len(sm.policies) != 0 {
		t.Fatalf("without acceptUnenforced the seam planned %d starts", len(sm.policies))
	}
	if _, err := host.Confined(root, t.TempDir(), plugin.Entry{AcceptUnenforced: true})(context.Background(), []string{"x"}); err != nil {
		t.Fatalf("with acceptUnenforced: %v", err)
	}
	if h := res.Helpers(); len(h) != 3 || h[1].Network || !h[2].Network {
		t.Fatalf("asked for %+v, want the denied request then one with the network", h)
	}
}
