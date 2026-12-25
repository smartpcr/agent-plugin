package external

import (
	"context"
	"runtime"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Prepare plans one argv of run req under the host's sandbox.
type Prepare func(ctx context.Context, req subagent.RunRequest, argv []string) (sandbox.Launch, error)

// Host is what a provider component starts its runs through.
type Host struct {
	Prepare  Prepare
	Registry *subprocess.Registry
	Secrets  subprocess.SecretNames
	// Home is the host's own harness home; "" when unknown.
	Home string
}

// HostOf is the host seams of a provider component loaded in scope; false
// under --safe, where an external provider publishes no runner
// (DH-D-SUBAGENT-8: a provider is off unless a layer turns it on, and safe
// mode turns it off again). It fails closed: with no launch data mounted the
// safe flag is unknown, so it is treated as set.
func HostOf(scope *cordis.Context) (Host, bool) {
	ld, ok := launch.DataKey.Lookup(scope)
	if !ok || ld.Safe {
		return Host{}, false
	}
	h := Host{Prepare: Confined(scope), Home: ld.Home}
	if procs, ok := launch.ProcessesKey.Lookup(scope); ok {
		h.Registry = procs
	}
	if s, ok := secret.Key.Lookup(scope); ok && s != nil {
		h.Secrets = s
	}
	return h, true
}

// isolated is p with the write roots of an isolated run in place of the creator's,
// whose workspace is the user's checkout. A read-only policy has none to narrow; one
// of full access is narrowed too. On Windows the run writes the checkout alone, which
// the host made and may grant without asking: a write root nobody granted is refused
// there, and the repository's Git directory is the user's.
func isolated(ctx context.Context, r sandbox.Resolver, req subagent.RunRequest, p sandbox.Policy) (sandbox.Policy, error) {
	if len(req.WriteRoots) == 0 || p.Mode() == sandbox.ReadOnly {
		return p, nil
	}
	h := sandbox.HelperRequest{Session: req.Creator.Session, Kind: "subagent-isolated", WriteRoots: req.WriteRoots, Network: p.Network()}
	if runtime.GOOS == "windows" {
		h.WriteRoots, h.Owned = req.WriteRoots[:1], true
	}
	return r.ForHelper(ctx, h)
}

// Confined plans argv the way the host plans its own commands: the policy
// the sandbox resolver issues for the creator's session at the run's mode,
// narrowed to the run's own write roots for an isolated one, then the sandbox
// seam's plan under it. A missing resolver or seam refuses
// the start with sandbox/unavailable; nothing falls back to an unconfined
// plan.
func Confined(scope *cordis.Context) Prepare {
	return func(ctx context.Context, req subagent.RunRequest, argv []string) (sandbox.Launch, error) {
		r, ok := sandbox.ResolverKey.Lookup(scope)
		if !ok {
			return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no sandbox policy resolver is mounted")
		}
		p, err := r.Resolve(ctx, sandbox.Request{Session: req.Creator.Session, Mode: req.Sandbox})
		if err != nil {
			return sandbox.Launch{}, err
		}
		if p, err = isolated(ctx, r, req, p); err != nil {
			return sandbox.Launch{}, err
		}
		seam, ok := sandbox.ServiceKey.Lookup(scope)
		if !ok {
			return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no sandbox seam is mounted, so an external child cannot start")
		}
		return seam.Prepare(ctx, p, argv)
	}
}
