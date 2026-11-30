@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-sign-in-host-reuse-and-admission @setup-inline
@TC-21s @TC-22s @proof:service:chromium @proof:service:second-machine
Feature: Sign-in, host reuse and admission in a real browser (implementation-plan Stage 5.3)
  impl.md step 22.2. The suite drives the scenario package through the bridge
  (bridge_test.go) against the dsh built from this checkout and a real Chromium
  (DSH_BROWSER, else the machine's Chrome; the preflight fails, never skips).
  When the harness-gate DH-S-22 entry holds, the rows go to the story's
  evidence/runs directory; before it holds (M3-DEC-1) the refusal is asserted
  and the rows go to a scratch tree, so they are never taken for evidence.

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
    When the bridge runs TestSecondMachineAdmittedOnlyAfterApproval for DH-E-API-2
    Then with E5 present the DH-E-API-2 row reads passed, and without it the row reads not run naming the absent second machine and proxy
    When the loopback admission and forgery walks run in Chromium on this machine
    Then a browser without admission is refused with 401 or 403 and the owner's fresh link reaches the shell
    And a post without the form token and a post from a foreign origin both answer 403 web/forgery
