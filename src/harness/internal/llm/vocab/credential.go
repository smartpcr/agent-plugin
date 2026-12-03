package vocab

// Credential names the credential a route sends, never its value: its kind
// ("api-key" or "account"), the secret reference it resolves and the origin it
// is released to. A request header records it, so a replayed or audited request
// tells which credential, and so which billing, it ran under.
type Credential struct {
	Kind   string `json:"kind"`
	Ref    string `json:"ref,omitempty"`
	Origin string `json:"origin,omitempty"`
}
