package subagent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/acp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/claudecode"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/codex"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/sdkchild"
	subagenttools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubacp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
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
// publish nothing under --safe; a bad config refuses the load.
func TestProviderComponentsPublishTheirRunner(t *testing.T) {
	use := func(t *testing.T, safe bool, c *cordis.Component, cfg any) (*cordis.Context, error) {
		root := cordis.New()
		if _, err := launch.DataKey.Provide(root, launch.Data{Safe: safe}); err != nil {
			t.Fatal(err)
		}
		f, err := root.Use(c, cfg)
		if err == nil {
			err = f.Wait()
			t.Cleanup(f.Dispose)
		}
		return root, err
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

// Stage 5.2 scenario "ACP and dsh-sdk children mount from a layer":
// subagent.acp over stubacp and subagent.sdk-child over the real dsh
// (testkit/dshbin), loaded with the host's sandbox seams, publish the runners
// two targets name; each run plans its start through the seam and settles
// completed under its provider. Under --safe neither publishes a runner, so
// a target naming one is refused subagent/unavailable and no start is planned.
func TestACPAndDshSDKChildrenMountFromALayer(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the dsh binary")
	}
	home := temphome.New(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: text\ndata: {\"text\":\"sdk done\"}\n\n")
		fmt.Fprint(w, "event: finish\ndata: {\"reason\":\"stop\"}\n\n")
	}))
	t.Cleanup(srv.Close)
	temphome.Layer(t, home.Root(), profile.SDK,
		"- insert:\n    - id: route\n      name: llm.testkit-route\n      config:\n        id: fake\n        url: "+strconv.Quote(srv.URL)+"\n")
	acpCfg := acp.Config{Command: must(os.Executable()),
		Env: []string{stubacp.Env + "=" + string(must(json.Marshal(stubacp.Script{Replies: []string{"acp done"}})))}}
	sdkCfg := sdkchild.Config{Binary: dshbin.Path(t, "testhook"), Home: home.Root(), StopGrace: 5 * time.Second}
	mount := func(t *testing.T, safe bool) (*cordis.Context, *recordingSeam) {
		root, seam := cordis.New(), &recordingSeam{launch: subprocesstest.Launch}
		must(launch.DataKey.Provide(root, launch.Data{Safe: safe}))
		must(sandbox.ResolverKey.Provide(root, sandbox.Resolver(&sandboxtest.Resolver{Default: sandbox.WorkspaceWrite})))
		must(sandbox.ServiceKey.Provide(root, sandbox.Service(seam)))
		for _, u := range []struct {
			c   *cordis.Component
			cfg any
		}{{acp.Component, acpCfg}, {sdkchild.Component, sdkCfg}} {
			f := must(root.Use(u.c, u.cfg))
			must(0, f.Wait())
			t.Cleanup(f.Dispose)
		}
		return root, seam
	}

	root, seam := mount(t, false)
	e := newEnv(t)
	lead := e.rootAgent("lead")
	_, c := e.component("C")
	for i, tc := range []struct{ provider, answer string }{{"acp", "acp done"}, {"dsh-sdk", "sdk done"}} {
		r, ok := subagent.RunnerKey(tc.provider).Lookup(root)
		if !ok {
			t.Fatalf("no %s runner", tc.provider)
		}
		if tc.provider == "dsh-sdk" {
			r = inHome{Runner: r, dir: t.TempDir()}
		}
		spec := e.childOf(tc.provider, lead)
		spec.Model, spec.Runner = nil, r
		if res := settled(t, must(e.rt.Start(c, spec))); res.Stop != subagent.StopCompleted || res.Output != tc.answer {
			t.Fatalf("%s result %+v", tc.provider, res)
		}
		if run := e.ledgerOf("lead").Runs[i]; run.Provider != tc.provider || run.Stop != subagent.StopCompleted {
			t.Fatalf("%s settled %+v", tc.provider, run)
		}
	}
	if len(seam.argv) != 2 {
		t.Fatalf("the seam planned %q", seam.argv)
	}

	root, seam = mount(t, true)
	caller := tools.Run{CallID: "call-1", Agent: lead}
	for _, p := range []string{"acp", "dsh-sdk"} {
		tg := subagenttools.NewTarget(e.rt, nil, subagenttools.Config{Instance: p, Runner: p}, nil, local.Spawn()).
			WithRunners(func(p string) subagent.Runner { r, _ := subagent.RunnerKey(p).Lookup(root); return r })
		if _, err := tg.Delegate(context.Background(), subagenttools.DelegateIn{Description: "x", Prompt: "x"}, caller); !errors.Is(err, subagent.ErrUnavailable) {
			t.Fatalf("%s under --safe = %v", p, err)
		}
	}
	if len(seam.argv) != 0 || len(e.ledgerOf("lead").Runs) != 2 {
		t.Fatalf("--safe planned %q", seam.argv)
	}
}
