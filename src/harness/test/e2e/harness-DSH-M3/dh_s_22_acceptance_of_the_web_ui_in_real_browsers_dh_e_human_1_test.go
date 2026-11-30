//go:build e2e

package e2e

import "testing"

// TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_human_1 runs dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_human_1.feature after the DH-S-22 entry: the DH-E-HUMAN-1 row
// (impl.md step 22.9, TC-24s) bridges TestRealModelApprovalsAndSessionGrants of the scenario package.
func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_human_1(t *testing.T) {
	s22Run(t, "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_human_1", s22Bridged(t, "DH-E-HUMAN-1"))
}
