package host

import (
	"context"
	"slices"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// HelperKind is the sandbox helper kind of a plugin process (Resolver.ForHelper).
const HelperKind = "plugin"

// Confined is the Spec.Prepare of a plugin confined by the sandbox on scope
// (extensions.md §6.3): each start asks the resolver for a helper policy whose
// one write root is stateDir, with the network only when net.outbound is
// granted, and the seam for the plan that confines argv under it. A missing
// resolver or seam refuses the start with sandbox/unavailable; nothing falls
// back to an unconfined plan. Where the seam refuses because the network denial
// cannot be enforced (sandbox/network-unenforceable, a Windows restricted token)
// the start is refused unless the entry accepted its unenforced effects
// (acceptUnenforced, DH-D-EXT-4); then it is planned again once with the network
// left unconfined. A backend that can deny the network keeps denying it.
func Confined(scope *cordis.Context, stateDir string, e plugin.Entry) func(ctx context.Context, argv []string) (sandbox.Launch, error) {
	req := sandbox.HelperRequest{
		Kind:       HelperKind,
		WriteRoots: []string{stateDir},
		// stateDir is the per-plugin directory the host creates, not a path
		// a user or configuration chose.
		Owned:   true,
		Network: slices.ContainsFunc(e.Grants, func(c plugin.Capability) bool { return c.Name == plugin.CapNetOutbound }),
	}
	return func(ctx context.Context, argv []string) (sandbox.Launch, error) {
		r, ok := sandbox.ResolverKey.Lookup(scope)
		if !ok {
			return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no sandbox policy resolver is mounted")
		}
		seam, ok := sandbox.ServiceKey.Lookup(scope)
		if !ok {
			return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no sandbox seam is mounted, so a plugin cannot start confined")
		}
		plan := func(req sandbox.HelperRequest) (sandbox.Launch, error) {
			p, err := r.ForHelper(ctx, req)
			if err != nil {
				return sandbox.Launch{}, err
			}
			return seam.Prepare(ctx, p, argv)
		}
		l, err := plan(req)
		if err != nil && !req.Network && e.AcceptUnenforced && herr.Kind(err) == sandbox.CodeNetworkUnenforceable {
			open := req
			open.Network = true
			return plan(open)
		}
		return l, err
	}
}
