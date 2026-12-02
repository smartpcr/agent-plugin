//go:build darwin

package launch

import (
	"errors"
	"net"
	"syscall"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

func init() { confiners[sandbox.BackendSeatbelt] = confineSeatbelt }

// confineSeatbelt is the Seatbelt confiner. sandbox-exec confines the stage
// from outside (the stage is its command), so, like bubblewrap, there is no
// step to take; the stage claims what it can show from inside: file writes
// (decided by the canary), the network when an outbound connect is refused by
// the profile, and the harness home when a write check on it is refused.
// Delegated execution is never shown on macOS (bus_other.go), so a Seatbelt
// start is partial naming it until DH-E-SANDBOX-3 proves a profile rule.
func confineSeatbelt(p Plan) ([]sandbox.Effect, error) {
	governed := []sandbox.Effect{sandbox.EffectFSWrite}
	if outboundRefused() {
		governed = append(governed, sandbox.EffectNetwork)
	}
	if homeAboveRoots(p.Home, p.Write) && seatbeltHomeKept(p.Home) {
		governed = append(governed, sandbox.EffectHarnessHome)
	}
	return delegated(governed), nil
}

// outboundRefused reports that a UDP connect to a documentation address
// (RFC 5737; a UDP connect sends nothing) is refused with a permission error,
// as (deny network*) refuses it. Any other answer, including no route, is not
// shown governed.
var outboundRefused = func() bool {
	c, err := net.Dial("udp4", "192.0.2.1:9")
	if err == nil {
		_ = c.Close()
		return false
	}
	return errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES)
}

// seatbeltHomeKept reports that a write check on home is refused: Seatbelt
// answers a denied write with EPERM, a read-only mount with EROFS.
var seatbeltHomeKept = func(home string) bool {
	const wOK = 0x2
	err := syscall.Access(home, wOK)
	return errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EROFS)
}
