@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-browser-driven-acceptance-scenario-files
@DH-E-HUMAN-6 @TC-24s @venue:acceptance
Feature: DH-E-HUMAN-6 -- A timed-out question survives a restart and is answered once
  impl.md step 22.10, run at the acceptance venue by implementation-plan Stage
  5.9. The suite starts only after harness-gate entry --story harness:DSH-M3
  --stage DH-S-22 holds; the bridge runs TestQuestionTimesOutSurvivesRestartAndIsAnsweredOnce of the scenario
  package and prints the row: line the operator inserts into evidence/DH-S-22.md.

  Scenario: Late answer after restart
    Given the browser preflight passes
    Then the bridge runs TestQuestionTimesOutSurvivesRestartAndIsAnsweredOnce for DH-E-HUMAN-6 and the row reads passed
