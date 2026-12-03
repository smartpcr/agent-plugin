//go:build testhook

package keychain_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
)

// In a testhook build the directory TestHookEnv names is the default keychain:
// a store keyed by it keeps its key there, and deleting the item file between
// two launches makes the stored value unreadable.
func TestDirRingIsTheTestHookKeychain(t *testing.T) {
	ctx := context.Background()
	ringDir := t.TempDir()
	t.Setenv(keychain.TestHookEnv, ringDir)
	ring := keychain.Default()
	if err := keychain.Probe(ring); err != nil {
		t.Fatalf("Probe = %v", err)
	}
	if _, err := ring.Get(keychain.Service, "absent"); !errors.Is(err, keychain.ErrNotFound) {
		t.Fatalf("Get of an absent item = %v", err)
	}
	if err := ring.Delete(keychain.Service, "absent"); !errors.Is(err, keychain.ErrNotFound) {
		t.Fatalf("Delete of an absent item = %v", err)
	}

	dir := secretsDir(t)
	keys, err := file.SelectKeys(file.BackendKeychain, dir, ring)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.New(dir, file.Options{Keys: keys}).Set(ctx, ref, secret.NewValue(plaintext), secret.AnyRevision); err != nil {
		t.Fatal(err)
	}
	items, _ := filepath.Glob(filepath.Join(ringDir, "*"))
	if len(items) != 1 {
		t.Fatalf("the fake keychain holds %d items, want the store's key only", len(items))
	}
	if err := os.Remove(items[0]); err != nil {
		t.Fatal(err)
	}
	st, err := file.New(dir, file.Options{Keys: keychain.Key(keychain.Default(), dir)}).Stat(ctx, ref)
	if err != nil || st.Reason != "key-missing" {
		t.Fatalf("Stat after the item is gone = %+v, %v", st, err)
	}

	t.Setenv(keychain.TestHookEnv, "")
	if keychain.Default() == nil {
		t.Fatal("no default keychain without the hook")
	}
}
