@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-browser-driven-acceptance-scenario-files
@DH-E-UICORE-2 @TC-20s @venue:acceptance
Feature: DH-E-UICORE-2 -- Pages reconnect without losing input or layout
  impl.md step 22.6, run at the acceptance venue by implementation-plan Stage
  5.6. The suite starts only after harness-gate entry --story harness:DSH-M3
  --stage DH-S-22 holds; the bridge runs TestReconnectKeepsScrollAndPaneSizes of the scenario
  package and prints the row: line the operator inserts into evidence/DH-S-22.md.

  Scenario: Reconnect keeps scroll and pane sizes
    Given the browser preflight passes
    Then the bridge runs TestReconnectKeepsScrollAndPaneSizes for DH-E-UICORE-2 and the row reads passed
