//go:build dsh_vertex

package profile

// The Vertex route (DH-D-LLM-8) sends model requests to Google Cloud's Vertex AI
// with the operator's own application-default credentials, so no shipped profile
// or preset mounts it (INV-M5-11): a configuration layer inserts it.
func init() {
	cloudOptional = append(cloudOptional, OptionalItem{Name: "llm.vertex", Owner: "A04", Reason: "Model route over the Google application-default credentials, compiled in only under dsh_vertex; a configuration layer inserts it"})
}
