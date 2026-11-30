@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-browser-driven-acceptance-scenario-files
@DH-E-HOST-1 @TC-21s @venue:acceptance
Feature: DH-E-HOST-1 -- Sign-in, host reuse and other origins in a real browser
  impl.md step 22.2, run at the acceptance venue by implementation-plan Stage
  5.3. The suite starts only after harness-gate entry --story harness:DSH-M3
  --stage DH-S-22 holds; the bridge runs TestBrowserSignInReuseAndOtherOrigins of the scenario
  package and prints the row: line the operator inserts into evidence/DH-S-22.md.

  Scenario: Sign-in and reuse in Chromium
    Given the browser preflight passes
    Then the bridge runs TestBrowserSignInReuseAndOtherOrigins for DH-E-HOST-1 and the row reads passed
