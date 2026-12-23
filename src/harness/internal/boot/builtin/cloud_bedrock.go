//go:build dsh_bedrock

package builtin

import (
	"fmt"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/bedrock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
)

// BedrockName is the Bedrock route item (DH-D-LLM-7, C184).
const BedrockName = "llm.bedrock"

// BedrockConfig is the configuration of the Bedrock route item. It names no
// credential: the AWS standard chain on the machine supplies it.
type BedrockConfig struct {
	// Route is the route's id; empty is "bedrock".
	Route string `json:"route,omitempty"`
	// Region is the signing region; empty is the chain's (AWS_REGION, the profile).
	Region string `json:"region,omitempty"`
	// Endpoint overrides the runtime's base URL; empty is the chain's endpoint
	// override or the regional endpoint.
	Endpoint string `json:"endpoint,omitempty"`
	// Profile selects a shared-config profile; empty is the chain's default.
	Profile string `json:"profile,omitempty"`
	// Models are the Bedrock model ids; at least one is required.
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
		Name:   BedrockName,
		Config: reflect.TypeFor[BedrockConfig](),
		Component: cloudComponent(BedrockName, func(cfg BedrockConfig) []string { return cfg.CredentialOrigins },
			func(_ *cordis.Context, cfg BedrockConfig, tr *transport.Transport, chain *transport.Credentials) (llm.Route, error) {
				if cfg.MaxConcurrent < 0 {
					return llm.Route{}, fmt.Errorf("maxConcurrent %d is negative", cfg.MaxConcurrent)
				}
				models, err := cloudModels(BedrockName, cfg.Models)
				if err != nil {
					return llm.Route{}, err
				}
				return bedrock.Route(bedrock.Config{ID: vocab.RouteID(cfg.Route), Region: cfg.Region, Endpoint: cfg.Endpoint,
					Profile: cfg.Profile, Chain: chain, Transport: tr, Models: models, MaxConcurrent: cfg.MaxConcurrent})
			}),
	})
}
