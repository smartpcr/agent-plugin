package sdkserver

import (
	"context"
	"errors"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
)

// presets is the agent preset registry a request binds with: Options.Presets
// asked on each request, nil when there is none (an agent then runs with no
// preset's children, as before presets were served here).
func (s *Server) presets() *agentpreset.Registry {
	if s.o.Presets == nil {
		return nil
	}
	return s.o.Presets()
}

// presetID is the agent preset a fresh session runs under: the one asked for,
// else the registry's default; "" with no registry.
func (s *Server) presetID(asked string) string {
	if asked != "" {
		return asked
	}
	if r := s.presets(); r != nil {
		return r.Default()
	}
	return ""
}

// presetSetup is the agent's Setup that binds it to its agent preset before it
// is published (DH-ADR-BUNDLE-3), as the headless and acp carriers do: a fresh
// agent to preset, a resumed one to the preset its log recorded, else the one
// its header names. The preset's children (its tools among them) then serve the
// agent's scope. nil with no registry. An unknown or broken preset fails the
// Setup, and Create or Resume rolls the agent back.
func (s *Server) presetSetup(ctx context.Context, preset string, cause agentpreset.Cause) agent.SetupFunc {
	reg := s.presets()
	if reg == nil {
		return nil
	}
	return func(sc *cordis.Context, a agent.Agent) (func() error, error) {
		sess, live := s.o.Sessions.Get(a.Ref().Session)
		own, ok := a.(interface{ OwnScope() *scope.Scope })
		if !live || !ok {
			return nil, errors.New("sdkserver: the agent's scope or session cannot be bound to a preset")
		}
		id := preset
		if cause == agentpreset.CauseResume {
			b, err := agentpreset.BindingOf(ctx, a.Session())
			if err != nil {
				return nil, err
			}
			if id = b.Preset; id == "" {
				id = a.Session().Header().Preset
			}
		}
		if _, err := reg.Bind(ctx, agentpreset.Target{Session: sess, Scope: own.OwnScope(), Owner: sc}, id, cause); err != nil {
			return nil, fmt.Errorf("sdkserver: agent preset %q: %w", id, err)
		}
		return nil, nil
	}
}
