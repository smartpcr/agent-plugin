@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-preview-coverage-repair-on-main @setup-inline
Feature: Preview Coverage Repair on Main (Stage 3.17, P-112 (3))
  Stage 3.17 adds src/harness/internal/ui/preview/preview_cover_test.go and deletes the
  internal/ui/preview line of CoverageDebt in tools/harness-gate/coverage.go, in one commit T.
  "This stage's branch head" is the stage PR's head (refs/pull/<n>/head, found by branch with
  gh pr list). The go commands run in fresh clean checkouts of it: a git worktree on this
  Windows host and a shallow ext4 checkout in the lane machine's WSL distribution. The
  changed-coverage command, which may outlast the suite's deadline, runs live when the deadline
  allows, else replays the sealed record of a live run of it on that head (testdata/pcr/).

  Scenario: The preview package's own tests cover 86% or more and pass (P-112 (3))
    Given a fresh clean checkout of this stage's branch head on the Windows lane host and in the lane machine's WSL distribution
    When on each host the baseline coverage command runs on the preview package and the profile's blocks are counted
    And on each host the TestPreviewCover tests run with -count=3
    Then on both hosts the profile shows 100*covered >= 86*total
    And on both hosts both commands exit 0 and print no "--- FAIL" line
    And the committed preview_cover_test.go holds no time.Sleep

  Scenario: The preview pin is gone and the changed-coverage check passes (P-112 (3))
    Given this stage's PR head in a full-history checkout with origin/main fetched and its PR description read with gh pr view
    When the stage's diff from its merge base with origin/main is listed with Forge's clean merges of main excluded
    And git grep looks for the internal/ui/preview pin in the PR head's tools/harness-gate/coverage.go
    And T is found as the commit that adds preview_cover_test.go
    And the six-test check of the tests-and-pin check step runs
    And the changed-coverage command runs with --complete --limit 180m
    Then the list names only preview_cover_test.go and at most coverage.go, whose -U0 diff against the merge base deletes only the internal/ui/preview line and adds none
    And T deletes the pin in the same commit that adds the test file, so no commit holds the tests beside the pin
    And the grep prints nothing
    And the six-test check exits 0 with each of its six tests passing
    And the changed-coverage command exits 0 with the internal/ui/preview line complete, 85% or more and floor 85
    And the PR's Preview repair (P-112) block names those outputs
