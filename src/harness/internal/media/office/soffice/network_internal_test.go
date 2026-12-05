package soffice

import (
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// A start whose policy lets the network through (the Windows retry) reports the
// network ungoverned even though the backend lists only what it did not govern.
func TestNetworkAllowedStartNamesNetworkUngoverned(t *testing.T) {
	r := &sandboxtest.Resolver{UnconfinedKinds: []string{HelperKind}}
	p, err := r.ForHelper(t.Context(), sandbox.HelperRequest{Kind: HelperKind, Unconfined: true, Network: true})
	if err != nil {
		t.Fatal(err)
	}
	l, err := sandbox.Helper(p, HelperKind)
	if err != nil {
		t.Fatal(err)
	}
	if !l.Policy().Network() {
		t.Fatal("the helper policy does not allow the network; the test needs one that does")
	}
	backend := sandbox.Confinement{State: sandbox.StateFull, Backend: sandbox.BackendRestrictedToken, Missing: []sandbox.Effect{sandbox.EffectHarnessHome}}
	got := networkAllowed(l, backend)
	if got.State != sandbox.StatePartial || !slices.Equal(got.Missing, []sandbox.Effect{sandbox.EffectNetwork, sandbox.EffectHarnessHome}) {
		t.Errorf("networkAllowed = %+v; want partial with network, harness-home missing", got)
	}
	if len(backend.Missing) != 1 {
		t.Errorf("networkAllowed changed its argument: %+v", backend)
	}
	if again := networkAllowed(l, got); !slices.Equal(again.Missing, got.Missing) {
		t.Errorf("network named twice: %v", again.Missing)
	}
}

// A start that denies the network keeps the backend's report.
func TestNetworkDeniedStartKeepsConfinement(t *testing.T) {
	c := sandbox.Confinement{State: sandbox.StateFull, Backend: sandbox.BackendRestrictedToken}
	if got := networkAllowed(sandbox.Launch{}, c); got.State != sandbox.StateFull || len(got.Missing) != 0 {
		t.Errorf("networkAllowed = %+v; want it unchanged", got)
	}
}
