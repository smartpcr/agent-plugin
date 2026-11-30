@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-sign-in-host-reuse-and-admission @setup-inline
@TC-21s @TC-22s @proof:service:chromium @proof:service:second-machine
Feature: Sign-in, host reuse and admission in a real browser (implementation-plan Stage 5.3)
  impl.md step 22.2. The suite drives the scenario package through the bridge
  (bridge_test.go) against the dsh built from this checkout and a real Chromium
  (DSH_BROWSER, else the machine's Chrome; the preflight fails, never skips).
  When the harness-gate DH-S-22 entry holds, the rows go to the story's
  evidence/runs directory; before it holds (M3-DEC-1) the refusal is asserted
  and the rows go to a scratch tree, so they are never taken for evidence.
  TC-22s runs on E5 (architecture.md sec. 5.3): the operator's second machine
  and trusted TLS proxy when DSH_SCENARIO_HOST2_BROWSER and _PROXY are set,
  else one provisioned here by testdata/e5/e5.sh (Linux, or WSL on Windows).

  Background:
    Given the browser preflight passes
    And the DH-S-22 entry decides where the rows are recorded

  Scenario: Sign-in and reuse in Chromium
    When the bridge runs TestBrowserSignInReuseAndOtherOrigins for DH-E-HOST-1
    Then the DH-E-HOST-1 row reads passed
    And the printed link signed the browser in with no token left in the address bar
    And the second dsh's fresh link opened the same host
    And after sign-out "/" answers the host's sign-in refusal

  Scenario: Second machine admitted only after approval
    Given E5 is the operator's second machine and trusted TLS proxy when provided, else one provisioned here as two network namespaces joined by one link
    When TestSecondMachineAdmittedOnlyAfterApproval runs for DH-E-API-2 on E5
    Then the DH-E-API-2 row reads passed
    And the second machine's tokenless open is refused with 401 or 403 and the owner's link reaches the shell, on the host and behind the proxy
    And a post from a page of another origin, cross-site and same-site, is refused 403 by the host
