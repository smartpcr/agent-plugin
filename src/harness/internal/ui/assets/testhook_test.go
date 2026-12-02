//go:build testhook || scenario || e2e

package assets

import "testing"

// A test build multiplies the delays drawn by DSH_TEST_RECONNECT_SCALE and
// treats a bad value as 1.
func TestTestBuildScalesReconnectDelays(t *testing.T) {
	t.Setenv(EnvReconnectScale, "0.01")
	if d := Delays(ReconnectPlan(3)); d != "10 20 40" {
		t.Errorf("Delays = %q at scale 0.01", d)
	}
	t.Setenv(EnvReconnectScale, "-2")
	if d := Delays(ReconnectPlan(2)); d != "1000 2000" {
		t.Errorf("Delays = %q at a bad scale", d)
	}
}
