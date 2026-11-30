//go:build e2e

package e2e

import "testing"

// TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_uikit_5 runs dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_uikit_5.feature after the DH-S-22 entry: the DH-E-UIKIT-5 row
// (impl.md step 22.12, TC-25m) records its manual legs only (TC-25m).
func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_uikit_5(t *testing.T) {
	s22Run(t, "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_uikit_5", s22Manual(t, "DH-E-UIKIT-5"))
}
