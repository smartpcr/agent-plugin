@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-browser-driven-acceptance-scenario-files
@DH-E-HUMAN-1 @TC-24s @venue:acceptance
Feature: DH-E-HUMAN-1 -- Approvals and grants with a real model
  impl.md step 22.9, run at the acceptance venue by implementation-plan Stage
  5.9. The suite starts only after harness-gate entry --story harness:DSH-M3
  --stage DH-S-22 holds; the bridge runs TestRealModelApprovalsAndSessionGrants of the scenario
  package and prints the row: line the operator inserts into evidence/DH-S-22.md.

  Scenario: Real model approvals
    Given the browser preflight passes
    Then the bridge runs TestRealModelApprovalsAndSessionGrants for DH-E-HUMAN-1 and the row reads passed
