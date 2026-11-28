// Package access is area A19's contract of who may do what (docs/harness/areas/api.md
// §6.1). It holds the principal, which host.auth puts on every admitted peer
// (DH-D-HOST-2), the access rule a route or stream source declares (DH-D-API-3, C59),
// and host.access, the decision function with no registered policy: the owner is
// allowed and every other principal denied. Policies arrive with the first route
// that needs one.
package access

// Principal is who a request acts as. Kind KindOwner is built in and has no ID.
type Principal struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"`
}

// KindOwner is the person who started the host.
const KindOwner = "owner"

// OwnerPrincipal is the owner principal. The name Owner belongs to the owner-only
// Rule (api.md §6.1; architecture.md §4.2).
func OwnerPrincipal() Principal { return Principal{Kind: KindOwner} }

// IsOwner reports whether p is the owner.
func (p Principal) IsOwner() bool { return p.Kind == KindOwner }
