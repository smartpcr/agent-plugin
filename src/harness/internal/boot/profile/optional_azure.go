//go:build dsh_azure

package profile

// The Azure Entra route (DH-D-LLM-9) sends model requests to an Azure OpenAI
// resource with the operator's own Entra identity, so no shipped profile or preset
// mounts it (INV-M5-11): a configuration layer inserts it.
func init() {
	cloudOptional = append(cloudOptional, OptionalItem{Name: "llm.azure-entra", Owner: "A04", Reason: "Model route over a non-interactive Microsoft Entra identity, compiled in only under dsh_azure; a configuration layer inserts it"})
}
