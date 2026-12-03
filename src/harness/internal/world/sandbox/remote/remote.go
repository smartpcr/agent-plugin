// Package remote is the resolver of the ssh helper's own policy (DH-D-SANDBOX-9):
// the remote half of the sandbox seam. The host fences every remote mutation
// with the call's policy; the helper then applies it under the policy issued
// here, workspace-write with the one write root of its workspace, so whatever
// the host decided, a change outside that workspace is fs/sandbox-denied on
// the remote machine too.
package remote

import (
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/internal/mint"
)

// Workspace issues the helper's policy for its workspace dir, which must be an
// absolute, clean and canonical path (links resolved when the helper started):
// workspace-write, dir the one write root, no network.
func Workspace(dir string) (sandbox.Policy, error) { return Roots(dir) }

// Unbounded issues the policy of a program the host started under a
// danger-full-access call, run as an unconfined plan that is reported as such
// (sandbox.Helper). Network is allowed, as the call's mode is.
func Unbounded() (sandbox.Policy, error) {
	return sandbox.Issue(mint.Spec{Mode: string(sandbox.DangerFullAccess), Network: true})
}

// Roots issues the policy of one mutation, workspace-write with dirs (each
// absolute, clean and canonical, inside the helper's workspace) as its write
// roots, no network: the call's own roots, so a granted directory swapped for a
// link to a sibling after the host's check does not widen it to the workspace.
func Roots(dirs ...string) (sandbox.Policy, error) {
	return Program(sandbox.WorkspaceWrite, false, sandbox.RequireAny, dirs...)
}

// Program issues the policy a confined remote program runs under (DH-S-28.2):
// read-only with no write root, or workspace-write with dirs (as Roots), and
// network and the enforcement requirement as the host's call has them, so a
// call that requires full enforcement is refused rather than run partially
// confined. danger-full-access is Unbounded's.
func Program(mode sandbox.Mode, network bool, require sandbox.Require, dirs ...string) (sandbox.Policy, error) {
	switch {
	case mode == sandbox.ReadOnly && len(dirs) == 0:
		return sandbox.Issue(mint.Spec{Mode: string(mode), Network: network, Require: string(require)})
	case mode == sandbox.ReadOnly:
		return sandbox.Policy{}, herr.New(sandbox.CodeInvalidRoot, "a read-only remote policy has no write root")
	case mode != sandbox.WorkspaceWrite:
		return sandbox.Policy{}, herr.Newf(sandbox.CodeUnavailable, "a confined remote program cannot run under mode %q", mode)
	case len(dirs) == 0:
		return sandbox.Policy{}, herr.New(sandbox.CodeInvalidRoot, "a remote policy needs a write root")
	}
	roots := make([]mint.Root, 0, len(dirs))
	for _, dir := range dirs {
		if dir == "" || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
			return sandbox.Policy{}, herr.Newf(sandbox.CodeInvalidRoot, "remote write root %q is not an absolute, clean path", dir)
		}
		roots = append(roots, mint.Root{Path: dir, Source: string(sandbox.SourceWorkspace)})
	}
	return sandbox.Issue(mint.Spec{Mode: string(mode), Roots: roots, Network: network, Require: string(require)})
}
