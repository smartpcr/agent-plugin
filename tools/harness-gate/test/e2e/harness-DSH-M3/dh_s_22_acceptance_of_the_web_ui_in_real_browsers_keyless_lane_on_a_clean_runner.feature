@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-keyless-lane-on-a-clean-runner @setup-inline
Feature: Keyless lane on a clean runner (Stage 5.2, impl.md 22.1, DH-E-WEBAPP-5, TC-19s)
  The committed harness-browser-lane.yml runs the keyless lane (the TestLane*
  tests of src/harness/internal/testkit/web, -tags scenario) on one fresh
  GitHub-hosted runner per OS, with the runner's Chrome exported as
  DSH_BROWSER and no secret, plus three control builds that must each fail it.
  Its two jobs give DH-E-WEBAPP-5 its Linux and Windows rows in
  evidence/DH-S-22.md: leg required, evidence replay, result passed, each with
  its own run link; the closure gate owes the stage both rows.
  Proof: service:chromium is provided by the hosted runners (their Chrome as
  DSH_BROWSER). The gate host has no browser (M3-C-15), so the suite reads the
  actual hosted run of the lane on this commit's lane inputs from the GitHub
  API (jobs, runner images, step results and job logs) instead of inventing
  its result; it runs the lane itself only where DSH_BROWSER is provided. The
  browser preflight's failure without a browser is run here, browser-free.
  The row-needs-both-OS-runs half is golden (testdata/closure/m3/expected.golden).

  Scenario: Clean runners pass keyless
    Given the committed lane workflow ".github/workflows/harness-browser-lane.yml" with one job per hosted OS "ubuntu-latest" and "windows-latest", each exporting the runner's Chrome as DSH_BROWSER
    And the workflow references no secret, names no environment and grants only "contents: read"
    And the latest completed hosted run of that workflow whose "src/harness" tree and workflow file equal this commit's
    When its jobs, their steps and their logs are read from the GitHub API
    Then the run and both its jobs concluded success, each job on its own fresh GitHub-hosted "ubuntu-latest" or "windows-latest" image with the runner's Chrome as DSH_BROWSER and no secret masked in its lane and control steps
    And in each job every lane test "TestLaneSendApproveOnceAndReload TestLaneNetworkCut TestLaneResetKeepsComposerAndApprovals TestLaneHostileOutputIsInert TestLaneWorkspaceAndSessionLifecycle" passed once and none skipped or failed, so no tripwire fired
    And in each job each control build "lanecontrol_drop_event lanecontrol_script_error lanecontrol_unused_recording" failed the lane with a failing TestLane test
    And here, with DSH_BROWSER naming no browser, the lane fails on the browser preflight and skips nothing
    And where DSH_BROWSER is provided here, the lane passes on it and each control build fails it
    And the two jobs' DH-E-WEBAPP-5 rows, each leg "required", evidence "replay", result "passed" with the job's own run link, make "ready --story harness:DSH-M3 --stage DH-S-22" exit 0 over the multi_browser tree
    And either OS row alone leaves ready naming the other OS row as owed
    And the live DH-S-22 record, once it exists, holds Linux and Windows rows in that form whose run links are passed jobs of the lane workflow on their own OS and ready names no DH-E-WEBAPP-5 blocker; while it is absent the DH-S-22 entry refuses, so no record precedes it

  Scenario: Row needs both OS runs
    Given the committed fixture tree "testdata/closure/m3/multi_browser/" whose DH-E-WEBAPP-5 obligation has only its "Linux" variant row with leg "required"
    When "harness-gate ready --story harness:DSH-M3 --stage DH-S-22 --root <tree>" runs over it
    Then it exits 1 with one blocker naming the owed "Windows" variant row of DH-E-WEBAPP-5 as missing
    And its exit code and stdout equal the "multi_browser" DH-S-22 section of "testdata/closure/m3/expected.golden"
    And the committed fixture tree is unchanged
