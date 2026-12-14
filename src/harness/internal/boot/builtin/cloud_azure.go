//go:build dsh_azure

package builtin

import (
	"fmt"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/azureentra"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// AzureEntraName is the Azure OpenAI route item authenticated by Microsoft Entra
// ID (DH-D-LLM-9, C186).
const AzureEntraName = "llm.azure-entra"

// AzureEntraConfig is the configuration of the Azure Entra route item. It names
// no credential: a non-interactive identity on the machine supplies it, and the
// token is shared through the home's secrets directory.
type AzureEntraConfig struct {
	// Route is the route's id; empty is "azure-entra".
	Route string `json:"route,omitempty"`
	// Endpoint is the Azure OpenAI resource root; required.
	Endpoint string `json:"endpoint"`
	// Wire is the driver: "openai-chat" (empty) or "openai-responses".
	Wire string `json:"wire,omitempty"`
	// APIVersion is the api-version; empty is the driver's default.
	APIVersion string `json:"apiVersion,omitempty"`
	// Identity is the credential kind: "client-secret" (empty),
	// "client-certificate", "workload-identity" or "managed-identity"; "azure-cli"
	// is refused at the attempt (az's requests would bypass egress, P-60).
	Identity string `json:"identity,omitempty"`
	// TenantID and ClientID override AZURE_TENANT_ID and AZURE_CLIENT_ID.
	TenantID string `json:"tenantId,omitempty"`
	ClientID string `json:"clientId,omitempty"`
	// Models are the deployment names; at least one is required.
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
		Name:   AzureEntraName,
		Config: reflect.TypeFor[AzureEntraConfig](),
		Component: cloudComponent(AzureEntraName, func(cfg AzureEntraConfig) []string { return cfg.CredentialOrigins },
			func(ctx *cordis.Context, cfg AzureEntraConfig, tr *transport.Transport, chain *transport.Credentials) (llm.Route, error) {
				layout, ok := home.Key.Lookup(ctx)
				if !ok {
					return llm.Route{}, fmt.Errorf("mounted without the launch's home (%s), which holds the shared token", home.Key.Name())
				}
				if cfg.MaxConcurrent < 0 {
					return llm.Route{}, fmt.Errorf("maxConcurrent %d is negative", cfg.MaxConcurrent)
				}
				models, err := cloudModels(AzureEntraName, cfg.Models)
				if err != nil {
					return llm.Route{}, err
				}
				return azureentra.Route(azureentra.Config{ID: vocab.RouteID(cfg.Route), Endpoint: cfg.Endpoint, Wire: llm.Wire(cfg.Wire),
					APIVersion: cfg.APIVersion, Identity: azureentra.Identity{Kind: cfg.Identity, TenantID: cfg.TenantID, ClientID: cfg.ClientID},
					Dir: layout.Secrets(), Chain: chain, Transport: tr, Models: models, MaxConcurrent: cfg.MaxConcurrent})
			}),
	})
}
