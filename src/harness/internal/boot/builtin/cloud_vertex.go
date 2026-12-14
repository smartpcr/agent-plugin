//go:build dsh_vertex

package builtin

import (
	"fmt"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/vertex"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
)

// VertexName is the Vertex AI route item (DH-D-LLM-8, C185).
const VertexName = "llm.vertex"

// VertexConfig is the configuration of the Vertex route item. It names no
// credential: the Google application-default credentials on the machine supply it.
type VertexConfig struct {
	// Route is the route's id; empty is "vertex".
	Route string `json:"route,omitempty"`
	// Project is the Google Cloud project id; required.
	Project string `json:"project"`
	// Location is the Vertex location ("us-central1", "global"); required.
	Location string `json:"location"`
	// Wire is the driver: "gemini" (empty) or "anthropic-messages".
	Wire string `json:"wire,omitempty"`
	// Endpoint overrides the API root ("https://host/v1"); empty is the location's.
	Endpoint string `json:"endpoint,omitempty"`
	// Models are the Vertex model ids; at least one is required.
	Models []string `json:"models"`
	// CredentialOrigins are the origins (scheme://host[:port]) the credential chain
	// reaches; each must be listed under sharing.kinds.model-request.origins (P-60).
	// None by default: a chain request to an unlisted origin is refused.
	CredentialOrigins []string `json:"credentialOrigins,omitempty"`
	// MaxConcurrent caps the route's concurrent attempts; zero is uncapped.
	MaxConcurrent int `json:"maxConcurrent,omitempty"`
}

func init() {
	cloud = append(cloud, catalog.Item{
		Name:   VertexName,
		Config: reflect.TypeFor[VertexConfig](),
		Component: cloudComponent(VertexName, func(cfg VertexConfig) []string { return cfg.CredentialOrigins },
			func(_ *cordis.Context, cfg VertexConfig, tr *transport.Transport, chain *transport.Credentials) (llm.Route, error) {
				if cfg.MaxConcurrent < 0 {
					return llm.Route{}, fmt.Errorf("maxConcurrent %d is negative", cfg.MaxConcurrent)
				}
				models, err := cloudModels(VertexName, cfg.Models)
				if err != nil {
					return llm.Route{}, err
				}
				return vertex.Route(vertex.Config{ID: vocab.RouteID(cfg.Route), Project: cfg.Project, Location: cfg.Location,
					Wire: llm.Wire(cfg.Wire), Endpoint: cfg.Endpoint, Chain: chain, Transport: tr, Models: models, MaxConcurrent: cfg.MaxConcurrent})
			}),
	})
}
