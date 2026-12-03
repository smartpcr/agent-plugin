//go:build !darwin

package keychain

import (
	"errors"
	"testing"

	"github.com/zalando/go-keyring"
)

// The system ring maps the module's calls and its not-found error, run against
// the module's in-memory provider so the user's keychain is never touched.
func TestSystemRingOverTheModule(t *testing.T) {
	keyring.MockInit()
	r := System()
	if err := Probe(r); err != nil {
		t.Fatalf("Probe = %v", err)
	}
	if _, err := r.Get(Service, "absent"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get of an absent item = %v", err)
	}
	if err := r.Delete(Service, "absent"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Delete of an absent item = %v", err)
	}
	if err := r.Set(Service, "a", "v"); err != nil {
		t.Fatal(err)
	}
	if v, err := r.Get(Service, "a"); err != nil || v != "v" {
		t.Fatalf("Get = %q, %v", v, err)
	}
	if err := r.Delete(Service, "a"); err != nil {
		t.Fatal(err)
	}

	down := errors.New("no session bus")
	keyring.MockInitWithError(down)
	if err := Probe(System()); !errors.Is(err, down) {
		t.Fatalf("Probe on a failing keychain = %v", err)
	}
}
