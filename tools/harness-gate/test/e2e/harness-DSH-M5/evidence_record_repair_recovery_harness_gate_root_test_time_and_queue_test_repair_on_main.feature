@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-harness-gate-root-test-time-and-queue-test-repair-on-main @setup-inline
Feature: Harness Gate Root Test Time and Queue Test Repair on Main (Stage 22.18, P-269)
  Six tests of the gate module raced the start of a process against a short fixed time, and most of
  the root package's tests ran one after another. X is the stage PR's head, found by its branch with
  gh and fetched as refs/pull/<n>/head; M is its merge base with origin/main. The slow start is run
  here, in temporary worktrees of X and of M, where it must fail: an overlay that go ignores would
  pass there. The long runs of the proof commit C and its merge base B are read from the PR's block.
  A missing gh, network or full history fails, never skips.

  Scenario: The six load-sensitive tests pass on a slow start
    Given a clean worktree of the stage PR's head X
    And outside it copies of lanequeue.go, ackprobe.go and acceptance/dhs39stdio.go with the three delays of P-269 (5) (b), and an overlay file that puts them in place
    When the six load-sensitive tests run once on X with the overlay
    Then the run exits 0 with a top-level PASS line for each of the six tests and no SKIP line
    And the same run on M with the same delays exits 1 with a top-level FAIL line for each of the five tests that P-269 (5) (b) names

  Scenario: The repair drops no test and touches test files only
    Given the stage PR's head X and its merge base M with origin/main fetched
    When the changed paths from M to X, without this stage's e2e files, and those files at M and at X are read
    Then every path starts with tools/harness-gate/ and ends with _test.go
    And every top-level Test function of these files at M is there at X
    And no added line calls t.Skip, t.Skipf, t.SkipNow, testing.Short or requireSelfGate or is a go:build line
    And no test or subtest that holds t.Parallel() calls t.Setenv or t.Chdir
    And TestLanerunStandEndsWithoutTheLock still asserts laneExitNotAcquired for a busy lock

  Scenario: The root tests take at most 60% of their old time and pass on both hosts
    Given the PR's Gate root tests (P-269) block with the C and B of P-276 (1), C in X's history and B its merge base with origin/main
    And below the block the heading "Replaced proof on f030f739 (P-276)", where nothing counts
    When the block's logs, tries and eleven runs are read
    Then the lanerun log of the proof has an "acquired after" line and exit 0, and no two tries have the same launch name
    And the refusals and the set-up failures are listed or none, with at most one set-up failure, caused by something the agent made
    And each WSL run quotes its supervisor log with its hold, a swept line and exit 0, and no quoted line holds "tree not emptied"
    And the eleven runs of P-269 (5) are from one log, each with its commit, command, exit code, panic lines and FAIL lines
    And the block names the processor limits of P-276 (2), and each of the eleven runs has them
    And run (a) has exit code 0 on Windows and in WSL
    And run (b) has exit code 0 at C, and 1 at B with a top-level FAIL line for each of the five tests
    And run (c) has exit code 0 three times at C, and both of its runs at B are valid
    And the two Windows times of (c) at C are together at most 60% of the two at B
    And run (d) ended inside 110 minutes with exit code 0 or outside failures only, and run (e) has exit code 0
    And each replaced log of C is listed with its SHA-256, its reason and the two lists, within the limits of P-269 (5)
    And from C to X only merges of origin/main change tools/harness-gate
