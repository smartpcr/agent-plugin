//go:build testhook && !e2e

package scenariodriver

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
)

// TestMain builds the testhook dsh once for a testhook-only test run (the
// testhook,e2e run's TestMain is driver_test.go's).
func TestMain(m *testing.M) { dshbin.Main(m) }
