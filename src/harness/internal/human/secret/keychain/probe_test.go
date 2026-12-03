package keychain_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// hooked is a Ring over Memory whose calls a test can intercept.
type hooked struct {
	*keychain.Memory
	onSet func(service, account, value string) error
	onGet func(service, account string) (string, error, bool)
	onDel func(service, account string) error
}

func (h *hooked) Set(service, account, value string) error {
	if h.onSet != nil {
		if err := h.onSet(service, account, value); err != nil {
			return err
		}
	}
	return h.Memory.Set(service, account, value)
}

func (h *hooked) Get(service, account string) (string, error) {
	if h.onGet != nil {
		if v, err, done := h.onGet(service, account); done {
			return v, err
		}
	}
	return h.Memory.Get(service, account)
}

func (h *hooked) Delete(service, account string) error {
	if h.onDel != nil {
		if err := h.onDel(service, account); err != nil {
			return err
		}
	}
	return h.Memory.Delete(service, account)
}

// Two launches probing one keychain at once: the second probe runs whole
// between the first one's write and its read, and again between its read and
// its delete. Each probe has its own item, so both pass and none is left.
func TestProbeIsIndependentAcrossLaunches(t *testing.T) {
	ring := &hooked{Memory: keychain.NewMemory()}
	var accounts []string
	var inner []error
	nest := func() {
		saved := *ring
		ring.onSet, ring.onGet, ring.onDel = nil, nil, nil
		inner = append(inner, keychain.Probe(ring))
		*ring = saved
	}
	ring.onSet = func(_, account, _ string) error {
		accounts = append(accounts, account)
		return nil
	}
	ring.onGet = func(string, string) (string, error, bool) { nest(); return "", nil, false }
	ring.onDel = func(string, string) error { nest(); return nil }

	if err := keychain.Probe(ring); err != nil {
		t.Fatalf("outer probe: %v", err)
	}
	if len(inner) != 2 || inner[0] != nil || inner[1] != nil {
		t.Fatalf("interleaved probes: %v", inner)
	}
	if len(accounts) != 1 || !strings.HasPrefix(accounts[0], keychain.ProbePrefix) || accounts[0] == keychain.ProbePrefix {
		t.Fatalf("probe account %v", accounts)
	}
	if keychain.Probe(keychain.NewMemory()) != nil || ring.Len() != 0 {
		t.Fatalf("probes left %d items", ring.Len())
	}
}

// Every failing step of Probe reports the keychain unavailable, a probe item
// that will not go away included, and no error names the probe value.
func TestProbeFailures(t *testing.T) {
	fail := errors.New("denied")
	var value string
	for _, c := range []struct {
		name string
		ring keychain.Ring
	}{
		{"none", nil},
		{"set", &hooked{Memory: keychain.NewMemory(), onSet: func(string, string, string) error { return fail }}},
		{"get", &hooked{Memory: keychain.NewMemory(), onGet: func(string, string) (string, error, bool) { return "", fail, true }}},
		{"other value", &hooked{Memory: keychain.NewMemory(), onGet: func(string, string) (string, error, bool) { return "x", nil, true }}},
		{"delete", &hooked{Memory: keychain.NewMemory(),
			onSet: func(_, _, v string) error { value = v; return nil },
			onDel: func(string, string) error { return fail }}},
	} {
		err := keychain.Probe(c.ring)
		if !herr.Has(err, keychain.ReasonUnavailable) {
			t.Errorf("%s: Probe = %v", c.name, err)
		}
		if value != "" && strings.Contains(err.Error(), value) {
			t.Errorf("%s: the error names the probe value", c.name)
		}
	}
}

// The item's own failures: an unreachable keychain, a refused write, a write
// that does not read back, and delete of a present and an absent item.
func TestItemFailures(t *testing.T) {
	ctx := context.Background()
	down := keychain.NewMemory()
	down.FailWith(errors.New("locked"))
	item := keychain.Key(down, secretsDir(t))
	if _, _, err := item.Load(ctx); !herr.Has(err, keychain.ReasonUnavailable) {
		t.Errorf("Load = %v", err)
	}
	if _, err := item.Missing(ctx); !herr.Has(err, keychain.ReasonUnavailable) {
		t.Errorf("Missing = %v", err)
	}
	if _, err := item.Create(ctx); !herr.Has(err, keychain.ReasonUnavailable) {
		t.Errorf("Create = %v", err)
	}
	if err := item.Delete(ctx); !herr.Has(err, keychain.ReasonUnavailable) {
		t.Errorf("Delete = %v", err)
	}
	down.FailWith(nil)
	if err := item.Delete(ctx); err != nil {
		t.Errorf("Delete of an absent item = %v", err)
	}

	refuse := &hooked{Memory: keychain.NewMemory(), onSet: func(string, string, string) error { return errors.New("full") }}
	if _, err := keychain.Key(refuse, secretsDir(t)).Create(ctx); !herr.Has(err, keychain.ReasonUnavailable) {
		t.Errorf("Create on a refusing keychain = %v", err)
	}

	sets := 0
	lossy := &hooked{Memory: keychain.NewMemory()}
	lossy.onSet = func(string, string, string) error { sets++; return nil }
	lossy.onGet = func(string, string) (string, error, bool) {
		if sets > 0 {
			return "", keychain.ErrNotFound, true
		}
		return "", nil, false
	}
	if _, err := keychain.Key(lossy, secretsDir(t)).Create(ctx); !herr.Has(err, secret.ReasonKeyLost) {
		t.Errorf("Create on a keychain that drops the item = %v", err)
	}

	ring := keychain.NewMemory()
	item = keychain.Key(ring, secretsDir(t))
	first, err := item.Create(ctx)
	if err != nil || len(first) != keychain.KeySize {
		t.Fatalf("Create = %d bytes, %v", len(first), err)
	}
	if again, err := item.Create(ctx); err != nil || string(again) != string(first) {
		t.Fatal("a second Create replaced the key")
	}
	if item.Protection() != keychain.Protection || keychain.Default() == nil {
		t.Fatal("protection or default ring")
	}
	if err := item.Delete(ctx); err != nil || ring.Len() != 0 {
		t.Fatalf("Delete = %v, %d left", err, ring.Len())
	}
	if err := ring.Delete(keychain.Service, item.Account()); !errors.Is(err, keychain.ErrNotFound) {
		t.Fatalf("Memory.Delete of an absent item = %v", err)
	}
}
