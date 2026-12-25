@story-harness:DSH-M5 @phase-worktrees-and-code-host-status @stage-worktree-enter-exit-and-owned-cleanup @setup-inline
Feature: Worktree Enter Exit and Owned Cleanup
  The first three scenarios run x.worktree on real Git repositories made by git init
  in a temporary directory, the third in the real dsh binary. The last two read this
  stage's merged pull request and the history it left.

  @proof:service:git @venue:gate
  Scenario: Enter and exit restore the tree
    Given a scratch repository created by git init, holding one commit and the user's own uncommitted change
    And a host that mounts x.worktree.service, with a session in the original checkout
    When the session enters the worktree "feature"
    Then "git worktree list" shows it on the branch "dsh-feature" and the session is in it
    When the session commits a file there and exits
    Then the session is back in the original checkout
    And the original checkout's HEAD, branch, files and status are unchanged
    And the commit is on "dsh-feature" only

  @proof:service:git @venue:gate @edge
  Scenario: Dirty worktree not removed
    Given a scratch repository created by git init, holding one commit and the user's own uncommitted change
    And a host that mounts x.worktree.service, with a session in the original checkout
    And the session owns the clean worktree "tidy" and the worktree "wip" with an uncommitted file
    When the session is deleted
    Then the cleanup removes the checkout of "tidy" and its worktree entry in Git, and keeps its branch
    And the worktree "wip", its branch and its uncommitted file remain
    And Pending names only "wip", retained as "dirty"

  @proof:service:dsh-process @venue:gate @edge
  Scenario: Kill mid-create is repairable
    Given a scratch repository created by git init, with a branch and a worktree of the user's own
    And a dsh host with a scripted model, x.worktree and a Git that stops before a checkout
    And a session that has entered a worktree of the repository before
    When dsh is killed between the branch creation and the checkout of the worktree "crash"
    Then the branch "dsh-crash" and its empty worktree are left
    When dsh restarts on the session
    Then it reports the create of "crash" as uncertain and that nothing was removed
    And Pending names the create of "dsh-crash" "uncertain"
    And nothing was deleted
    When the uncertain create is restored
    Then the worktree "crash" is complete on "dsh-crash" and nothing is pending
    And the user's own branch and worktree are unchanged

  @proof:service:git @venue:gate
  Scenario: The worktree code is proved on Windows and in WSL (P-224)
    Given this stage's pull request, read with gh, with origin/main and the PR head fetched
    And its latest "No-lane proof (P-224)" block, which names H; once the PR has merged, its "No-lane proof (P-224), after the merge" block
    And once the PR has merged, H fetched from the block's bundle into a temporary repository by P-231 (3)
    When the packages H changes, their CoverageDebt pins and the first-parent commits after H are read from git
    Then R223 "c6b506fd" is in H, and the block names H's merge base with origin/main
    And each host's last Tests run on H exits 0 with an ok line for every changed package that has tests
    And each host's last Tests run shows a PASS line for each of these tests:
      | TestEnterCommitExitLeavesTheOriginalCheckout |
      | TestDirtyWorktreeSurvivesDelete              |
      | TestKillMidCreateIsRepairable                |
    And each host's last Coverage run on H gives every changed package that has statements and no pin a figure of 85 or more, or its own-test counts stand in by P-224 (3b) case 3
    And each host's own-test counts of every pinned package meet its pin or its merge-base figure
    And each host's last Coverage run on H shows no failure, no paid-off pin and no failed test binary of a changed package, and "own failures: none"
    And before the merge H is on the PR's history, and after it H is one commit of test files on the merged head, whose blobs the e2e stage's worktree has, or its PR head once it has a PR (P-231, P-232)
    And every commit after H is a clean merge of main or changes only files under docs/

  @proof:service:repo-files @venue:gate
  Scenario: No lane file and no lane claim (P-224 (1))
    Given this stage's pull request, read with gh, with origin/main and the PR head fetched
    When the PR's lane-record paths and row 54.2 of its evidence record are read from git
    Then the PR changes no file under "docs/stories/harness-DSH-M1/evidence/runs/"
    And the row names the PR block "No-lane proof (P-224)" and Stage 7.2's records
    And the row leaves no test to a WSL lane of a final evidence commit
