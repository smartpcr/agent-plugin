//go:build windows

package cli

import "github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/winacl"

// grantSystem is the access-control API grants go through and its preflight.
func grantSystem() (winacl.ACL, func(string) error, error) {
	return winacl.System{}, winacl.Preflight, nil
}
