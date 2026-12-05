//go:build e2e

package e2e

import (
	"slices"
	"testing"
)

// The interaction topic sends the list's baseline and then the grant strip, so
// the pending approval in the baseline must survive a later event that does
// not draw it, and a later settle must clear it.
func TestCobRigPendingSurvivesTheStripAfterTheBaseline(t *testing.T) {
	baseline := `<div id="interactions"><section id="ia-apr-1" class="ia" data-iid="apr-1" data-state="pending" aria-labelledby="x"></section></div>`
	strip := `<div id="grants"><p class="grant-notice" data-grant="g1" data-state="live">x</p></div>`
	if got := cobRigPendingIn([]string{baseline, strip}); !slices.Equal(got, []string{"apr-1"}) {
		t.Errorf("pending after baseline and strip = %v, want [apr-1]", got)
	}
	settled := `<section id="ia-apr-1" hx-swap-oob="true" class="ia" data-iid="apr-1" data-state="settled" data-outcome="denied"></section>`
	if got := cobRigPendingIn([]string{baseline, strip, settled}); len(got) != 0 {
		t.Errorf("pending after a settle = %v, want none", got)
	}
}
