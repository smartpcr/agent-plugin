@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-browser-driven-acceptance-scenario-files
@DH-E-BUNDLE-3 @TC-24s @venue:acceptance
Feature: DH-E-BUNDLE-3 -- The web, headless and sdk profiles send only model requests
  impl.md step 22.11, run at the acceptance venue by implementation-plan Stage
  5.10. The suite starts only after harness-gate entry --story harness:DSH-M3
  --stage DH-S-22 holds; the bridge runs TestProfilesSendOnlyModelRequests of the scenario
  package and prints the row: line the operator inserts into evidence/DH-S-22.md.

  Scenario: Only model traffic leaves
    Given the browser preflight passes
    Then the bridge runs TestProfilesSendOnlyModelRequests for DH-E-BUNDLE-3 and the row reads passed
