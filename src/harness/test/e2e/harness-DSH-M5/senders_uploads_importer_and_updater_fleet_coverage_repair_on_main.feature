@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-fleet-coverage-repair-on-main @setup-inline
Feature: Fleet Coverage Repair on Main (Stage 3.19, P-119 (3), P-120)
  Stage 3.19 adds Stage 5.2's src/harness/internal/connect/mcp/fleet/fleet_branches_test.go to main
  byte for byte. "This stage's PR head" H is the stage PR's head (refs/pull/<n>/head, found by branch
  with gh pr list); its description and evidence comments are read with gh pr view and gh api (P-87 (3)).
  P-120 (2) bounds the e2e agent to four WSL runs on H, once each and never again: each runs live in a
  fresh clean ext4 checkout of H in the lane machine's WSL distribution, its output and profile sealed
  in testdata/fcr/ as it ends, and every later suite run reads that sealed record. On the Windows lane
  host nothing runs: its check of T and its changed-coverage runs are read from the PR's published
  Fleet repair on main (P-119) record, rebuilt from their Fleet run output (P-120) and Fleet qualifying
  profile (P-120) blocks and checked with sha256.

  Scenario: The fleet package's own tests cover 86% or more and pass (P-119 (3))
    Given this stage's PR head H and its PR description and evidence comments read with gh pr view and gh api
    And a fresh clean checkout of H in the lane machine's WSL distribution
    When in WSL the baseline coverage command runs once on the fleet package and the profile's blocks are counted
    And in WSL the TestFleetBranch tests run once with -count=3 -race
    And on Windows the Fleet repair on main (P-119) block's check of T is read for H or a head H stands on, and only the runs it lacks run once each on H on the Windows host and are published
    And each qualifying profile and each case-F run output is rebuilt from its published blocks, hash-checked and recounted
    Then in WSL the profile shows 100*covered >= 86*total
    And in WSL both commands exit 0 and print no "--- FAIL" or "WARNING: DATA RACE" line
    And on Windows the recorded TestFleetBranch run exited 0 with no "--- FAIL" line
    And the Windows coverage proof is a passing ordinary run, or a case-F run with (i) and (ii) passing on one head, at 100*covered >= 86*total, each named with its head's SHA
    And each rebuilt profile's hash and recount equal its block's, and each rebuilt case-F output's hash equals its block's and meets P-120 (1)

  Scenario: The branch adds Stage 5.2's fleet test file byte for byte and the changed-coverage check passes (P-119 (3))
    Given this stage's PR head in a full-history checkout with origin/main fetched and its PR description read with gh pr view
    When the stage's diff from its merge base with origin/main is listed with git diff --name-status, Forge's clean merges of main excluded
    And git rev-parse reads the blob of fleet_branches_test.go at the PR head
    And on each host the block's changed-coverage record for the head, or a head with the same measurement inputs, is read with its published Fleet run output blocks
    And changed-coverage runs only on a host with no settlement and fewer than three recorded runs on the head
    Then the list is exactly the one added file src/harness/internal/connect/mcp/fleet/fleet_branches_test.go
    And the blob is b33675de85d680911a3ce833c72f9238dfa095cf
    And each host's recorded or new pass exits 0 with the internal/connect/mcp/fleet line complete, 85% or more and floor 85, or on Windows the head is covered (P-120 (3)) by three inconclusive runs with case F among them and a qualifying profile
    And no host has more than three runs on the head, and each run before a host's settling run is inconclusive
    And the Fleet repair on main (P-119) block names those outputs

  Scenario: A fleet branch the tests did not reach fails the package's figure
    Given in the lane machine's WSL distribution only, a fresh clean checkout of the branch head and a scratch copy of it with fleet_branches_test.go removed
    When the baseline coverage command runs once on each, as two of the e2e agent's four WSL verification runs
    Then both runs exit 0 with no "--- FAIL" line
    And the copy's profile is under the floor, 100*covered < 85*total
    And the head's profile is at or above 86%, so the file is what lifts the figure
    And no Windows comparison is made
