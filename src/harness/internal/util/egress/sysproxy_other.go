//go:build !windows && !linux

package egress

import "context"

// ReadSystemProxy has no reader on this platform: the launch says so once and
// goes on without a system proxy (DH-ADR-UTIL-10).
func ReadSystemProxy(context.Context) (SystemProxy, error) {
	return SystemProxy{}, ErrNoSystemReader
}
