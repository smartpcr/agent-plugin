//go:build dsh_bedrock

package profile

// The Bedrock route (DH-D-LLM-7) sends model requests to Amazon Bedrock with the
// operator's own AWS credentials, so no shipped profile or preset mounts it
// (INV-M5-11): a configuration layer inserts it.
func init() {
	cloudOptional = append(cloudOptional, OptionalItem{Name: "llm.bedrock", Owner: "A04", Reason: "Model route over the AWS standard credential chain, compiled in only under dsh_bedrock; a configuration layer inserts it"})
}
