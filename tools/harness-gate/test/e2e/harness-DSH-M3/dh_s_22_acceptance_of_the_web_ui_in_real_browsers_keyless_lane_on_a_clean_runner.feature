@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-keyless-lane-on-a-clean-runner @setup-inline
Feature: Keyless lane on a clean runner (Stage 5.2, impl.md 22.1, DH-E-WEBAPP-5, TC-19s)
  The committed harness-browser-lane.yml runs the keyless lane (the TestLane*
  tests of src/harness/internal/testkit/web, -tags scenario) on one hosted
  runner per OS, with the runner's Chrome exported as DSH_BROWSER and no
  secret, plus three control builds that must each fail it. Its two jobs give
  DH-E-WEBAPP-5 its Linux and Windows rows in evidence/DH-S-22.md: leg
  required, evidence replay, result passed, each with its own run link; the
  closure gate owes the stage both rows.
  Proof: service:chromium (DSH_BROWSER, else the hosted runner's Chrome; the
  browser preflight fails, never skips, when absent), the closure gate built
  from this module, and golden (testdata/closure/m3/expected.golden).

  Scenario: Clean runners pass keyless
    Given the committed lane workflow ".github/workflows/harness-browser-lane.yml" with one job per hosted OS "ubuntu-latest" and "windows-latest", each exporting the runner's Chrome as DSH_BROWSER
    And the workflow references no secret, names no environment and grants only "contents: read"
    And this runner's Chrome is exported as DSH_BROWSER
    When the lane runs on this runner with no secret and no model key in its environment
    And the control builds "lanecontrol_drop_event lanecontrol_script_error lanecontrol_unused_recording" run the lane
    And the lane runs with DSH_BROWSER naming no browser
    Then every lane test "TestLaneSendApproveOnceAndReload TestLaneNetworkCut TestLaneResetKeepsComposerAndApprovals TestLaneHostileOutputIsInert TestLaneWorkspaceAndSessionLifecycle" passed once and none skipped or failed, so no tripwire fired
    And each control build failed the lane with a failing TestLane test
    And without a browser the lane failed on the browser preflight and skipped nothing
    And this runner's DH-E-WEBAPP-5 row and the other OS's row, each leg "required", evidence "replay", result "passed" with its own run link, make "ready --story harness:DSH-M3 --stage DH-S-22" exit 0 over the multi_browser tree
    And either OS row alone leaves ready naming the other OS row as owed
    And the live DH-S-22 record holds that Linux and Windows row form whenever ready exits 0 over it, and while it is absent the DH-S-22 entry refuses

  Scenario: Row needs both OS runs
    Given the committed fixture tree "testdata/closure/m3/multi_browser/" whose DH-E-WEBAPP-5 obligation has only its "Linux" variant row with leg "required"
    When "harness-gate ready --story harness:DSH-M3 --stage DH-S-22 --root <tree>" runs over it
    Then it exits 1 with one blocker naming the owed "Windows" variant row of DH-E-WEBAPP-5 as missing
    And its exit code and stdout equal the "multi_browser" DH-S-22 section of "testdata/closure/m3/expected.golden"
    And the committed fixture tree is unchanged
