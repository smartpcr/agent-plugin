package mcp_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/resources"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/discover"
)

// The production path: mcp.fleet mounted from its configuration starts the
// stdio stub, publishes its tools, instructions, the resource tools and
// tool_search, a model call reaches the server through the pipeline, and
// unloading the component withdraws everything.
func TestComponentMountsConfiguredServers(t *testing.T) {
	root, svc, ps := promptEnv(t)
	reg := &approver{}
	seam := confine(t, root, reg, nil)
	bin := stubmcp.Build(t)
	child, err := root.Use(mcp.Component, mcp.Config{Servers: map[string]mcp.ServerConfig{"stub": {Command: []string{bin}}}})
	if err == nil {
		err = child.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the server's tools", func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__stub__echo") })
	full, _ := declared(t, svc)
	for _, want := range []string{discover.Name, resources.ListName, resources.ReadName} {
		if !slices.Contains(full, want) {
			t.Fatalf("declared %v, missing %s", full, want)
		}
	}
	if text, ok := section(t, svc, ps, mcp.SectionName("stub")); !ok || !strings.Contains(text, stubmcp.Instructions) {
		t.Fatalf("instructions section %v %q", ok, text)
	}
	if res := call(t, svc, &log{}, "mcp__stub__echo", `{"text":"mounted"}`); res.IsError || !strings.Contains(res.Text, "mounted") ||
		res.Approval != string(approval.OutcomeAllowedOnce) || reg.asks.Load() != 1 {
		t.Fatalf("echo %+v after %d asks: an MCP call asks under the production policy", res, reg.asks.Load())
	}
	if got := seam.prepared(); len(got) != 1 || got[0].argv[0] != bin || got[0].mode != sandbox.ReadOnly {
		t.Fatalf("seam prepared %+v; want one read-only plan of %s", got, bin)
	}

	child.Dispose()
	if err := child.Wait(); err != nil && !strings.Contains(err.Error(), "dispos") {
		t.Logf("unload: %v", err)
	}
	eventually(t, "the withdrawal", func() bool { full, _ := declared(t, svc); return len(full) == 0 })
}

// An HTTP server is reached only through an egress client under the sharing
// gate's mcp kind: with no gate it waits for one, and with the kind off or its
// endpoint naming another origin it is refused; either way that server alone is
// left out (Health says why, no client is handed out) while its stdio sibling
// starts; with it on, the server's tools are
// published and the one client egress handed out is the mcp kind's, released on
// unload.
func TestComponentReachesHTTPServersUnderTheMCPKind(t *testing.T) {
	srv := stubmcp.HTTP(t, stubmcp.Options{}).HTTP.URL
	bin := stubmcp.Build(t)
	for name, tc := range map[string]struct {
		set    sharing.Setting
		noGate bool
		want   herr.Reason
	}{
		"no gate":      {noGate: true, want: egress.ReasonNotPermitted},
		"kind off":     {set: sharing.Setting{Endpoint: srv}, want: sharing.ReasonDisabled},
		"other origin": {set: sharing.Setting{Enabled: true, Endpoint: "https://mcp.example.test"}, want: egress.ReasonNotPermitted},
		"permitted":    {set: sharing.Setting{Enabled: true, Endpoint: srv}},
	} {
		t.Run(name, func(t *testing.T) {
			root, svc, _ := promptEnv(t)
			confine(t, root, &approver{}, nil)
			gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.MCP: tc.set}}, nil)
			out := egress.New(egress.Config{})
			t.Cleanup(out.CloseIdleConnections)
			if !tc.noGate {
				if _, err := sharing.Key.Provide(root, gate); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := egress.Key.Provide(root, out); err != nil {
				t.Fatal(err)
			}
			child, err := root.Use(mcp.Component, mcp.Config{Servers: map[string]mcp.ServerConfig{
				"web": {URL: srv}, "local": {Command: []string{bin}}}})
			if err == nil {
				err = child.Wait()
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(child.Dispose)
			eventually(t, "the stdio sibling's tools", func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__local__echo") })
			if tc.want != "" {
				s := health(t, root).Servers()
				if len(s) != 2 || s[1].Name != "web" || s[1].Listed || s[1].Err == nil || !strings.Contains(s[1].Err.Error(), string(tc.want)) {
					t.Fatalf("health %+v; want web refused with %s", s, tc.want)
				}
				if full, _ := declared(t, svc); slices.Contains(full, "mcp__web__echo") || len(out.Handed()) != 0 {
					t.Fatalf("declared %v, handed %v; want no web tools and no client", full, out.Handed())
				}
				return
			}
			eventually(t, "the HTTP server's tools", func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__web__echo") })
			if h := out.Handed(); len(h) != 1 || h[0].Kind != string(sharing.MCP) || h[0].Destination != srv {
				t.Fatalf("handed %+v; want one mcp client to %s", h, srv)
			}
			child.Dispose()
			_ = child.Wait()
			eventually(t, "the client's release", func() bool { return len(out.Handed()) == 0 && gate.Live() == 0 })
		})
	}
}

// The sharing gate and the egress service may be provided after mcp.fleet
// loads: an HTTP server waits for them rather than being refused for good, is
// admitted once both are there, and goes back to waiting, its client released,
// when egress is withdrawn.
func TestComponentAdmitsHTTPWhenEgressArrivesLate(t *testing.T) {
	srv := stubmcp.HTTP(t, stubmcp.Options{}).HTTP.URL
	bin := stubmcp.Build(t)
	root, svc, _ := promptEnv(t)
	confine(t, root, &approver{}, nil)
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.MCP: {Enabled: true, Endpoint: srv}}}, nil)
	if _, err := sharing.Key.Provide(root, gate); err != nil {
		t.Fatal(err)
	}
	child, err := root.Use(mcp.Component, mcp.Config{Servers: map[string]mcp.ServerConfig{
		"web": {URL: srv}, "local": {Command: []string{bin}}}})
	if err == nil {
		err = child.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(child.Dispose)
	eventually(t, "the stdio sibling's tools", func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__local__echo") })
	if s := health(t, root).Servers(); len(s) != 2 || s[1].Listed || s[1].Err == nil {
		t.Fatalf("health %+v; want web waiting", s)
	}
	if full, _ := declared(t, svc); slices.Contains(full, "mcp__web__echo") {
		t.Fatalf("declared %v before egress", full)
	}

	out := egress.New(egress.Config{})
	t.Cleanup(out.CloseIdleConnections)
	h, err := egress.Key.Provide(root, out)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the HTTP server's tools", func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__web__echo") })
	if got := out.Handed(); len(got) != 1 || got[0].Kind != string(sharing.MCP) || got[0].Destination != srv {
		t.Fatalf("handed %+v; want one mcp client to %s", got, srv)
	}
	if s := health(t, root).Servers(); !s[1].Listed || s[1].Err != nil {
		t.Fatalf("health %+v; want web admitted", s)
	}

	h.Dispose()
	eventually(t, "the withdrawal", func() bool {
		full, _ := declared(t, svc)
		return !slices.Contains(full, "mcp__web__echo") && len(out.Handed()) == 0 && gate.Live() == 0
	})
	if full, _ := declared(t, svc); !slices.Contains(full, "mcp__local__echo") {
		t.Fatalf("declared %v; the stdio sibling must stay", full)
	}
	if s := health(t, root).Servers(); s[1].Listed || s[1].Err == nil {
		t.Fatalf("health %+v; want web waiting again", s)
	}
}

// The sharing gate is configured in place: boot provides it with every kind
// off and the host's configuration turns the mcp kind on later, without
// providing it again. A server refused while the kind is off is admitted when
// it is turned on, and removed, its client released, when it is turned off.
func TestComponentFollowsTheGateConfiguredInPlace(t *testing.T) {
	srv := stubmcp.HTTP(t, stubmcp.Options{}).HTTP.URL
	root, svc, _ := promptEnv(t)
	confine(t, root, &approver{}, nil)
	gate := sharing.New(sharing.Config{}, nil)
	out := egress.New(egress.Config{})
	t.Cleanup(out.CloseIdleConnections)
	if _, err := sharing.Key.Provide(root, gate); err != nil {
		t.Fatal(err)
	}
	if _, err := egress.Key.Provide(root, out); err != nil {
		t.Fatal(err)
	}
	child, err := root.Use(mcp.Component, mcp.Config{Servers: map[string]mcp.ServerConfig{"web": {URL: srv}}})
	if err == nil {
		err = child.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(child.Dispose)
	refused := func() bool {
		s := health(t, root).Servers()
		return len(s) == 1 && !s[0].Listed && s[0].Err != nil && strings.Contains(s[0].Err.Error(), string(sharing.ReasonDisabled))
	}
	eventually(t, "the refusal while the kind is off", refused)

	on := sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.MCP: {Enabled: true, Endpoint: srv}}}
	gate.Configure(on)
	eventually(t, "the HTTP server's tools", func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__web__echo") })
	if h := out.Handed(); len(h) != 1 || h[0].Kind != string(sharing.MCP) {
		t.Fatalf("handed %+v; want one mcp client", h)
	}

	gate.Configure(sharing.Config{})
	eventually(t, "the withdrawal", func() bool {
		full, _ := declared(t, svc)
		return !slices.Contains(full, "mcp__web__echo") && len(out.Handed()) == 0 && gate.Live() == 0 && refused()
	})
}

// A configuration the component cannot run is refused at load.
func TestComponentRefusesBadConfig(t *testing.T) {
	for name, cfg := range map[string]mcp.Config{
		"bad name":  {Servers: map[string]mcp.ServerConfig{"a__b": {Command: []string{"x"}}}},
		"no cmd":    {Servers: map[string]mcp.ServerConfig{"a": {}}},
		"both":      {Servers: map[string]mcp.ServerConfig{"a": {Command: []string{"x"}, URL: "https://example.test/mcp"}}},
		"not http":  {Servers: map[string]mcp.ServerConfig{"a": {URL: "file:///etc/passwd"}}},
		"negatives": {Servers: map[string]mcp.ServerConfig{"a": {Command: []string{"x"}, MaxRestarts: -1}}},
	} {
		t.Run(name, func(t *testing.T) {
			root, _, _ := promptEnv(t)
			f, err := root.Use(mcp.Component, cfg)
			if err == nil {
				err = f.Wait()
			}
			if err == nil {
				t.Fatal("loaded")
			}
		})
	}
}

type preparedPlan struct {
	mode sandbox.Mode
	argv []string
}

// seam is a sandbox.Service that records each Prepare and, unless err is set,
// returns a plan that runs the stub as is.
type seam struct {
	mu    sync.Mutex
	plans []preparedPlan
	err   error
}

func (s *seam) Describe(context.Context) []sandbox.Status { return nil }
func (s *seam) Reprobe(context.Context) []sandbox.Status  { return nil }
func (s *seam) Prepare(_ context.Context, p sandbox.Policy, argv []string) (sandbox.Launch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.plans = append(s.plans, preparedPlan{p.Mode(), slices.Clone(argv)})
	if s.err != nil {
		return sandbox.Launch{}, s.err
	}
	return sandbox.Trusted("component test: the seam's plan of the stub MCP server"), nil
}

func (s *seam) prepared() []preparedPlan {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.plans)
}

