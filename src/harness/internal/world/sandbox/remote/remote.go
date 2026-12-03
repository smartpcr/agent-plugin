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
func Workspace(dir string) (sandbox.Policy, error) {
	if dir == "" || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return sandbox.Policy{}, herr.Newf(sandbox.CodeInvalidRoot, "remote workspace %q is not an absolute, clean path", dir)
	}
	return sandbox.Issue(mint.Spec{
		Mode:  string(sandbox.WorkspaceWrite),
		Roots: []mint.Root{{Path: dir, Source: string(sandbox.SourceWorkspace)}},
	})
}
