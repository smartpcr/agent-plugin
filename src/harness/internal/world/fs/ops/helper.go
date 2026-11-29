package ops

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/policy"
)

// HelperResolver is a resolver of its own for a compiled-in component that
// starts a helper child (a client route's client): its ForHelper lets each kind
// of unconfined (mapped to its reason) run unconfined and refuses every other
// kind that asks to. The resolver package is importable only from here, so a
// catalogue item outside ops builds it through this function; the kinds are the
// caller's compiled-in values, never a configuration layer's
// (policy.Config.UnconfinedHelpers).
func HelperResolver(owner *cordis.Context, unconfined map[string]string) (sandbox.Resolver, error) {
	return policy.New(policy.Config{UnconfinedHelpers: unconfined}, policy.Deps{Owner: owner})
}
