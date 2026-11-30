@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-sign-in-host-reuse-and-admission @setup-inline
@TC-21s @TC-22s @proof:service:chromium @proof:service:second-machine
Feature: Sign-in, host reuse and admission in a real browser (implementation-plan Stage 5.3)
  impl.md step 22.2. The suite drives the scenario package through the bridge
  (bridge_test.go) against the dsh built from this checkout and a real Chromium
  (DSH_BROWSER, else the machine's Chrome; the preflight fails, never skips).
  When the harness-gate DH-S-22 entry holds, the rows go to the story's
  evidence/runs directory; before it holds (M3-DEC-1) the refusal is asserted
  and the rows go to a scratch tree, so they are never taken for evidence.
  TC-22s acceptance runs only on E5 (architecture.md sec. 5.3), the operator's
  second machine and trusted TLS proxy (DSH_SCENARIO_HOST2_BROWSER and _PROXY);
  without them its row records "not run (E5 absent)" (M3-R-04) and acceptance
  stays open. Every run also makes a local pre-check, two network namespaces
  on this machine (testdata/e5/e5.sh; Linux, or WSL on Windows). The pre-check
  must pass but is recorded under evidence/pre-checks: it is not a second
  machine and never stands for the acceptance row.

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
    Given E5 is the operator's second machine and trusted TLS proxy when provided, and a local pre-check of two network namespaces joined by one link is provisioned here
    When TestSecondMachineAdmittedOnlyAfterApproval runs for DH-E-API-2 as the pre-check and, when E5 is provided, on E5
    Then the pre-check reads passed and is recorded under evidence/pre-checks, apart from the acceptance rows
    And the DH-E-API-2 acceptance row reads passed on E5, else "not run (E5 absent)" whatever the pre-check did
    And on each run the second browser's tokenless open is refused with 401 or 403 and the owner's link reaches the shell, on the host and behind the proxy
    And on each run a post from a page of another origin, cross-site and same-site, is refused 403 by the host
