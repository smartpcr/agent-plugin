//go:build scenario

package scenarios

import "testing"

//dsh:scenario DH-E-XFORGE-1
func TestXForge1(t *testing.T) {
	preflight(t, "service:git-forge")
}
