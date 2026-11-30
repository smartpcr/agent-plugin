@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-browser-driven-acceptance-scenario-files
@DH-E-UICORE-1 @TC-20s @venue:acceptance
Feature: DH-E-UICORE-1 -- A feature appears and disappears in an open page
  impl.md step 22.5, run at the acceptance venue by implementation-plan Stage
  5.6. The suite starts only after harness-gate entry --story harness:DSH-M3
  --stage DH-S-22 holds; the bridge runs TestFeatureLeavesAndReturnsLive of the scenario
  package and prints the row: line the operator inserts into evidence/DH-S-22.md.

  Scenario: Feature leaves and returns live
    Given the browser preflight passes
    Then the bridge runs TestFeatureLeavesAndReturnsLive for DH-E-UICORE-1 and the row reads passed
