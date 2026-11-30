//go:build e2e

package e2e

import "testing"

// TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_uikit_2 runs dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_uikit_2.feature after the DH-S-22 entry: the DH-E-UIKIT-2 row
// (impl.md step 22.7, TC-20s) bridges TestDarkAppearanceApplied of the scenario package.
func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_uikit_2(t *testing.T) {
	s22Run(t, "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_uikit_2", s22Bridged(t, "DH-E-UIKIT-2"))
}
