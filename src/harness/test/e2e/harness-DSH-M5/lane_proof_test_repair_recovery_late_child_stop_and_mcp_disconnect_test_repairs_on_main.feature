@story-harness:DSH-M5 @phase-lane-proof-test-repair-recovery @stage-late-child-stop-and-mcp-disconnect-test-repairs-on-main @setup-inline
Feature: Late Child Stop and MCP Disconnect Test Repairs on Main (Stage 21.3, P-193)
  Stage 21.3 stops a child that a tracked test starts after its deadline, makes the MCP disconnect test
  wait for a started server, and pays off the coverage debt of the skill file provider. The PR head is
  the head of the stage's PR, found by its branch with gh and fetched as refs/pull/<n>/head. The
  overlay runs, the coverage run and Forge's test command run here, in a temporary worktree of the PR
  head. The runs on the merge base, in WSL, repeated and of the whole module are read from the PR
  description's Repairs (P-193) block. A missing gh, network, Windows host or C toolchain fails, never
  skips. A run that Microsoft Defender blocked (P-197) is no result: it fails here and says so.

  Scenario: A child that starts after the deadline's stop is stopped
    Given the stage PR's head with origin/main fetched and its Repairs (P-193) block read with gh pr view
    And an overlay of the PR head's subprocess.go that sleeps 10 seconds first in Start
    When the two tracked deadline tests run once with -race and the overlay on the Windows lane host
    Then the run exits 0 with one PASS line for each of the two tests and no FAIL or SKIP line
    When the launcher's late tree test runs once with -race and no overlay on the Windows lane host
    Then the run exits 0 with one PASS line for the launcher test and no FAIL or SKIP line
    And the block quotes on each host the slow start on the merge base with exit code 1 and the child that was never stopped
    And the block quotes on each host the slow start on the repaired head with exit code 0

  Scenario: A slow MCP start no longer fails the disconnect test, and an ignored disconnect still does
    Given the stage PR's head with origin/main fetched and its Repairs (P-193) block read with gh pr view
    And an overlay of the PR head's subprocess.go that sleeps 10 seconds first in Start
    When the disconnect test runs once with -race and the overlay on the Windows lane host
    Then the run exits 0 with one PASS line for the disconnect test and no FAIL or SKIP line
    Given an overlay of the PR head's mcp.go whose connected never sees its context end
    When the disconnect test runs once with -race and the overlay on the Windows lane host
    Then the run exits 1 because Serve still waits 15 seconds after the ignored disconnect
    And the block quotes on each host the slow start on the merge base with exit code 1 and the MCP wait that seems to ignore the disconnect
    And the block quotes on each host both disconnect runs on the repaired head with these results

  Scenario: The skill file provider meets the floor without its debt entry on both hosts
    Given the stage PR's head with origin/main fetched and its Repairs (P-193) block read with gh pr view
    When the skill file provider's own tests run with -cover on the Windows lane host
    Then the run exits 0 with at least 86.0% of statements covered
    And commit T is an ancestor of the PR head, changes only the provider's test and coverage.go, and holds no fsprovider entry
    And the PR head's coverage.go does not name the provider
    And the diff of coverage.go adds no fsprovider line, deletes the one the merge base has or the block quotes the empty grep, and changes at most the two entries P-193 admits
    And the block quotes at least 86.0% for WSL, a changed-coverage line at floor 85 for each host and the six passing coverage gate tests on T

  Scenario: The four tests hold under repetition and in the whole-module run on both hosts
    Given the stage PR's head with origin/main fetched and its Repairs (P-193) block read with gh pr view
    When the stage's packages and coverage.go are compared between the block's proof head and the PR head
    Then the comparison prints nothing
    And the block quotes on each host ten repetitions with exit code 0, 40 PASS lines and no FAIL or SKIP line
    And the block quotes on each host one whole-module run on the proof head in which all four tests pass, with its lookup lines and exit code
    And the block quotes on each host a changed-coverage run with exit code 0 and each of the five packages at or over its floor
    And Other failures seen (P-193) lists every other failure of those runs or says none, and each blocked run with its Defender event

  Scenario: The repairs stay inside their limits and pass Forge's test command
    Given the stage PR's head with origin/main fetched and its Repairs (P-193) block read with gh pr view
    When the three-dot diff of the PR head against origin/main is read
    And Forge's test command runs on the PR head for the five packages
    Then the command exits 0 with an ok line for each package
    And the diff changes only the files P-193 admits, with no lane record, no budget and nothing under tools/ but coverage.go
    And the diff adds no t.Skip, removes no test and removes no assertion but the one the marker wait replaces
    And TestTrackedTestPastItsDeadline still makes its 30-second check, its abandoned check and both row checks unchanged
