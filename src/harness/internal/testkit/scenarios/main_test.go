//go:build scenario

package scenarios

import (
	"os"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// helperRole, set by an init, is a role a re-exec of this binary plays instead of
// running the tests that must not run during package initialisation: until init
// is done the runtime holds back callbacks from threads it did not start, such as
// the Windows console's control handler, so a role that waits for its
// termination signal inside init never receives it.
var helperRole func() int

// TestMain plays helperRole when one is set and otherwise runs the scenarios
// through the scenario helper, which removes the dsh built once for this test
// binary when DSH_BIN does not name one.
func TestMain(m *testing.M) {
	if helperRole != nil {
		os.Exit(helperRole())
	}
	scenario.Main(m)
}
