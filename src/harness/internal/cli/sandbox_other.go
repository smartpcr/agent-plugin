//go:build !windows

package cli

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/winacl"
)

// grantSystem is refused here: access-list grants are the Windows restricted
// token's; the other backends confine without changing any directory.
func grantSystem() (winacl.ACL, func(string) error, error) {
	return nil, nil, herr.New(sandbox.CodeUnavailable, "access-list grants exist only for the Windows restricted token")
}
