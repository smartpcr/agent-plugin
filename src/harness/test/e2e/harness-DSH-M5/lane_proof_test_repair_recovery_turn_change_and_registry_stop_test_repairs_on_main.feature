@story-harness:DSH-M5 @phase-lane-proof-test-repair-recovery @stage-turn-change-and-registry-stop-test-repairs-on-main @setup-inline
Feature: Turn Change and Registry Stop Test Repairs on Main (Stage 21.2, P-192)
  Stage 21.2 repairs three tests of the lane proof on main: two turn change tests whose fixed limits
  were shorter than real git needs on a loaded host, and a registry stop test that asked for a tree its
  own StopAll may already have ended. H is the stage PR's head, found by its branch with gh and fetched
  as refs/pull/<n>/head. Each forced order is built as a go overlay outside the repository and run
  here, on the Windows lane host, in a temporary worktree of H; go ignores an overlay whose path it
  does not recognise, so each overlay is first proven to be read. The runs on the merge base, in WSL
  and of the whole module are read from the PR description's Repairs (P-192) block. A missing gh,
  network, Windows host or C toolchain fails, never skips.

  Scenario: The turn change tests pass when every git start is slow
    Given the stage PR's head H with origin/main fetched and its Repairs (P-192) block read with gh pr view
    And an overlay of H's changes_test.go that sleeps 1.5 seconds first in startsUnconfined.Prepare
    When the two turn change tests run once with -race and the overlay on the Windows lane host
    Then the run exits 0 with one PASS line for each of the two tests and no FAIL or SKIP line
    And the block quotes the same command on Windows with the merge base's file, exit code 1 and both diagnostics in TestTurnChangesSurviveLaggingDelivery's own output
    And the block quotes the merge base's file in WSL with its exit code and one result line for each test
    And the block quotes the repaired file in WSL with exit code 0

  Scenario: The registry stop test passes when the killed tree is gone first
    Given the stage PR's head H with origin/main fetched and its Repairs (P-192) block read with gh pr view
    And an overlay of H's registry_internal_test.go that waits for TreeGone directly after the StopAll error check
    When the registry stop test runs 20 times with -race and the overlay on the Windows lane host
    Then the run exits 0 with 20 PASS lines and no FAIL or SKIP line
    And the block quotes on each host the merge base's file with exit code 1 and 20 of 20 repetitions failing because the tree was no longer live
    And the block quotes on each host the repaired file with exit code 0 and 20 PASS lines

  Scenario: The three tests hold under repetition and in the whole-module run on both hosts
    Given the stage PR's head H with origin/main fetched and its Repairs (P-192) block read with gh pr view
    When the driver and subprocess packages are compared between the block's proof head and H
    Then the comparison prints nothing
    And the block quotes on each host 20 driver repetitions with 40 PASS lines and 200 registry repetitions with 200, both with exit code 0 and no FAIL or SKIP line
    And the block quotes on each host the whole-module run on the proof head with its lookup lines, its exit code and one PASS and no FAIL line for each of the three tests
    And Other failures seen (P-192) lists every other failing test of those runs or says none

  Scenario: The two test repairs stay inside their limits and pass Forge's test command
    Given the stage PR's head H with origin/main fetched and its Repairs (P-192) block read with gh pr view
    When the three-dot diff of H against origin/main is read
    And Forge's test command runs on H for the driver and subprocess packages
    Then the command exits 0 with an ok line for each package
    And the diff changes only the two repaired test files and at most driver_test.go, with no lane record and nothing under tools/
    And rig.idle still has its 10 seconds
    And the diff adds no t.Skip, time.After or WithTimeout, and each WithDeadline it adds ends with the test's own context and deadline
    And every assertion the merge base makes in the three tests is still made, the one after StopAll on the registry's own list under its lock
