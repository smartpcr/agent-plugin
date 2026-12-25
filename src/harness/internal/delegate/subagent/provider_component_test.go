package subagent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/acp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/claudecode"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/codex"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/sdkchild"
	subagenttools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubacp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// recordingSeam is a sandbox seam that records what it is asked to plan and
// plans it as launch.
type recordingSeam struct {
	policies []sandbox.Policy
	argv     [][]string
	launch   sandbox.Launch
}

func (s *recordingSeam) Describe(context.Context) []sandbox.Status { return nil }
func (s *recordingSeam) Reprobe(context.Context) []sandbox.Status  { return nil }
func (s *recordingSeam) Prepare(_ context.Context, p sandbox.Policy, argv []string) (sandbox.Launch, error) {
	s.policies, s.argv = append(s.policies, p), append(s.argv, argv)
	return s.launch, nil
}

// DH-D-SUBAGENT-7/8: subagent.acp, subagent.sdk-child, subagent.codex and
// subagent.claude-code publish their
// configured runner under subagent.RunnerKey for a target naming it, and
// publish nothing under --safe or when no launch data says safe mode is off;
// a bad config refuses the load.
func TestProviderComponentsPublishTheirRunner(t *testing.T) {
	load := func(t *testing.T, root *cordis.Context, c *cordis.Component, cfg any) (*cordis.Context, error) {
		f, err := root.Use(c, cfg)
		if err == nil {
			err = f.Wait()
			t.Cleanup(f.Dispose)
		}
		return root, err
	}
	use := func(t *testing.T, safe bool, c *cordis.Component, cfg any) (*cordis.Context, error) {
		root := cordis.New()
		if _, err := launch.DataKey.Provide(root, launch.Data{Safe: safe}); err != nil {
			t.Fatal(err)
		}
		return load(t, root, c, cfg)
	}
	for _, tc := range []struct {
		name, provider string
		c              *cordis.Component
		cfg, bad       any
	}{
		{"codex", "codex", codex.Component, codex.Config{Mode: codex.ModeAsk}, codex.Config{Mode: "always"}},
		{"claude-code", "claude", claudecode.Component, claudecode.Config{Name: "claude"}, claudecode.Config{Mode: "yolo"}},
		{"acp", "acp", acp.Component, acp.Config{Command: "agent"}, acp.Config{}},
		{"sdk-child", "dsh-sdk", sdkchild.Component, sdkchild.Config{Home: t.TempDir()}, sdkchild.Config{Home: "rel"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := use(t, false, tc.c, tc.cfg)
			if err != nil {
				t.Fatal(err)
			}
			r, ok := subagent.RunnerKey(tc.provider).Lookup(root)
			if !ok || r.Provider() != tc.provider {
				t.Fatalf("runner %q = %v, %v", tc.provider, r, ok)
			}
			if root, err = use(t, true, tc.c, tc.cfg); err != nil {
				t.Fatal(err)
			}
			if r, ok := subagent.RunnerKey(tc.provider).Lookup(root); ok {
				t.Fatalf("--safe published %v", r)
			}
			// No launch data: the safe flag is unknown, so the provider stays off.
			if root, err = load(t, cordis.New(), tc.c, tc.cfg); err != nil {
				t.Fatal(err)
			}
			if r, ok := subagent.RunnerKey(tc.provider).Lookup(root); ok {
				t.Fatalf("no launch data published %v", r)
			}
			if _, err := use(t, false, tc.c, tc.bad); err == nil {
				t.Fatal("a bad config loaded")
			}
		})
	}
}

