// Package keychain keeps the managed secret store's data key in the operating
// system's keychain (DH-D-HUMAN-8, C136, DH-ADR-HUMAN-9): Windows Credential
// Manager and the Linux Secret Service through github.com/zalando/go-keyring
// (DH-LIB-HUMANKEYRING), whose only importer this package is (archtest M4 rule 1).
//
// The store itself stays one encrypted file under <home>/secrets/ (package
// secret/file); what changes is where its AES-256 key lives. With the key in
// the keychain, a plain read of the home yields ciphertext only, and deleting the
// keychain item makes the stored values unreadable: the store then reports
// "key-missing" (Item.Missing) and resolution falls through to the read-only
// sources.
//
// The keychain is reached through Ring, a three-method seam (get, set and delete
// one item). System is the operating system's; Memory is the fake the tests use.
// On macOS the module would start /usr/bin/security itself with os/exec, so it is
// not compiled in there: System reports the keychain unavailable and a store
// configured "auto" keeps its key in a file (the macOS backend through the host
// starter returns with the macOS stage).
package keychain

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"path/filepath"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Protection is the store protection of a key held in the keychain.
const Protection = "keychain"

// Service is the keychain service every item of dsh is filed under.
const Service = "dsh"

// KeySize is the length of the data key: AES-256.
const KeySize = 32

// ReasonUnavailable is the reason of a keychain that cannot be reached.
const ReasonUnavailable herr.Reason = "secret/keychain-unavailable"

// TestHookEnv, read only by a binary built with the testhook tag, names a
// directory that stands in for the keychain (testhook.go). A release build
// ignores it.
const TestHookEnv = "DSH_TESTHOOK_KEYCHAIN"

// ErrNotFound is what a Ring returns for an item it does not hold.
var ErrNotFound = errors.New("keychain: no such item")

// Ring is the keychain seam: one item per (service, account).
type Ring interface {
	Get(service, account string) (string, error)
	Set(service, account, value string) error
	Delete(service, account string) error
}

// Account names the item of the store kept in secretsDir: one item per home,
// derived from the directory's absolute path so two homes never share a key.
func Account(secretsDir string) string {
	abs, err := filepath.Abs(secretsDir)
	if err != nil {
		abs = secretsDir
	}
	sum := sha256.Sum256([]byte(filepath.Clean(abs)))
	return "secret-store-" + hex.EncodeToString(sum[:8])
}

// ProbePrefix starts the account of every item Probe writes. Each probe uses its
// own random account, so concurrent launches never read or delete each other's.
const ProbePrefix = "probe-"

// Probe reports whether ring works: it writes, reads back and deletes a probe
// item under an account of its own. A probe item that cannot be deleted is a
// failure too, since the keychain then keeps what dsh asked it to drop. The
// error names no value.
func Probe(ring Ring) error {
	if ring == nil {
		return herr.New(ReasonUnavailable, "no keychain is configured")
	}
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return herr.Wrap(ReasonUnavailable, err, "no probe value can be made")
	}
	account := ProbePrefix + hex.EncodeToString(b[:8])
	want := hex.EncodeToString(b[8:])
	if err := ring.Set(Service, account, want); err != nil {
		return herr.Wrap(ReasonUnavailable, err, "the keychain refuses a probe item")
	}
	got, err := ring.Get(Service, account)
	derr := ring.Delete(Service, account)
	if err != nil {
		return herr.Wrap(ReasonUnavailable, err, "the keychain does not return its probe item")
	}
	if got != want {
		return herr.New(ReasonUnavailable, "the keychain returns a different probe item")
	}
	if derr != nil {
		return herr.Wrap(ReasonUnavailable, derr, "the keychain keeps its probe item after a delete")
	}
	return nil
}

// Item is the store's data key as one keychain item. It has the method set of
// the store's key backend (secret/file.Keys) plus Missing and Delete.
type Item struct {
	ring    Ring
	service string
	account string
}

