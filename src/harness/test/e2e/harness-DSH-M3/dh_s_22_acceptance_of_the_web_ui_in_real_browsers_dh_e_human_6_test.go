//go:build e2e

package e2e

import "testing"

// TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_human_6 runs dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_human_6.feature after the DH-S-22 entry: the DH-E-HUMAN-6 row
// (impl.md step 22.10, TC-24s) bridges TestQuestionTimesOutSurvivesRestartAndIsAnsweredOnce of the scenario package.
func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_human_6(t *testing.T) {
	s22Run(t, "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_human_6", s22Bridged(t, "DH-E-HUMAN-6"))
}