// The host's Prepare plans the run's argv under the policy the resolver
// issues for the creator's session at the run's mode; with no resolver or no
// seam it refuses sandbox/unavailable instead of running unconfined.
func TestConfinedPlansUnderTheCreatorsPolicy(t *testing.T) {
	root := cordis.New()
	if _, ok := external.HostOf(root); ok {
		t.Fatal("a scope with no launch data has a host")
	}
	if _, err := launch.DataKey.Provide(root, launch.Data{}); err != nil {
		t.Fatal(err)
	}
	h, ok := external.HostOf(root)
	if !ok || h.Registry != nil || h.Secrets != nil {
		t.Fatalf("host of a bare scope = %+v, %v", h, ok)
	}
	req := subagent.RunRequest{Creator: agent.Ref{Session: "lead", Incarnation: 1}, Sandbox: sandbox.ReadOnly}
	argv := []string{"codex", "app-server"}
	if _, err := h.Prepare(context.Background(), req, argv); !errors.Is(err, herr.New(sandbox.CodeUnavailable, "")) {
		t.Fatalf("no resolver = %v", err)
	}
	if _, err := sandbox.ResolverKey.Provide(root, sandbox.Resolver(&sandboxtest.Resolver{Default: sandbox.WorkspaceWrite})); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Prepare(context.Background(), req, argv); !errors.Is(err, herr.New(sandbox.CodeUnavailable, "")) {
		t.Fatalf("no seam = %v", err)
	}
	seam := &recordingSeam{}
	if _, err := sandbox.ServiceKey.Provide(root, sandbox.Service(seam)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Prepare(context.Background(), req, argv); err != nil {
		t.Fatal(err)
	}
	if len(seam.argv) != 1 || !slices.Equal(seam.argv[0], argv) || seam.policies[0].Mode() != sandbox.ReadOnly {
		t.Fatalf("seam planned %q under %+v", seam.argv, seam.policies)
	}
}

// DH-D-SUBAGENT-10: an isolated run is planned with its own roots as the only
// write roots, not its creator's; on Windows with its checkout alone, the one the
// host made. So is one of full access; a read-only run stays read-only.
//
//dsh:test DH-T-SUBAGENT-32
func TestConfinedNarrowsAnIsolatedRunToItsRoots(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	resolver, seam := &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite}, &recordingSeam{}
	must(sandbox.ResolverKey.Provide(root, sandbox.Resolver(resolver)))
	must(sandbox.ServiceKey.Provide(root, sandbox.Service(seam)))
	checkout, gitDir := t.TempDir(), t.TempDir()
	req := subagent.RunRequest{Creator: agent.Ref{Session: "lead", Incarnation: 1}, Sandbox: sandbox.WorkspaceWrite, WriteRoots: []string{checkout, gitDir}}
	must(external.Confined(root)(bg, req, []string{"codex"}))
	req.Sandbox = sandbox.ReadOnly
	must(external.Confined(root)(bg, req, []string{"codex"}))
	req.Sandbox = sandbox.DangerFullAccess
	must(external.Confined(root)(bg, req, []string{"codex"}))

	want := []string{checkout, gitDir}
	if runtime.GOOS == "windows" {
		want = want[:1]
	}
	hs := resolver.Helpers()
	if len(hs) != 2 {
		t.Fatalf("helper policies asked for: %+v", hs)
	}
	for _, h := range hs {
		if h.Session != "lead" || !slices.Equal(h.WriteRoots, want) || h.Owned != (runtime.GOOS == "windows") {
			t.Fatalf("helper policy asked for: %+v", h)
		}
	}
	if len(seam.policies) != 3 || seam.policies[0].Mode() != sandbox.WorkspaceWrite || seam.policies[1].Mode() != sandbox.ReadOnly ||
		seam.policies[2].Mode() != sandbox.WorkspaceWrite {
		t.Fatalf("planned under %+v", seam.policies)
	}
}