// Key is the item of the store kept in secretsDir on ring.
func Key(ring Ring, secretsDir string) *Item {
	return &Item{ring: ring, service: Service, account: Account(secretsDir)}
}

// Protection names where the key is kept.
func (*Item) Protection() string { return Protection }

// Account is the item's account name; it is a name, never a value.
func (k *Item) Account() string { return k.account }

// Load returns the key, or ok false when the item is absent or is not a key.
func (k *Item) Load(context.Context) ([]byte, bool, error) {
	enc, err := k.ring.Get(k.service, k.account)
	if errors.Is(err, ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, herr.Wrap(ReasonUnavailable, err, "the keychain item of the secret store cannot be read")
	}
	key, err := base64.StdEncoding.DecodeString(enc)
	if err != nil || len(key) != KeySize {
		return nil, false, nil
	}
	return key, true, nil
}

// Create makes the key if the item is absent and returns the key that exists.
// The store calls it under its lock, so two processes do not both create one.
// An item that is present but holds no key is never overwritten.
func (k *Item) Create(ctx context.Context) ([]byte, error) {
	if key, ok, err := k.Load(ctx); err != nil || ok {
		return key, err
	}
	if missing, err := k.Missing(ctx); err != nil {
		return nil, err
	} else if !missing {
		return nil, herr.New(secret.ReasonKeyLost, "the keychain item of the secret store holds no key")
	}
	key := make([]byte, KeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, herr.Wrap(secret.ReasonSource, err, "no random key can be made")
	}
	if err := k.ring.Set(k.service, k.account, base64.StdEncoding.EncodeToString(key)); err != nil {
		return nil, herr.Wrap(ReasonUnavailable, err, "the keychain refuses the secret store's key")
	}
	got, ok, err := k.Load(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, herr.New(secret.ReasonKeyLost, "the keychain does not return the secret store's key")
	}
	return got, nil
}

// Missing reports whether the item is absent from the keychain.
func (k *Item) Missing(context.Context) (bool, error) {
	_, err := k.ring.Get(k.service, k.account)
	if errors.Is(err, ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, herr.Wrap(ReasonUnavailable, err, "the keychain item of the secret store cannot be read")
	}
	return false, nil
}

// Delete removes the item; an absent item is not an error. The stored values
// become unreadable.
func (k *Item) Delete(context.Context) error {
	err := k.ring.Delete(k.service, k.account)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return herr.Wrap(ReasonUnavailable, err, "the keychain item of the secret store cannot be deleted")
	}
	return nil
}

// Memory is an in-process Ring: the fake keychain of the tests.
type Memory struct {
	mu    sync.Mutex
	items map[[2]string]string
	fail  error
}

// NewMemory returns an empty in-process keychain.
func NewMemory() *Memory { return &Memory{items: map[[2]string]string{}} }

// FailWith makes every later call return err (nil restores it): a keychain
// service that is down.
func (m *Memory) FailWith(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fail = err
}

// Get implements Ring.
func (m *Memory) Get(service, account string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return "", m.fail
	}
	v, ok := m.items[[2]string{service, account}]
	if !ok {
		return "", ErrNotFound
	}
	return v, nil
}

// Set implements Ring.
func (m *Memory) Set(service, account, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return m.fail
	}
	m.items[[2]string{service, account}] = value
	return nil
}

// Delete implements Ring.
func (m *Memory) Delete(service, account string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return m.fail
	}
	k := [2]string{service, account}
	if _, ok := m.items[k]; !ok {
		return ErrNotFound
	}
	delete(m.items, k)
	return nil
}

// Len is the number of items held.
func (m *Memory) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items)
}

// Default is the keychain a launch uses: System, or in a testhook build the
// directory-backed fake TestHookEnv names (testhook.go).
func Default() Ring {
	if r := testRing(); r != nil {
		return r
	}
	return System()
}
