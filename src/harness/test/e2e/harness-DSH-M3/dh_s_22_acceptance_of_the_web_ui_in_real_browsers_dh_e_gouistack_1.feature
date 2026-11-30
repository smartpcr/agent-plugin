@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-browser-driven-acceptance-scenario-files
@DH-E-GOUISTACK-1 @TC-20s @venue:acceptance
Feature: DH-E-GOUISTACK-1 -- The page shows the honest connection state
  impl.md step 22.4, run at the acceptance venue by implementation-plan Stage
  5.5. The suite starts only after harness-gate entry --story harness:DSH-M3
  --stage DH-S-22 holds; the bridge runs TestConnectionStateHonestAcrossCutParkAndRestart of the scenario
  package and prints the row: line the operator inserts into evidence/DH-S-22.md.

  Scenario: Honest connection state through cut, park and restart
    Given the browser preflight passes
    Then the bridge runs TestConnectionStateHonestAcrossCutParkAndRestart for DH-E-GOUISTACK-1 and the row reads passed
