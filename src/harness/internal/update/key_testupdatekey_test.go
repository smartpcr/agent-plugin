//go:build dsh_testupdatekey

package update_test

import (
	"bytes"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
)

// The dsh_testupdatekey build trusts exactly the updatefeed test key.
func TestTheTestKeyBuildTrustsOnlyTheTestKey(t *testing.T) {
	keys := update.Compiled().Keys
	if len(keys) != 1 || keys[0].ID != update.TestKeyID || !bytes.Equal(keys[0].Public, updatefeed.TestPublic()) {
		t.Fatalf("compiled keys = %v", keys)
	}
}
