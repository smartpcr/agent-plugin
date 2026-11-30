//go:build e2e

package e2e

import "testing"

// TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_human_7 runs dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_human_7.feature after the DH-S-22 entry: the DH-E-HUMAN-7 row
// (impl.md step 22.10, TC-24s) bridges TestDirectoryGrantLifecycle of the scenario package.
func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_human_7(t *testing.T) {
	s22Run(t, "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_human_7", s22Bridged(t, "DH-E-HUMAN-7"))
}
