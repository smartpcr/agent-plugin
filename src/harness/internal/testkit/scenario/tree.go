package scenario

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
)

// Tree is testkit.Tree: a fresh component tree with no log exporter, disposed
// when the test ends, so a scenario file builds one through this package alone
// (DH-D-UTIL-8).
func Tree(t testing.TB) *cordis.Context {
	t.Helper()
	return testkit.Tree(t)
}