// Stage 5.2 scenario "ACP and dsh-sdk children mount from a layer": a user
// layer file that mounts the manager, subagent.acp over stubacp,
// subagent.sdk-child over the real dsh (testkit/dshbin) and two tool.subagent
// targets naming their runners, stacked by profile.Stack and loaded by the
// loader over the binary's catalogue as boot does, with the host's sandbox
// seams; a
// lead whose model calls both tools gets each child's answer, each start is
// planned through the seam and each run settles completed under its provider.
// The same layer under --safe publishes neither runner: both tool calls are
// refused subagent/unavailable and no start is planned.
func TestACPAndDshSDKChildrenMountFromALayer(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the dsh binary")
	}
	cat := must(builtin.Catalog())
	home := temphome.New(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: text\ndata: {\"text\":\"sdk done\"}\n\n")
		fmt.Fprint(w, "event: finish\ndata: {\"reason\":\"stop\"}\n\n")
	}))
	t.Cleanup(srv.Close)
	temphome.Layer(t, home.Root(), profile.SDK,
		"- insert:\n    - id: route\n      name: llm.testkit-route\n      config:\n        id: fake\n        url: "+strconv.Quote(srv.URL)+"\n")
	// The parent's user layer, in its own home: the layer a user adds to mount
	// both providers behind two delegation targets.
	parent := t.TempDir()
	stub := stubacp.Env + "=" + string(must(json.Marshal(stubacp.Script{Replies: []string{"acp done"}})))
	temphome.UserLayer(t, parent, "- insert:\n"+
		"    - id: manager\n      name: "+subagent.Name+"\n      config: {maxDepth: 2}\n"+
		"    - id: acp\n      name: "+acp.ComponentName+"\n      config:\n        command: "+strconv.Quote(must(os.Executable()))+
		"\n        env: ["+strconv.Quote(stub)+"]\n"+
		"    - id: sdk\n      name: "+sdkchild.ComponentName+"\n      config:\n        binary: "+strconv.Quote(dshbin.Path(t, "testhook"))+
		"\n        home: "+strconv.Quote(home.Root())+"\n        stopGrace: 5000000000\n"+
		"    - id: acpkid\n      name: "+subagenttools.TargetName+"\n      config: {instance: acpkid, runner: acp}\n"+
		"    - id: sdkkid\n      name: "+subagenttools.TargetName+"\n      config: {instance: sdkkid, runner: dsh-sdk, routes: [fake]}\n")
	// A target starts its child in the caller's directory: a scratch one.
	t.Chdir(t.TempDir())
	routes := must(llm.NewCatalogue("fake", llm.Entry{ID: "fake", Route: "fake", Model: fakemodel.ModelName,
		Wire: llm.WireOpenAIChat, DisplayName: "fake", ContextWindow: 1000}))
	acpCall := `{"description":"acp","prompt":"go","wait":true}`
	sdkCall := `{"description":"sdk","prompt":"go","provider":"fake","wait":true}`
	layer := func(t *testing.T, safe bool) (*env, *recordingSeam) {
		e := newEnv(t,
			fakemodel.Calls(fakemodel.Tool("c1", "subagent_acpkid", acpCall)),
			fakemodel.Calls(fakemodel.Tool("c2", "subagent_sdkkid", sdkCall)),
			fakemodel.Reply("done"))
		seam := &recordingSeam{launch: subprocesstest.Launch}
		must(launch.DataKey.Provide(e.root, launch.Data{Safe: safe}))
		must(sandbox.ServiceKey.Provide(e.root, sandbox.Service(seam)))
		must(llm.CatalogueKey.Provide(e.root, routes))
		must(agent.Agents.Provide(e.root, e.reg))
		e.mountBoundary()
		// As boot does: the profile's stack with the user layer, under the
		// launch's --safe, loaded by the loader over the binary's catalogue.
		layers, issues, err := profile.Stack(profile.Definition{Name: "m5-children"}, profile.Sources{Home: parent, Safe: safe})
		if err != nil || len(issues) > 0 {
			t.Fatalf("the layer: %v %v", err, issues)
		}
		// The test's tree is not a boot root, so the stacked layers (whose
		// operations Stack already read) load as values in a nested loader.
		for i := range layers {
			layers[i].Path, layers[i].Writable = "", false
		}
		host := must(loader.New(e.root, loader.Options{Resolver: cat}, layers...))
		host.WaitAll()
		var ids []string
		for _, entry := range host.Entries() {
			if !host.Active(entry) {
				fiber := host.Fiber(entry)
				var cause error
				if fiber != nil {
					cause = fiber.Err()
				}
				t.Fatalf("entry %s did not load: %v", entry.ID(), cause)
			}
			ids = append(ids, entry.ID())
		}
		if want := []string{"manager", "acp", "sdk", "acpkid", "sdkkid"}; !slices.Equal(ids, want) {
			t.Fatalf("the layer loaded %v, want %v", ids, want)
		}
		return e, seam
	}
	lead := func(e *env) {
		var rt subagent.Runtime
		var owner *cordis.Context
		must(0, must(e.root.Inject([]string{subagent.Key.Name()}, func(ctx *cordis.Context) (err error) {
			owner = ctx
			rt, err = subagent.Key.Get(ctx)
			return err
		})).Wait())
		// The lead's run starts the stubacp child and a freshly built dsh, which
		// takes as long as the host's load makes it, so the wait has no fixed
		// bound: it ends a minute (or a tenth of what is left, when shorter)
		// before go test's -timeout, so a hang fails here and not as the
		// binary's timeout panic.
		ctx := t.Context()
		if end, ok := t.Deadline(); ok {
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, end.Add(-min(time.Minute, time.Until(end)/10)))
			defer cancel()
		}
		r, err := must(rt.Start(owner, e.spec("lead"))).Result(ctx)
		if err != nil {
			t.Fatalf("result: %v; tool results %v", err, e.toolResults("lead"))
		}
		if r.Stop != subagent.StopCompleted || r.Output != "done" {
			t.Fatalf("lead settled %+v; tool results %v", r, e.toolResults("lead"))
		}
	}

	e, seam := layer(t, false)
	lead(e)
	res := e.toolResults("lead")
	if len(res) != 2 {
		t.Fatalf("lead's tool results %v", res)
	}
	runs := e.ledgerOf("lead").Runs
	for i, tc := range []struct{ provider, answer string }{{"acp", "acp done"}, {"dsh-sdk", "sdk done"}} {
		if !strings.Contains(res[i], `\"kind\":\"settled\"`) || !strings.Contains(res[i], tc.answer) {
			t.Fatalf("the %s target answered %s", tc.provider, res[i])
		}
		if len(runs) != 2 || runs[i].Provider != tc.provider || runs[i].Stop != subagent.StopCompleted {
			t.Fatalf("%s settled %+v", tc.provider, runs)
		}
	}
	if len(seam.argv) != 2 {
		t.Fatalf("the seam planned %q", seam.argv)
	}

	e, seam = layer(t, true)
	lead(e)
	res = e.toolResults("lead")
	if len(res) != 2 {
		t.Fatalf("lead's tool results under --safe %v", res)
	}
	for _, r := range res {
		if !strings.Contains(r, string(subagent.CodeUnavailable)) {
			t.Fatalf("under --safe a target answered %s", r)
		}
	}
	if len(seam.argv) != 0 || len(e.ledgerOf("lead").Runs) != 0 {
		t.Fatalf("--safe planned %q, ran %+v", seam.argv, e.ledgerOf("lead").Runs)
	}
}
