//go:build dsh_testupdatekey

package update_test

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
)

// The dsh_testupdatekey build trusts exactly the updatefeed test key, and
// that key is the 32 bytes of the copied publisher test.pub (P-14).
func TestTheTestKeyBuildTrustsOnlyTheTestKey(t *testing.T) {
	keys := update.Compiled().Keys
	if len(keys) != 1 || keys[0].ID != update.TestKeyID || !bytes.Equal(keys[0].Public, updatefeed.TestPublic()) {
		t.Fatalf("compiled keys = %v", keys)
	}
	raw, err := os.ReadFile(filepath.Join("..", "testkit", "updatefeed", "testdata", "test.pub"))
	if err != nil {
		t.Fatal(err)
	}
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(pub) != 32 || !bytes.Equal(keys[0].Public, pub) {
		t.Fatalf("testPublicKey is not updatefeed/testdata/test.pub (%v)", err)
	}
}
