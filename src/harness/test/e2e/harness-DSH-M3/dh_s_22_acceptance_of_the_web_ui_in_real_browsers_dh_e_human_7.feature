@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-browser-driven-acceptance-scenario-files
@DH-E-HUMAN-7 @TC-24s @venue:acceptance
Feature: DH-E-HUMAN-7 -- A directory granted for the session, listed, revoked and gone after a restart
  impl.md step 22.10, run at the acceptance venue by implementation-plan Stage
  5.9. The suite starts only after harness-gate entry --story harness:DSH-M3
  --stage DH-S-22 holds; the bridge runs TestDirectoryGrantLifecycle of the scenario
  package and prints the row: line the operator inserts into evidence/DH-S-22.md.

  Scenario: Directory grant lifecycle
    Given the browser preflight passes
    Then the bridge runs TestDirectoryGrantLifecycle for DH-E-HUMAN-7 and the row reads passed
