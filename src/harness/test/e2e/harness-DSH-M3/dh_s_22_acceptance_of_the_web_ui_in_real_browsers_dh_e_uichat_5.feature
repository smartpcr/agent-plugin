@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-browser-driven-acceptance-scenario-files
@DH-E-UICHAT-5 @TC-20s @venue:acceptance
Feature: DH-E-UICHAT-5 -- The reply is visible while it is written
  impl.md step 22.8, run at the acceptance venue by implementation-plan Stage
  5.8. The suite starts only after harness-gate entry --story harness:DSH-M3
  --stage DH-S-22 holds; the bridge runs TestReplyVisibleWhileWritten of the scenario
  package and prints the row: line the operator inserts into evidence/DH-S-22.md.

  Scenario: Reply visible while written
    Given the browser preflight passes
    Then the bridge runs TestReplyVisibleWhileWritten for DH-E-UICHAT-5 and the row reads passed