// confine mounts the approval service over reg, a policy resolver that lets
// unconfinedKinds run unconfined, and a recording seam.
func confine(t *testing.T, root *cordis.Context, reg *approver, unconfinedKinds []string) *seam {
	t.Helper()
	s := &seam{}
	if _, err := approval.Key.Provide(root, approval.New(approval.Config{Registry: reg})); err != nil {
		t.Fatal(err)
	}
	if _, err := sandbox.ResolverKey.Provide(root, sandbox.Resolver(&sandboxtest.Resolver{UnconfinedKinds: unconfinedKinds})); err != nil {
		t.Fatal(err)
	}
	if _, err := sandbox.ServiceKey.Provide(root, sandbox.Service(s)); err != nil {
		t.Fatal(err)
	}
	return s
}

func mount(t *testing.T, root *cordis.Context, cfg mcp.Config) {
	t.Helper()
	child, err := root.Use(mcp.Component, cfg)
	if err == nil {
		err = child.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
}

func ptr[T any](v T) *T { return &v }

// DH-ADR-CONNECT-2: a server is confined by default and a plan the seam refuses
// starts nothing, as does an unconfined entry whose kind the resolver does not
// allow; neither falls back to an unconfined start.
func TestComponentRefusesUnconfinedFallback(t *testing.T) {
	bin := stubmcp.Build(t)
	for name, tc := range map[string]struct {
		srv       mcp.ServerConfig
		seamErr   error
		unconfine []string
		prepares  int
	}{
		"seam unavailable":       {srv: mcp.ServerConfig{Command: []string{bin}}, seamErr: errors.New("sandbox/unavailable: no backend"), prepares: 1},
		"unconfined not allowed": {srv: mcp.ServerConfig{Command: []string{bin}, Unconfined: true}},
	} {
		t.Run(name, func(t *testing.T) {
			root, svc, _ := promptEnv(t)
			s := confine(t, root, &approver{}, tc.unconfine)
			s.err = tc.seamErr
			mount(t, root, mcp.Config{Servers: map[string]mcp.ServerConfig{"stub": tc.srv}})
			r, _ := sandbox.ResolverKey.Lookup(root)
			eventually(t, "the start attempt", func() bool { return len(r.(*sandboxtest.Resolver).Helpers()) > 0 })
			time.Sleep(500 * time.Millisecond)
			if full, _ := declared(t, svc); slices.Contains(full, "mcp__stub__echo") {
				t.Fatalf("a refused plan started the server: %v", full)
			}
			if got := r.(*sandboxtest.Resolver).Helpers(); got[0].Kind != mcp.HelperKind || got[0].Unconfined != tc.srv.Unconfined {
				t.Fatalf("helper requests %+v", got)
			}
			if n := len(s.prepared()); n != tc.prepares {
				t.Fatalf("%d prepares, want %d", n, tc.prepares)
			}
		})
	}
}

// DH-D-CONNECT-2: under --safe a server starts only when its entry says
// disabled: false.
func TestComponentSafeModeStartsOnlyExplicitServers(t *testing.T) {
	bin := stubmcp.Build(t) // built first, so its directory outlives the server
	root, svc, _ := promptEnv(t)
	if _, err := launch.DataKey.Provide(root, launch.Data{Safe: true}); err != nil {
		t.Fatal(err)
	}
	s := confine(t, root, &approver{}, nil)
	mount(t, root, mcp.Config{Servers: map[string]mcp.ServerConfig{
		"off": {Command: []string{bin}},
		"on":  {Command: []string{bin}, Disabled: ptr(false)},
	}})
	eventually(t, "the explicit server", func() bool { full, _ := declared(t, svc); return slices.Contains(full, "mcp__on__echo") })
	full, _ := declared(t, svc)
	if slices.ContainsFunc(full, func(n string) bool { return strings.HasPrefix(n, "mcp__off__") }) || len(s.prepared()) != 1 {
		t.Fatalf("declared %v after %d starts: the default server ran under --safe", full, len(s.prepared()))
	}
}

// DH-D-CONNECT-9: an entry's disclosure fixes how its tools are declared
// whatever their count: summary defers a small server's, full declares a large
// one's in full, and an entry without one follows deferAbove. Any other value
// refuses the load.
func TestComponentDisclosurePerServer(t *testing.T) {
	bin := stubmcp.Build(t)
	root, svc, _ := promptEnv(t)
	confine(t, root, &approver{}, nil)
	mount(t, root, mcp.Config{DeferAbove: 3, Servers: map[string]mcp.ServerConfig{
		"small": {Command: []string{bin}, Disclosure: "summary"},
		"big":   {Command: []string{bin, "-tools", "5"}, Disclosure: "full"},
		"auto":  {Command: []string{bin, "-tools", "5"}},
	}})
	of := func(names []string, server string) int {
		n := 0
		for _, s := range names {
			if strings.HasPrefix(s, "mcp__"+server+"__") {
				n++
			}
		}
		return n
	}
	eventually(t, "the three servers' tools", func() bool {
		full, deferred := declared(t, svc)
		all := append(full, deferred...)
		return of(all, "small") == 1 && of(all, "big") == 6 && of(all, "auto") == 6
	})
	full, deferred := declared(t, svc)
	if of(full, "big") != 6 || of(deferred, "small") != 1 || of(deferred, "auto") != 6 || of(full, "small")+of(full, "auto")+of(deferred, "big") != 0 {
		t.Fatalf("full %v deferred %v; want big in full, small and auto deferred", full, deferred)
	}
	f, err := root.Use(mcp.Component, mcp.Config{Servers: map[string]mcp.ServerConfig{"x": {Command: []string{bin}, Disclosure: "eager"}}})
	if err == nil {
		err = f.Wait()
	}
	if err == nil || !strings.Contains(err.Error(), `disclosure "eager"`) {
		t.Fatalf("an unknown disclosure loaded: %v", err)
	}
}
