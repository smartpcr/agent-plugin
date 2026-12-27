//go:build !dsh_testupdatekey

package update_test

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
)

// A public build has no update source (D-M5-6).
func TestADefaultBuildCompilesInNoUpdateKey(t *testing.T) {
	if !update.Compiled().Empty() {
		t.Fatal("a build without dsh_testupdatekey compiles in an update key")
	}
}
