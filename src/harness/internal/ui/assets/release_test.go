//go:build !testhook && !scenario && !e2e

package assets

import "testing"

// A release build ignores DSH_TEST_RECONNECT_SCALE: the delays drawn are the
// plan's own.
func TestReleaseIgnoresReconnectScale(t *testing.T) {
	t.Setenv(EnvReconnectScale, "0.01")
	if d := Delays(ReconnectPlan(3)); d != "1000 2000 4000" {
		t.Errorf("Delays = %q under %s in a release build", d, EnvReconnectScale)
	}
}
