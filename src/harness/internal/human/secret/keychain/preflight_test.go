//go:build !darwin

package keychain_test

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
)

// PreflightEnv makes TestSystemKeychainPreflight run against the user's real
// keychain; the guarded runner's os-keychain preflight (batch 35.7) sets it.
const PreflightEnv = "DSH_GUARDED_KEYCHAIN"

// preflight stores value under account on ring, reads it back through the
// same ring, deletes it and checks that the ring then reports the item absent
// (ErrNotFound; any other error is a failure, not proof of absence). A probe
// left by a failed step is deleted, and a failing cleanup is reported too. No
// error names value.
func preflight(ring keychain.Ring, account, value string) (err error) {
	if err := ring.Set(keychain.Service, account, value); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	deleted := false
	defer func() {
		if deleted {
			return
		}
		if derr := ring.Delete(keychain.Service, account); derr != nil && !errors.Is(derr, keychain.ErrNotFound) {
			err = errors.Join(err, fmt.Errorf("cleanup of %s: %w", account, derr))
		}
	}()
	got, err := ring.Get(keychain.Service, account)
	if err != nil {
		return fmt.Errorf("read back: %w", err)
	}
	if got != value {
		return errors.New("read back: the keychain returns a different value than was stored")
	}
	deleted = true
	if err := ring.Delete(keychain.Service, account); err != nil {
		return fmt.Errorf("delete of %s: %w", account, err)
	}
	switch _, err := ring.Get(keychain.Service, account); {
	case err == nil:
		return fmt.Errorf("verify gone: %s is still returned after its delete", account)
	case !errors.Is(err, keychain.ErrNotFound):
		return fmt.Errorf("verify gone: %s: %w", account, err)
	}
	return nil
}

func probeItem(t *testing.T) (account, value string) {
	t.Helper()
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return keychain.ProbePrefix + "guarded-" + hex.EncodeToString(b[:8]), hex.EncodeToString(b[8:])
}

// The os-keychain preflight of the guarded batch 35.7 (service:os-keychain):
// one probe item stored, read back, deleted and verified gone on the user's
// real keychain, through the product's own backend (go-keyring: Credential
// Manager, Secret Service). It runs only with PreflightEnv=1; the runner
// treats its skip as a failure.
func TestSystemKeychainPreflight(t *testing.T) {
	if os.Getenv(PreflightEnv) != "1" {
		t.Skipf("%s=1 runs it against the real keychain", PreflightEnv)
	}
	account, value := probeItem(t)
	if err := preflight(keychain.System(), account, value); err != nil {
		t.Fatalf("os-keychain: %v", err)
	}
	t.Logf("os-keychain: %s/%s stored, read back, deleted and verified gone", keychain.Service, account)
}

// Every way the keychain can fail the preflight fails it, the probe is gone
// afterwards whenever the keychain lets it go, and no error names the value.
func TestPreflightFailsClosed(t *testing.T) {
	fail := errors.New("dbus: service unavailable")
	locked := func(string, string) error { return errors.New("locked") }
	unreadable := func(string, string) (string, error, bool) { return "", fail, true }
	for _, c := range []struct {
		name string
		ring func() *hooked
		want string
		left int
	}{
		{"ready", func() *hooked { return &hooked{} }, "", 0},
		{"store refused", func() *hooked { return &hooked{onSet: func(string, string, string) error { return fail }} }, "store:", 0},
		{"unreadable", func() *hooked { return &hooked{onGet: unreadable} }, "read back:", 0},
		{"other value", func() *hooked {
			return &hooked{onGet: func(string, string) (string, error, bool) { return "x", nil, true }}
		}, "different value", 0},
		{"cleanup fails", func() *hooked { return &hooked{onGet: unreadable, onDel: locked} }, "cleanup of", 1},
		{"delete fails", func() *hooked { return &hooked{onDel: locked} }, "delete of", 1},
		{"still present", func() *hooked {
			return &hooked{onDel: func(string, string) error { return errSkipDelete }}
		}, "still returned", 1},
		{"lookup broken after delete", func() *hooked {
			gone := false
			return &hooked{
				onDel: func(string, string) error { gone = true; return nil },
				onGet: func(string, string) (string, error, bool) { return "", fail, gone },
			}
		}, "verify gone:", 0},
	} {
		ring := c.ring()
		ring.Memory = keychain.NewMemory()
		account, value := probeItem(t)
		err := preflight(skipDelete{ring}, account, value)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: %v, want an error naming %q", c.name, err, c.want)
		case err != nil && strings.Contains(err.Error(), value):
			t.Errorf("%s: the error names the probe value", c.name)
		}
		if n := ring.Len(); n != c.left {
			t.Errorf("%s: %d items left, want %d", c.name, n, c.left)
		}
	}
}

// errSkipDelete from a hook makes skipDelete report a delete that did nothing.
var errSkipDelete = errors.New("skip delete")

// skipDelete is a ring whose Delete can claim success without deleting.
type skipDelete struct{ *hooked }

func (s skipDelete) Delete(service, account string) error {
	if s.onDel != nil {
		if err := s.onDel(service, account); errors.Is(err, errSkipDelete) {
			return nil
		} else if err != nil {
			return err
		}
	}
	return s.Memory.Delete(service, account)
}
