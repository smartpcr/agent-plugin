package builtin

import (
	"fmt"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/gemini"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/keyed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/openaichat"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/openairesp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// The keyed route items (DH-D-LLM-4, impl.md 23.1): each registers one keyed
// route over a vendor's API with an API key held as a secret reference. Like
// llm.deepseek, no shipped profile or preset mounts them (optional.yml, INV-G1):
// a configuration layer inserts one, host.sharing must enable model-request for
// its endpoint, and cli.headless's route selects it. Each asks for its permit as
// it loads, so it injects sharing.ConfiguredKey, like llm.deepseek.
const (
	OpenAIChatName      = "llm.openai-chat"
	OpenAIResponsesName = "llm.openai-responses"
	GeminiName          = "llm.gemini"
)

// KeyedConfig is the configuration of a keyed route item.
type KeyedConfig struct {
	// Route is the route's id; empty is the vendor's (openai-chat, ...). Two
	// items of one protocol need distinct ids, as the runtime serves each id
	// once: a provider added on the settings page takes its entry id.
	Route string `json:"route,omitempty"`
	// BaseURL overrides the vendor's API root (a gateway or a loopback test
	// server).
	BaseURL string `json:"baseURL,omitempty"`
	// Key is the API key's secret reference ("secret://..."); empty is the
	// vendor's default reference. The key itself never appears in configuration.
	Key string `json:"key,omitempty"`
	// Models are the route's model names; at least one is required.
	Models []string `json:"models"`
	// MaxConcurrent caps the route's concurrent attempts; zero is uncapped.
	MaxConcurrent int `json:"maxConcurrent,omitempty"`
}

// keyedRoute builds one vendor's keyed route; zero fields of the config are
// the vendor's defaults.
type keyedRoute func(keyed.Config) (llm.Route, error)

// keyedComponent is the component of the keyed route item name over build.
func keyedComponent(name string, build keyedRoute) *cordis.Component {
	return cordis.Define(name, func(ctx *cordis.Context, cfg KeyedConfig) error {
		rt, err := llm.RuntimeKey.Get(ctx)
		if err != nil {
			return err
		}
		secrets, err := secret.Key.Get(ctx)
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
		if cfg.MaxConcurrent < 0 {
			return fmt.Errorf("%s: maxConcurrent %d is negative", name, cfg.MaxConcurrent)
		}
		if len(cfg.Models) == 0 {
			return fmt.Errorf("%s: models is empty; name at least one model", name)
		}
		models := make([]llm.Model, 0, len(cfg.Models))
		for _, m := range cfg.Models {
			if m == "" {
				return fmt.Errorf("%s: a model name is empty", name)
			}
			models = append(models, llm.Model{Name: m})
		}
		var key secret.Ref
		if cfg.Key != "" {
			if key, err = secret.Parse(cfg.Key); err != nil {
				return fmt.Errorf("%s: key: %w", name, err)
			}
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
		route, err := build(keyed.Config{ID: vocab.RouteID(cfg.Route), BaseURL: cfg.BaseURL, Key: key, Secrets: secrets, Transport: tr,
			Models: models, MaxConcurrent: cfg.MaxConcurrent})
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
	}, cordis.WithInject(llm.RuntimeKey.Name(), secret.Key.Name(), egress.Key.Name(), sharing.ConfiguredKey.Name()))
}

// keyedItems are the keyed route catalogue items.
func keyedItems() []catalog.Item {
	cfg := reflect.TypeFor[KeyedConfig]()
	return []catalog.Item{
		{Name: OpenAIChatName, Component: keyedComponent(OpenAIChatName, openaichat.Route), Config: cfg},
		{Name: OpenAIResponsesName, Component: keyedComponent(OpenAIResponsesName, openairesp.Route), Config: cfg},
		{Name: GeminiName, Component: keyedComponent(GeminiName, gemini.Route), Config: cfg},
	}
}
