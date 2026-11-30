//go:build e2e

package e2e

import "testing"

// TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_host_2 runs dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_host_2.feature after the DH-S-22 entry: the DH-E-HOST-2 row
// (impl.md step 22.2, TC-22s) bridges TestNetworkListenerTLSPrefixAndRenewal of the scenario package.
func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_host_2(t *testing.T) {
	s22Run(t, "dh_s_22_acceptance_of_the_web_ui_in_real_browsers_dh_e_host_2", s22Bridged(t, "DH-E-HOST-2"))
}
