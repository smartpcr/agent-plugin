package subagent_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/claudecode"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/codex"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// recordingSeam is a sandbox seam that records what it is asked to plan.
type recordingSeam struct {
	policies []sandbox.Policy
	argv     [][]string
}

func (s *recordingSeam) Describe(context.Context) []sandbox.Status { return nil }
func (s *recordingSeam) Reprobe(context.Context) []sandbox.Status  { return nil }
func (s *recordingSeam) Prepare(_ context.Context, p sandbox.Policy, argv []string) (sandbox.Launch, error) {
	s.policies, s.argv = append(s.policies, p), append(s.argv, argv)
	return sandbox.Launch{}, nil
}

// DH-D-SUBAGENT-8: subagent.codex and subagent.claude-code publish their
// configured runner under subagent.RunnerKey for a target naming it, and
// publish nothing under --safe; a bad mode refuses the load.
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
				t.Fatal("a bad mode loaded")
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
