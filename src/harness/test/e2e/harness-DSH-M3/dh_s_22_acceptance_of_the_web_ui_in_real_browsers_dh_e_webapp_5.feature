@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-browser-driven-acceptance-scenario-files
@DH-E-WEBAPP-5 @TC-19s @venue:acceptance
Feature: DH-E-WEBAPP-5 -- The keyless browser lane on a clean runner
  impl.md step 22.1, run at the acceptance venue by implementation-plan Stage
  5.2. The suite starts only after harness-gate entry --story harness:DSH-M3
  --stage DH-S-22 holds; the bridge runs the keyless lane's TestLane* tests of
  internal/testkit/web (its run contract, -tags scenario; operator decision
  webapp5-package), each of which must pass exactly once, and prints the row:
  line the operator inserts into evidence/DH-S-22.md.

  Scenario: Clean runners pass keyless
    Given the browser preflight passes
    Then the bridge runs TestLaneSendApproveOnceAndReload, TestLaneNetworkCut, TestLaneResetKeepsComposerAndApprovals, TestLaneHostileOutputIsInert, TestLaneWorkspaceAndSessionLifecycle of internal/testkit/web for DH-E-WEBAPP-5 and the row reads passed
