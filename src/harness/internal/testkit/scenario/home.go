package scenario

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// Home is temphome.New(t).Root(), the home Run gives S.Home: a private home under
// t.TempDir() with its complete layout created (home.Ensure), removed when the
// test ends, and t failed if that removal fails or the root survives. A scenario
// that does not call Run reaches it through this package alone (DH-D-UTIL-8).
func Home(t testing.TB) string {
	t.Helper()
	return temphome.New(t).Root()
}
