@story-harness:DSH-M5 @phase-worktrees-and-code-host-status @stage-isolated-worktree-child @setup-inline
Feature: Isolated Worktree Child
  The first three scenarios run the real dsh binary with a scripted model per agent and
  a delegation target with "isolation: worktree". The last two read this stage's merged
  pull request and the history it left.

  @proof:service:git @venue:gate
  Scenario: Isolated child works on its own branch
    Given a scratch repository made by git init, with the user's own uncommitted changes
    And a dsh host with x.worktree.service and a target with "isolation: worktree"
    When the parent delegates to the target, the child edits "a.txt" and the run settles
    Then subagent/settled says "completed" and names a new branch and its checkout
    And the child's edit is in that checkout only, and no branch has moved
    And once the user commits that checkout, the edit is on that branch only
    And the user's checkout, its status, HEAD and branch are unchanged

  @proof:service:git @venue:gate @edge
  Scenario: Cancelled isolated child leaves the tree untouched
    Given a scratch repository made by git init, with the user's own uncommitted changes
    And a dsh host with x.worktree.service and a target with "isolation: worktree"
    And an isolated child that has edited "a.txt" and is still at work
    When the parent cancels it
    Then subagent/settled says "aborted" and names a new branch and its checkout
    And the user's checkout, its status, HEAD and branch are unchanged
    And the child's worktree is released, kept as "dirty" for its unsaved edit
    And the user can remove that checkout and its branch, and nothing else is left

  @proof:service:tempfs @venue:gate @edge
  Scenario: Isolation unavailable outside Git
    Given a workspace that is not a Git repository
    And a dsh host with x.worktree.service and a target with "isolation: worktree"
    When the parent delegates to the target
    Then the call fails with "subagent/isolation-unavailable"
    And no child was started, and the workspace is unchanged

  @proof:service:github-test-repo @venue:gate
  Scenario: The isolated child is proved on Windows and in WSL (P-242)
    Given this stage's pull request #972, read with gh, with origin/main and the PR head fetched
    And its latest "No-lane proof (P-242)" block, which names H
    When the packages H changes, the commits after H and the lane record "win-fe0d75e-20261226T1209Z.txt" are read from git
    Then the block names H's merge base and tests the packages H changes, and it calls no lane record qualifying
    And every commit after H is a clean merge of main or changes only files under docs/
    And for Windows the lane record's lines count only when H is "a87c00a53391f056a4e423ee4860f86111608253", and a later H needs the runs that WSL needs
    And no run on H has a failure of the stage's own, and each started after H was committed
    And the last Tests run on H exits 0 with an ok line for every changed package that has tests, but for tests P-242 (4) sets aside
    And the last Tests run on H shows a PASS line for each of these tests:
      | TestIsolatedChildWorksOnItsOwnBranch         |
      | TestCancelledIsolatedChildLeavesTheUsersTree |
      | TestIsolationUnavailableStartsNoChild        |
      | TestIsolatedChildWritesOnlyItsWorktree       |
      | TestForChildReleasesByWhatTheChildLeft       |
    And the last Coverage run on H shows no failed rule, no paid-off pin and no failed test binary of a changed package but for tests set aside there, which "own failures:" names
    And every changed package that has statements has a figure of 85 or more in that run, or a fallback run whose counts reach 85%

  @proof:service:repo-files @venue:gate
  Scenario: No lane file after iteration 20 (P-242 (1))
    Given this stage's pull request #972, read with gh, with origin/main and the PR head fetched
    When the PR's own commits after "eb18609a" and rows 54.2 and 54.8 of its evidence record are read from git
    Then none of those commits changes a file under "docs/stories/harness-DSH-M1/evidence/runs/"
    And both rows name Stage 7.5's records as the two-lane proof, and neither names Stage 7.2's
