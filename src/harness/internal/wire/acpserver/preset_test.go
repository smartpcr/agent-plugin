package acpserver_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpserver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
)

// bound is the preset the log of session id's live agent records.
func bound(t *testing.T, reg agent.Registry, id string) string {
	t.Helper()
	a, ok := reg.Get(session.ID(id))
	if !ok {
		t.Fatalf("no agent for session %s", id)
	}
	return must(agentpreset.BindingOf(context.Background(), a.Session())).Preset
}

// Every ACP session is bound to its preset before session/new answers
// (DH-ADR-BUNDLE-3): the named one, else the registry's default, with that
// preset's tools declared to the agent; a resumed session gets back the preset
// it recorded, whatever the resuming server names.
func TestSessionIsBoundToItsPreset(t *testing.T) {
	root, reg, _ := newRegistry(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tooled := dial(t, must(acpserver.New(acpserver.Options{Owner: root, Agents: reg, Preset: "tooled"})), nil)
	plainSrv := must(acpserver.New(acpserver.Options{Owner: root, Agents: reg}))
	plain := dial(t, plainSrv, nil)
	must(tooled.Initialize(ctx))
	must(plain.Initialize(ctx))

	// A resume names the cwd the session recorded; another is invalid params.
	cwd := t.TempDir()
	id := must(tooled.NewSession(ctx, cwd))
	if got := bound(t, reg, id); got != "tooled" {
		t.Fatalf("session/new bound %q; want the named preset tooled", got)
	}
	if got := agentTools(t, root, reg, id); !slices.Contains(got, presetTool) {
		t.Fatalf("the tooled session's tools are %v; want %s", got, presetTool)
	}
	other := must(plain.NewSession(ctx, t.TempDir()))
	if got := bound(t, reg, other); got != "plain" {
		t.Fatalf("session/new with no preset named bound %q; want the default plain", got)
	}
	if got := agentTools(t, root, reg, other); slices.Contains(got, presetTool) {
		t.Fatalf("the default session sees %v; %s is the tooled preset's", got, presetTool)
	}

	must(0, tooled.CloseSession(ctx, id))
	must(0, plainSrv.ResumeSession(ctx, id, cwd, nil))
	if got := bound(t, reg, id); got != "tooled" {
		t.Fatalf("session/resume bound %q; want the recorded tooled", got)
	}
	if got := agentTools(t, root, reg, id); !slices.Contains(got, presetTool) {
		t.Fatalf("the resumed session's tools are %v; want %s back", got, presetTool)
	}
}

// A preset that cannot be bound, unknown or broken, fails session/new with
// data.code acp/preset-failed and publishes nothing.
func TestSessionNewRefusesAnUnboundablePreset(t *testing.T) {
	for _, preset := range []string{"missing", "broken"} {
		t.Run(preset, func(t *testing.T) {
			root, reg, _ := newRegistry(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			c := dial(t, must(acpserver.New(acpserver.Options{Owner: root, Agents: reg, Preset: preset})), nil)
			must(c.Initialize(ctx))
			if preset == "broken" {
				presets, _ := agentpreset.Key.Lookup(root)
				if info := must(presets.Resolve(preset)); info.Broken == "" {
					t.Fatalf("preset %s resolves unbroken: %+v", preset, info)
				}
			}
			_, err := c.NewSession(ctx, t.TempDir())
			if acpwire.Code(err) != acpwire.CodeApplication || acpwire.DataCode(err) != string(acpserver.CodePresetFailed) {
				t.Fatalf("session/new with preset %s: %v (code %d, data.code %q); want %d with %s",
					preset, err, acpwire.Code(err), acpwire.DataCode(err), acpwire.CodeApplication, acpserver.CodePresetFailed)
			}
			if n := len(reg.List()); n != 0 {
				t.Fatalf("%d agents live after the refusal", n)
			}
		})
	}
}
