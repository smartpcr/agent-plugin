//go:build dsh_bedrock || dsh_vertex || dsh_azure

package builtin

import (
	"fmt"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// The cloud route items (DH-D-LLM-7 to -9, C184 to C186) are built only under
// their tag (D-M5-3). Like the keyed routes, no shipped profile mounts them
// (composed_test.go): a configuration layer inserts one, host.sharing must enable
// model-request for its endpoint, and cli.headless's route selects it. None
// starts a sign-in (DH-ADR-41): each reads a credential the platform's own chain
// already holds.

// cloudModels is the route's model list from the configured names.
func cloudModels(name string, names []string) ([]llm.Model, error) {
	if len(names) == 0 {
		return nil, fmt.Errorf("%s: models is empty; name at least one model", name)
	}
	models := make([]llm.Model, 0, len(names))
	for _, m := range names {
		if m == "" {
			return nil, fmt.Errorf("%s: a model name is empty", name)
		}
		models = append(models, llm.Model{Name: m})
	}
	return models, nil
}

// cloudComponent is the component of the cloud route item name: it asks for the
// model-request permit, builds the transport under it, builds the credential
// clients of the configured credential origins (each asks the gate for a
// model-request permit to its origin, P-60 (b)), builds the route with build and
// registers it with the runtime until the item unloads.
func cloudComponent[C any](name string, origins func(C) []string, build func(ctx *cordis.Context, cfg C, tr *transport.Transport, chain *transport.Credentials) (llm.Route, error)) *cordis.Component {
	return cordis.Define(name, func(ctx *cordis.Context, cfg C) error {
		rt, err := llm.RuntimeKey.Get(ctx)
		if err != nil {
			return err
		}
		svc, err := egress.Key.Get(ctx)
		if err != nil {
			return err
		}
		gate, err := sharing.ConfiguredKey.Get(ctx)
		if err != nil {
			return err
		}
		permit, err := gate.PermitFor(ctx.Lifetime(), sharing.ModelRequest)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		tr, err := transport.New(svc, permit, transport.Options{Label: name, Owner: ctx.Lifetime()})
		if err != nil {
			permit.Release()
			return fmt.Errorf("%s: %w", name, err)
		}
		ask := func(origin string) (egress.Permit, error) {
			p, err := gate.PermitTo(ctx.Lifetime(), sharing.ModelRequest, origin)
			if err != nil {
				return nil, err
			}
			return p, nil
		}
		chain, err := transport.NewCredentials(svc, ask, origins(cfg), transport.Options{Label: name, Owner: ctx.Lifetime()})
		if err != nil {
			permit.Release()
			return fmt.Errorf("%s: %w", name, err)
		}
		route, err := build(ctx, cfg, tr, chain)
		if err != nil {
			permit.Release()
			return fmt.Errorf("%s: %w", name, err)
		}
		_, err = ctx.Effect(name+".register", func() (cordis.Disposer, error) {
			reg, err := rt.Register(name, route)
			if err != nil {
				permit.Release()
				return nil, err
			}
			return func() error { reg.Close(); permit.Release(); return nil }, nil
		})
		return err
	}, cordis.WithInject(llm.RuntimeKey.Name(), egress.Key.Name(), sharing.ConfiguredKey.Name()))
}
