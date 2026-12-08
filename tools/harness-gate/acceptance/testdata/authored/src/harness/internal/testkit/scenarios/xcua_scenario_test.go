//go:build scenario

package scenarios

import "testing"

// preflight stands in for a scenario's TEC-3 preflight.
func preflight(t *testing.T, service string) { t.Helper() }

//dsh:scenario DH-E-XCUA-1
func TestXCUA1(t *testing.T) {
	preflight(t, "service:desktop-session")
	t.Cleanup(func() {})
}
