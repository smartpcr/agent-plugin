@story-harness:DSH-M5 @phase-lane-proof-test-repair-recovery @stage-replay-check-tree-stop-repair-on-main @setup-inline
Feature: Replay Check Tree Stop Repair on Main (Stage 21.4, P-196)
  On Windows the kill that holdTree returns came back before the processes it killed had ended, so the
  replay check could not remove its directory and failed a rehearsal that had passed. H is the stage
  PR's head, found by its branch with gh and fetched as refs/pull/<n>/head. Every run is made here, on
  the Windows lane host, in a temporary worktree of H or of its merge base with origin/main. An
  overlaid run must fail with the test's own FAIL line and message, which neither an overlay that go
  ignores nor a build error gives. A missing gh, network or Windows host fails, never skips.

  Scenario: The kill returns only when the whole tree has ended
    Given the stage PR's head H and its merge base with origin/main, each in a clean worktree on the Windows lane host
    And an overlay that lays H's tree_windows_test.go over the merge base
    When TestHoldTreeKillWaitsForTheTree runs once on H, and once on the merge base with the overlay
    Then the run on H exits 0 with one PASS line for the test and no FAIL or SKIP line
    And the run on the merge base exits 1 with the test's FAIL line and a message that counts the failed rounds of 20

  Scenario: A process cannot be created during the kill
    Given the stage PR's head H in a clean worktree on the Windows lane host
    And an overlay of H's tree_windows.go without the call that sets the job's active-process limit
    When TestHoldTreeKillRefusesANewProcess runs once on H without the overlay and once with it
    Then the run on H exits 0 with one PASS line for the test and no FAIL or SKIP line
    And the run with the overlay exits 1 with the test's FAIL line and a message naming a process that ran

  Scenario: Every call of the kill returns its error, and a run past its deadline reports it
    Given the stage PR's head H in a clean worktree on the Windows lane host
    And an overlay of H's tree_windows.go that keeps the kill's result in a variable of each call
    When TestHoldTreeKillReportsItsErrorToEveryCall runs once on H without the overlay and once with it
    Then the run on H exits 0 with one PASS line for the test and for each of its subtests calls and deadline, and no FAIL or SKIP line
    And the run with the overlay exits 1 with a FAIL line for the test and both subtests, because the concurrent call, the later call and runTree lost the planted error

  Scenario: The replay check no longer fails a run that passed
    Given the stage PR's head H in a clean worktree on the Windows lane host
    When TestReplayCheckStopsTheTree runs 20 times on H
    Then the run exits 0 with 20 column-0 PASS lines, no FAIL or SKIP line and no "being used by another process"
    And the PR's Repairs (P-196) block quotes that result for the Windows lane host on a commit whose tools/harness-gate is H's
    And the block quotes for WSL the run of TestReplayCheckStopsTheTree and TestReplayCheckRunsTheRehearsalKeyless with exit code 0 and both PASS lines

  Scenario: The repair stays inside its limits
    Given the stage PR's head H with origin/main fetched
    When the three-dot name list and diff of H against origin/main are read
    Then the diff's paths, without this stage's e2e files, are exactly tree_windows.go, tree_windows_test.go and the new tree_kill_windows_test.go
    And jobTree.kill, jobTree.alive, holdLaneTree and newJobTree are unchanged
    And no line of TestHoldTreeOwnsAnImmediateGrandchild is removed
    And no added line holds t.Skip, and none of tree_windows.go removes a file or directory or retries a removal
    And treeKillListed is assigned only in tree_kill_windows_test.go
    And the kill has one limit of 10 seconds, past which it returns an error naming the pids still running
    And the kill keeps its result outside the call, so every call returns the same one
