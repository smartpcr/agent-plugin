//go:build testhook || scenario || e2e

package assets_test

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
)

// A test build multiplies the delays drawn by DSH_TEST_RECONNECT_SCALE and
// treats a bad value as 1.
func TestTestBuildScalesReconnectDelays(t *testing.T) {
	t.Setenv(assets.EnvReconnectScale, "0.01")
	if d := assets.Delays(assets.ReconnectPlan(3)); d != "10 20 40" {
		t.Errorf("Delays = %q at scale 0.01", d)
	}
	t.Setenv(assets.EnvReconnectScale, "-2")
	if d := assets.Delays(assets.ReconnectPlan(2)); d != "1000 2000" {
		t.Errorf("Delays = %q at a bad scale", d)
	}
}
