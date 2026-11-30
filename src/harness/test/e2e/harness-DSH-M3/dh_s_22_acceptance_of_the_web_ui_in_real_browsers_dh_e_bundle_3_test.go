//go:build e2e

package e2e

import "testing"

// TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_bundle_3 runs dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_bundle_3.feature after the DH-S-22 entry: the DH-E-BUNDLE-3 row
// (impl.md step 22.11, TC-24s) bridges TestProfilesSendOnlyModelRequests of the scenario package.
func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_bundle_3(t *testing.T) {
	s22Run(t, "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_bundle_3", s22Bridged(t, "DH-E-BUNDLE-3"))
}
