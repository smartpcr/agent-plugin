@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-browser-driven-acceptance-scenario-files
@DH-E-API-1 @TC-20s @venue:acceptance
Feature: DH-E-API-1 -- The event stream across a cut, a park and a restart
  impl.md step 22.4, run at the acceptance venue by implementation-plan Stage
  5.5. The suite starts only after harness-gate entry --story harness:DSH-M3
  --stage DH-S-22 holds; the bridge runs TestEventStreamAcrossCutParkAndRestart of the scenario
  package and prints the row: line the operator inserts into evidence/DH-S-22.md.

  Scenario: Cut park restart recover
    Given the browser preflight passes
    Then the bridge runs TestEventStreamAcrossCutParkAndRestart for DH-E-API-1 and the row reads passed
