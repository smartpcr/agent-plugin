//go:build windows

package launch

import "github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"

func init() { confiners[sandbox.BackendRestrictedToken] = confineRestricted }

// confineRestricted is the restricted-token confiner. The host created the
// stage under the token, so there is no step to take; the stage claims file
// writes, which the canary decides. A token governs neither the network nor
// delegated execution, so a Windows start is always partial.
func confineRestricted(Plan) ([]sandbox.Effect, error) {
	return []sandbox.Effect{sandbox.EffectFSWrite}, nil
}
