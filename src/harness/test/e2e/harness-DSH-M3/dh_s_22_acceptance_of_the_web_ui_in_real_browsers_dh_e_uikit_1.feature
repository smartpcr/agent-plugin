@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-browser-driven-acceptance-scenario-files
@DH-E-UIKIT-1 @TC-20s @venue:acceptance
Feature: DH-E-UIKIT-1 -- Gallery widgets in Chromium
  impl.md step 22.7, run at the acceptance venue by implementation-plan Stage
  5.7. The suite starts only after harness-gate entry --story harness:DSH-M3
  --stage DH-S-22 holds; the bridge runs TestDialogTrapsAndReturnsFocus of the scenario
  package and prints the row: line the operator inserts into evidence/DH-S-22.md.

  Scenario: Dialog traps and returns focus
    Given the browser preflight passes
    Then the bridge runs TestDialogTrapsAndReturnsFocus for DH-E-UIKIT-1 and the row reads passed
