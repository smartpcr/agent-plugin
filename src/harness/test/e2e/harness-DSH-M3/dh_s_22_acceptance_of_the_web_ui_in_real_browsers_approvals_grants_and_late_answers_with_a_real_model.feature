@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-approvals-grants-and-late-answers-with-a-real-model @setup-inline
@TC-24s @proof:service:model-route-claude-code @proof:service:chromium
Feature: Approvals, grants and late answers with a real model (implementation-plan Stage 5.9)
  impl.md steps 22.9 and 22.10. The suite drives the scenario package through the
  bridge (bridge_test.go) against the dsh built from this checkout, a real
  Chromium (DSH_BROWSER, else the machine's Chrome; the preflight fails, never
  skips) and the operator's signed-in Claude Code route. Whether that route is
  provided is decided by running its preflight, TestSignedInRoutePreflight on
  route claude-code: when it passes the row's scenario runs on the route and
  must read passed with "evidence: real-model" and the model id; when it fails
  the row records "not run (model-route-claude-code preflight failed)" and
  acceptance stays open. Either way the row's own scenario is run once with the
  route's inputs blanked and must fail, never pass: no stand-in closes a
  real-model row (M3-C-6). When the harness-gate DH-S-22 entry holds the rows go
  to the story's evidence/runs directory; before it holds (M3-DEC-1) they go to a
  scratch tree, so they are never taken for evidence.

  @DH-E-HUMAN-1
  Scenario: Real model approvals
    Given the browser preflight passes
    And the DH-S-22 entry decides where the rows are recorded
    And the model-route-claude-code preflight TestSignedInRoutePreflight has run on route claude-code
    When DH-E-HUMAN-1 runs TestRealModelApprovalsAndSessionGrants on the route, or is recorded not run without it
    Then the DH-E-HUMAN-1 row reads passed on the route, else "not run (model-route-claude-code preflight failed)"
    And the DH-E-HUMAN-1 row's evidence is real-model and a passed run logs the route claude-code with its model id
    And without the route's inputs TestRealModelApprovalsAndSessionGrants fails naming the missing input and never passes

  @DH-E-HUMAN-6
  Scenario: Late answer after restart
    Given the browser preflight passes
    And the DH-S-22 entry decides where the rows are recorded
    And the model-route-claude-code preflight TestSignedInRoutePreflight has run on route claude-code
    When DH-E-HUMAN-6 runs TestQuestionTimesOutSurvivesRestartAndIsAnsweredOnce on the route, or is recorded not run without it
    Then the DH-E-HUMAN-6 row reads passed on the route, else "not run (model-route-claude-code preflight failed)"
    And the DH-E-HUMAN-6 row's evidence is real-model and a passed run logs the route claude-code with its model id
    And a passed DH-E-HUMAN-6 run is the claude-code leg of TestQuestionTimesOutSurvivesRestartAndIsAnsweredOnce, passed once
    And without the route's inputs TestQuestionTimesOutSurvivesRestartAndIsAnsweredOnce fails naming the missing input and never passes

  @DH-E-HUMAN-7
  Scenario: Directory grant lifecycle
    Given the browser preflight passes
    And the DH-S-22 entry decides where the rows are recorded
    And the model-route-claude-code preflight TestSignedInRoutePreflight has run on route claude-code
    When DH-E-HUMAN-7 runs TestDirectoryGrantLifecycle on the route, or is recorded not run without it
    Then the DH-E-HUMAN-7 row reads passed on the route, else "not run (model-route-claude-code preflight failed)"
    And the DH-E-HUMAN-7 row's evidence is real-model and a passed run logs the route claude-code with its model id
    And without the route's inputs TestDirectoryGrantLifecycle fails naming the missing input and never passes

  @M3-C-6 @proof:golden
  Scenario: Replay evidence refused
    Given the harness-gate fixture tree "testdata/closure/m3/real_model_replay" laid over the closed M2 records
    And its DH-E-HUMAN-1 row reads "evidence: replay" while its index lists DH-E-HUMAN-1 with "evidence: real-model"
    When "harness-gate ready --story harness:DSH-M3 --stage DH-S-22 --root <tree>" runs
    Then it exits 1 reporting "DH-E-HUMAN-1: replay evidence cannot close a real-model row (M3-C-6)"
    And its output equals the "real_model_replay: ready --story harness:DSH-M3 --stage DH-S-22" section of testdata/closure/m3/expected.golden
