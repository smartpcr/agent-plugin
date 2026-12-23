@story-harness:DSH-M5 @phase-lane-proof-test-repair-recovery @stage-lane-proof-timeout-and-plugin-start-repairs-on-main @setup-inline
Feature: Lane Proof Timeout and Plugin Start Repairs on Main (Stage 21.1, P-186 (2), P-189 (2), P-190, P-191)
  Stage 21.1 repairs six tests of the lane proof on main and lifts stub-plugin's Linux coverage. H is
  the stage PR's head, found by its branch with gh and fetched as refs/pull/<n>/head. The PR
  description is read as P-87 (3) reads it, after a gh auth status preflight (a failure is
  "fail (preflight)", never a skip). This run executes no go command: the repetitions, Forge's test
  command and (o1)'s -list runs were made once each on H, in fresh clean worktrees on their host, and
  are read from their sealed records in testdata/m5lpt (P-191 (2)). The whole-module and
  changed-coverage runs are read from the output lines quoted in the blocks P-191 (3) appends to the
  PR description, and each result is derived from those lines. The git and gh reads are live.

  Scenario: The delegate tests hold under repetition with the race detector on both hosts
    Given the stage PR's head H with origin/main fetched and its PR description read with gh pr view
    When the sealed records of the two delegate tests' 20 -race repetitions on H are read for the Windows lane host and WSL
    And the three-dot diff of src/harness/internal/delegate against origin/main is read
    Then each run exits 0
    And TestACPAndDshSDKChildrenMountFromALayer counts 20 PASS, 0 FAIL and 0 SKIP on both hosts
    And TestKilledHostSettlesTheBackgroundWorkflowJob counts 20 PASS, 0 FAIL and 0 SKIP on Windows and in WSL the same or 20 SKIP with the merge base's message
    And the diff removes no line holding t.Fatal, t.Error or want and adds no t.Skip

  Scenario: The pwsh executor and the stalled-cleanup install hold under repetition
    Given the stage PR's head H with origin/main fetched and its PR description read with gh pr view
    When the sealed records of TestPwshExecutor's and TestCancelledUploadWithAStalledCleanupReturns's 20 -race repetitions on H are read for the Windows lane host and WSL
    Then each run exits 0
    And TestPwshExecutor counts 20 PASS, 0 FAIL and 0 SKIP on Windows and in WSL the same or 20 SKIP with the merge base's message
    And TestCancelledUploadWithAStalledCleanupReturns counts 20 PASS, 0 FAIL and 0 SKIP on both hosts
    And the Windows output holds no "sandbox/launch-failed" and no output holds "ssh/connect-failed"
    And install_test.go on H still asserts the cleanup failure and that Install returns

  Scenario: The plugin host survives an unload during a start, and stub-plugin clears its Linux pin with a margin
    Given the stage PR's head H with origin/main fetched and its PR description read with gh pr view
    When the sealed records of TestHostUnloadDuringAStartEndsTheAttachment's 20 -race repetitions on H are read for the Windows lane host and WSL
    And the WSL changed-coverage runs in the P-191 (3) proof block for H are read
    Then each run exits 0
    And TestHostUnloadDuringAStartEndsTheAttachment counts 20 PASS, 0 FAIL and 0 SKIP on both hosts
    And the test on H still fails unless the last event is detached{host-unloaded}
    And coverage.go is unchanged, or drops only pins of Limits packages that the block quotes as (R2s) edits
    And one or two WSL changed-coverage runs are quoted on a head whose measurement inputs equal H's, with no (R1) failure and no (R2) result
    And stub-plugin's WSL result on that head is exactly one of (A) complete first, (B) (R3) first then complete, or (C) (R3) twice

  Scenario: The six tests pass inside the test gate's whole-module run on both hosts
    Given the stage PR's head H with origin/main fetched and its PR description read with gh pr view
    When the whole-module -race runs on the Windows lane host and in WSL in the P-191 (3) proof block for H are read
    Then each host's run is quoted with its command, start and end lookup lines and exit code
    And each of the six tests' quoted output lines give pass, an allowed skip in WSL, or twice not reached with its repetition's record as substitute, on each host, as the block's table says
    And every other FAIL leaf is quoted, and neither the go test -list records on H and the merge base (o1) nor its three runs on each (o2) make it the stage's
    And no commit after the runs' head changes a Limits path

  Scenario: The repairs stay inside their limits and pass Forge's test command
    Given the stage PR's head H with origin/main fetched and its PR description read with gh pr view
    When the name-only and full three-dot diffs of H against origin/main are read
    And the sealed record on H of every per-iteration test command of Forge that the diff calls for is read, the gate module's only when it lists coverage.go
    Then the diff lists only files the Limits admit, and no lane record, golden file or other file under tools/
    And each non-test file the diff changes is named in the PR's Repairs blocks with its cause and a regression test in its package
    And the diff adds no t.Skip and removes no func Test line and no line holding t.Fatal, t.Error or want
    And each raised test-local deadline's source value is at most three times its old one and at most 2 minutes, and its entry gives both values and every P-190 (1) field
    And the diff's only added WithDeadline( lines are P-191 (1)'s three event waits, each meeting its conditions on H and named in the Repairs as merged block
    And each test command exits 0 with an ok or [no test files] line for each package and no "--- FAIL" line

  Scenario: The stalled plugin gets its gap session under repetition on both hosts (P-189 (2))
    Given the stage PR's head H with origin/main fetched and its PR description read with gh pr view
    When the sealed records of TestStalledPluginGetsAGapSessionContinues's 20 -race repetitions on H are read for the Windows lane host and WSL
    Then git grep finds the test once on H, in owned_test.go
    And each run exits 0
    And TestStalledPluginGetsAGapSessionContinues counts 20 PASS, 0 FAIL and 0 SKIP on both hosts
    And the Sixth test sub-block's fence holds P-189 (2) (f)'s seven lines with their pinned digests, and no other text of line 510 is published
    And each host's reproduction block exists once, inside its size limits, with the class its written fields give
    And the sub-block gives the cause and its regression test or, with neither host reproduced, the removed time dependence, and P-191 (1)'s event wait has its entry
    And the sixth test's class in each host's whole-module run on H is pass or twice not reached, never an allowed skip
