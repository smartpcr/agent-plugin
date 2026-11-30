//go:build e2e

package e2e

import "testing"

// TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_webapp_5 runs dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_webapp_5.feature after the DH-S-22 entry: the DH-E-WEBAPP-5 row
// (impl.md step 22.1, TC-19s) bridges TestKeylessLaneOnACleanRunner of the scenario package.
func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_webapp_5(t *testing.T) {
	s22Run(t, "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_webapp_5", s22Bridged(t, "DH-E-WEBAPP-5"))
}
