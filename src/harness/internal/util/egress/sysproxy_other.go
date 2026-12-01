//go:build !windows && !linux

package egress

import "context"

// ReadSystemProxy has no reader on this platform. Having no system setting is
// the normal case, not a failure, so it yields no proxy and no diagnostic, as
// Linux does when there is no desktop setting; printing ErrNoSystemReader would
// put a warning on every launch here (DH-ADR-UTIL-10).
func ReadSystemProxy(context.Context) (SystemProxy, error) {
	return SystemProxy{}, nil
}
