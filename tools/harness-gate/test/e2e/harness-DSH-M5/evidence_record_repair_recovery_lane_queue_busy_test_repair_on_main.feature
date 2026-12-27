@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-lane-queue-busy-test-repair-on-main @setup-inline
Feature: Lane Queue Busy Test Repair on Main (Stage 22.7, P-250)
  Four tests held the queue lock for a fixed 12 s while the code under test waits 10 s for it, so a
  slow machine reached the lock after the hold had ended. The hold now lasts until the test ends it.
  H is the stage PR's head, found by its branch with gh and fetched as refs/pull/<n>/head. The runs
  are made here, in temporary worktrees of H and of its merge base with origin/main. The delayed run
  is also made on the merge base, where it must fail: an overlay that go ignores would pass there.
  A missing gh, network or full history fails, never skips.

  Scenario: The busy queue tests no longer depend on how fast the machine is
    Given a clean worktree of the stage PR's head H
    And outside it a copy of H's lanediag.go that sleeps 5 seconds directly before the if that calls yieldLaneTurn in yieldTurn, and an overlay file that puts the copy in place
    When the subtest the_queue_lock_is_busy_at_its_yield runs once on H with the overlay
    Then the run exits 0 with a PASS line for the subtest and no FAIL or SKIP line
    And the same run on H's merge base with origin/main exits 1 with the subtest's FAIL line and the two errors of a hold that ended too early

  Scenario: The four busy queue tests keep their checks
    Given a clean worktree of the stage PR's head H
    When the four busy queue tests run three times on H and are compared with those at the merge base with origin/main
    Then the run exits 0 with three PASS lines for each of the four tests and no FAIL or SKIP line
    And no t.Error, t.Errorf, t.Fatal, t.Fatalf, wantExit or wantTurn line of the four tests is removed or changed
    And holdQueue is called four times, each time followed in its test by a resume and a wait on that hold
    And nothing else in the four tests differs

  Scenario: The queue lock repair is proved on both hosts and changes three test files
    Given the stage PR's head H with origin/main fetched, and the PR's Queue lock test repair (P-250) block
    When the ancestry of the block's commit C and its three-dot numstat against origin/main are read, without this stage's e2e files
    Then C is in H's history and is the commit of the edit
    And the numstat equals the one the block quotes and names only lanediag_test.go, lanequeue_test.go and lanerun_test.go
    And the block quotes the run of the four tests at C with exit code 0 on Windows and in WSL
    And the block quotes the delayed run with exit code 1 and its two error lines at C's merge base B, and with exit code 0 at C
    And the block quotes the build gate through staticcheck at C with exit code 0
    And the five runs are in order from one queuelock log named after C, whose last line is "ended: " with a time
