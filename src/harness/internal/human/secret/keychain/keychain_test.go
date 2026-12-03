package keychain_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var ref = secret.MustParse("secret://deepseek/api-key")

const plaintext = "sk-keychain-dummy-never-on-disk"

func secretsDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "secrets")
}

// Scenario (Stage 6.5, DH-T-HUMAN-13): given a fake keychain and a secret written
// through the wrapper on a temp home, when the secret files are read raw and when
// the keychain item is deleted, then the raw bytes do not contain the plaintext
// and reading fails key-missing.
//
//dsh:test DH-T-HUMAN-13
func TestStoredSecretUnreadableWithoutKeychainKey(t *testing.T) {
	ctx := context.Background()
	ring := keychain.NewMemory()
	dir := secretsDir(t)
	store := file.New(dir, file.Options{Keys: keychain.Key(ring, dir)})
	if _, err := secret.NewStore(store).Set(ctx, ref, secret.NewValue(plaintext), secret.AnyRevision); err != nil {
		t.Fatal(err)
	}
	if ring.Len() != 1 {
		t.Fatalf("the keychain holds %d items, want the store's one", ring.Len())
	}
	if _, err := os.Lstat(filepath.Join(dir, file.KeyFileName)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a keychain store left a key file: %v", err)
	}
	// A second instance over the same home and keychain (a restart) reads it back.
	again := file.New(dir, file.Options{Keys: keychain.Key(ring, dir)})
	if v, err := again.Get(ctx, ref); err != nil || v.Reveal() != plaintext {
		t.Fatalf("Get after restart = %v, %v", v, err)
	}
	if st, err := again.Stat(ctx, ref); err != nil || st.Protection != keychain.Protection || !st.Present {
		t.Fatalf("Stat = %+v, %v; want present with protection keychain", st, err)
	}

	err := filepath.WalkDir(filepath.Dir(dir), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if bytes.Contains(raw, []byte(plaintext)) {
			t.Errorf("%s holds the plaintext", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := keychain.Key(ring, dir).Delete(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := again.Get(ctx, ref); !herr.Has(err, secret.ReasonKeyMissing) {
		t.Fatalf("Get without the keychain item = %v, want %s", err, secret.ReasonKeyMissing)
	}
	if st, err := again.Stat(ctx, ref); err != nil || st.Reason != "key-missing" || st.Present {
		t.Fatalf("Stat without the keychain item = %+v, %v; want reason key-missing", st, err)
	}
	// Resolution reads the store as absent and falls through to the next source.
	env := secret.EnvSource(func(name string) (string, bool) { return "from-env", name == ref.EnvName() })
	if v, origin, err := secret.NewStore(again, env).Resolve(ctx, ref); err != nil || origin != "env" || v.Reveal() != "from-env" {
		t.Fatalf("Resolve = %v from %q, %v; want the env fallback", v, origin, err)
	}
	if _, err := again.Set(ctx, ref, secret.NewValue("other"), secret.AnyRevision); !herr.Has(err, secret.ReasonKeyLost) {
		t.Fatalf("Set without the keychain item = %v, want a refusal", err)
	}
}

// An item that is present but holds no key reads as key-lost, never key-missing,
// and Create never overwrites it.
//
//dsh:test DH-T-HUMAN-13
func TestForeignItemIsNeverOverwritten(t *testing.T) {
	ctx := context.Background()
	ring := keychain.NewMemory()
	dir := secretsDir(t)
	item := keychain.Key(ring, dir)
	if err := ring.Set(keychain.Service, item.Account(), "not-a-key"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := item.Load(ctx); ok || err != nil {
		t.Fatalf("Load = ok %v, %v; want no key", ok, err)
	}
	if _, err := item.Create(ctx); !herr.Has(err, secret.ReasonKeyLost) {
		t.Fatalf("Create = %v, want %s", err, secret.ReasonKeyLost)
	}
	if got, _ := ring.Get(keychain.Service, item.Account()); got != "not-a-key" {
		t.Fatal("Create overwrote a present item")
	}
	if keychain.Account(dir) == keychain.Account(secretsDir(t)) {
		t.Fatal("two homes share one keychain item")
	}
}

// DH-T-HUMAN-13: a missing keychain service falls back and reports file, an
// explicit keychain fails closed, and a store with a key file keeps it.
//
//dsh:test DH-T-HUMAN-13
func TestSelectKeys(t *testing.T) {
	down := keychain.NewMemory()
	down.FailWith(errors.New("no session bus"))
	up := keychain.NewMemory()

	for _, c := range []struct {
		backend string
		ring    keychain.Ring
		want    string
	}{
		{"", up, keychain.Protection},
		{"", down, file.ProtectionFile},
		{file.BackendFile, up, file.ProtectionFile},
		{file.BackendKeychain, up, keychain.Protection},
		{file.BackendAuto, up, keychain.Protection},
		{file.BackendAuto, down, file.ProtectionFile},
	} {
		keys, err := file.SelectKeys(c.backend, secretsDir(t), c.ring)
		if err != nil || keys.Protection() != c.want {
			t.Errorf("SelectKeys(%q) = %v, %v; want protection %s", c.backend, keys, err, c.want)
		}
	}
	if up.Len() != 0 {
		t.Errorf("the probe left %d items in the keychain", up.Len())
	}
	if _, err := file.SelectKeys(file.BackendKeychain, secretsDir(t), down); !herr.Has(err, keychain.ReasonUnavailable) {
		t.Errorf("SelectKeys(keychain) on a broken keychain = %v, want %s", err, keychain.ReasonUnavailable)
	}
	if _, err := file.SelectKeys("vault", secretsDir(t), up); err == nil {
		t.Error("an unknown backend is accepted")
	}

	// A store already keeping its key in a file stays on it under auto.
	dir := secretsDir(t)
	if _, err := file.New(dir, file.Options{}).Set(context.Background(), ref, secret.NewValue(plaintext), secret.AnyRevision); err != nil {
		t.Fatal(err)
	}
	if keys, err := file.SelectKeys(file.BackendAuto, dir, up); err != nil || keys.Protection() != file.ProtectionFile {
		t.Errorf("SelectKeys(auto) over a key-file store = %v, %v; want file", keys, err)
	}
}

// ForgetKeychainKey deletes only an item the store actually keeps its key in: a
// missing store or a key-file store never contacts the keychain (a host without
// one stays quiet), while a keychain store's item is deleted and a failure to
// delete it is reported.
func TestForgetKeychainKey(t *testing.T) {
	ctx := context.Background()
	down := keychain.NewMemory()
	down.FailWith(errors.New("no session bus"))

	if err := file.ForgetKeychainKey(ctx, secretsDir(t), down); err != nil {
		t.Errorf("forget over an absent store = %v", err)
	}
	keyFile := secretsDir(t)
	if _, err := file.New(keyFile, file.Options{}).Set(ctx, ref, secret.NewValue(plaintext), secret.AnyRevision); err != nil {
		t.Fatal(err)
	}
	if err := file.ForgetKeychainKey(ctx, keyFile, down); err != nil {
		t.Errorf("forget over a key-file store = %v", err)
	}

	ring := keychain.NewMemory()
	dir := secretsDir(t)
	if _, err := file.New(dir, file.Options{Keys: keychain.Key(ring, dir)}).Set(ctx, ref, secret.NewValue(plaintext), secret.AnyRevision); err != nil {
		t.Fatal(err)
	}
	if err := file.ForgetKeychainKey(ctx, dir, ring); err != nil || ring.Len() != 0 {
		t.Errorf("forget over a keychain store = %v, %d items left", err, ring.Len())
	}
	dir = secretsDir(t)
	if _, err := file.New(dir, file.Options{Keys: keychain.Key(ring, dir)}).Set(ctx, ref, secret.NewValue(plaintext), secret.AnyRevision); err != nil {
		t.Fatal(err)
	}
	ring.FailWith(errors.New("locked"))
	if err := file.ForgetKeychainKey(ctx, dir, ring); err == nil {
		t.Error("a failed delete of a keychain store's item is not reported")
	}

	bad := secretsDir(t)
	if err := os.MkdirAll(bad, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, file.StoreFileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := file.ForgetKeychainKey(ctx, bad, down); err == nil {
		t.Error("a malformed envelope is not reported")
	}
}
