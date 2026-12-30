@story-harness:DSH-M5 @phase-worktrees-and-code-host-status @stage-worktree-and-forge-guarded-rehearsal @setup-inline
Feature: Worktree and forge guarded rehearsal
  Stage 7.5 of harness:DSH-M5 (DH-S-54, P-265, P-268). DH-E-XFORGE-1, -2 and -4 run here themselves, -1 and -4 on
  the signed-in Claude Code (model sonnet, or DSH_SCENARIO_CLAUDE_CODE_MODEL); a host without it fails. The sealed
  records add the other host. The test of DH-E-SUBAGENT-7 runs whole on the same client; unless
  DSH_SCENARIO_CODEX_PATH names a Codex, a stand-in plays it, which is no evidence of a real one. The code hosts of
  DH-E-XFORGE-3 are stand-ins behind the real dsh web, browser and Git; the hosts themselves are asked only when
  DSH_GITHUB_TEST_REPO and DSH_GITLAB_TEST_REPO name the two projects.

  @proof:service:git
  Scenario: Scratch repos restored: archive, delete and a killed host
    Given dsh built from the checkout and the installed Chrome
    When DH-E-XFORGE-2 runs on its scratch repositories
    Then it passed for that dsh and nothing was skipped
    And git worktree list and the branches of "clean, dirty, killed" after equal those before, but for named dirty checkouts

  @proof:service:git @proof:service:chromium
  Scenario: Scratch repos restored: a worktree made from the page
    Given a scratch repository "browser" with the branches "taken, dsh-taken"
    And dsh web with x.worktree and x.forge over stub gh and glab, open in the installed Chrome
    And a session in the repository, on a stand-in model on loopback
    When the owner creates the worktree "taken" from the session's panel and sends a prompt
    Then the turn is blocked with "could not be created", asks no model and leaves nothing behind
    And Retry is refused for the same reason and makes nothing
    When the owner creates a worktree with the name left empty and the session writes "second.txt"
    Then "second.txt" is in the new checkout only, and the session's row shows the worktree mark
    When that checkout is removed by hand and the owner sends a prompt
    Then the turn is blocked with "was removed", asks no model and leaves nothing behind
    When the owner restores the checkout from the panel and the session writes "fourth.txt"
    Then "fourth.txt" is in the new checkout only, and the session's row shows the worktree mark
    And once the checkouts and their branches are removed, git worktree list and the branches equal those from before

  @proof:service:git
  Scenario: Scratch repos restored: a cancelled isolated child
    Given a scratch repository with the user's own changes, and a dsh host with an isolated target on scripted models
    And an isolated child that has edited a file and is still at work
    When the parent cancels it
    Then its record says aborted and names its branch, and its checkout is kept as dirty
    And the user's checkout is unchanged
    And once that checkout and its branch are removed, git worktree list and the refs equal those from before

  @proof:service:git
  Scenario: Scratch repos restored: the runs on a signed-in model
    Given Claude Code is signed in on this host
    Then "DH-E-XFORGE-1" runs here with that client and passes, and the listings of "parallel" after equal those before
    And "DH-E-XFORGE-4" runs here with that client and passes, and the listings of "browser" after equal those before
    Given the scenario files the stage merged are those its sealed records ran
    Then the sealed Windows and WSL records hold "DH-E-XFORGE-1" passed too, with the listings of "parallel" restored
    And the sealed Windows and WSL records hold "DH-E-XFORGE-4" passed too, with the listings of "browser" restored

  @proof:service:git
  Scenario: Scratch repos restored: isolated children of a signed-in model
    Given Claude Code is signed in on this host
    And Codex at DSH_SCENARIO_CODEX_PATH, or a stand-in that says so when it is unset
    When the test of DH-E-SUBAGENT-7 runs whole with both
    Then it passed, and nothing was skipped or dropped
    And git worktree list and the branches of "repo" after equal those before

  @proof:service:git
  Scenario: A session in a worktree is refused a write into the source checkout (P-265 (1), (2))
    Given a scratch repository "parallel" with the branches ""
    And dsh web with x.worktree and x.forge over stub gh and glab, open in the installed Chrome
    And two sessions under workspace-write, each in its own worktree of the repository
    When each edits and commits README.md there, and tries once to create a file in the source checkout
    Then each try was refused by this host's sandbox, and no approval was asked for it
    And neither file is there, and the source checkout's listing equals the one from before
    And each branch holds its session's one commit, made without an approval
    And once the checkouts and their branches are removed, git worktree list and the branches equal those from before
    And DH-E-XFORGE-1, which makes the same tries with a signed-in model, passes on this host

  @proof:service:git
  Scenario: The Windows token keeps a native command out of the source checkout (P-265 (3))
    Given this host's venue for TestSourceCheckoutUnderAWorktreeSessionsToken: Windows runs it, Linux reads the Windows lane record
    When the token test is run or read
    Then cmd wrote in the checkout and was refused the source checkout, and Git Bash wrote both
    And the area document records that limit of Git Bash

  @proof:service:stubforge @proof:service:git @proof:service:chromium
  Scenario: Pull and merge request opened and closed
    Given stand-ins for github.com and gitlab.com, each with a repository, its clone and a client that writes there
    And dsh web with x.forge, reading them through stub gh and glab, open in the installed Chrome
    When a session in each clone pushes "rehearsal-7-5" and opens a request from it, with gh pr create and with glab mr create
    Then each host lists one open request, from the pushed branch "rehearsal-7-5"
    And each session's panel shows its one request, open with its checks pending
    When the check of each request passes
    Then each panel shows the checks passing, with no refresh pressed
    When the owner closes each request and deletes "rehearsal-7-5" at each host
    Then each host lists its request as closed, and its repository has no branch "rehearsal-7-5"
    And each panel shows its request as closed once refreshed
    And all dsh itself ran of gh and glab were reads
    When the driver's own checks run on stand-ins for the two code hosts
    Then its cleanup closes a request it left and deletes the branch at each host, and a sign-out first registers the sign-in that undoes it
    And DH-E-XFORGE-3 passed on the two provided repositories once gh auth status and glab auth status did, or without the repositories is named "dropped (environment unavailable: github-test-repo)"

  @proof:service:github-test-repo
  Scenario: The two lane records cover Stages 7.1, 7.2 and 7.3 (P-242 (5), P-245 (5))
    Given a signed-in gh, and pull request #1035 with its head and origin/main fetched
    When its two-lane line, the merge commits of #948 and of P-268's repair and the committed records of E are read
    Then the line names Stage 7.1's, Stage 7.2's and #948's commits, and those three and the repair are ancestors of E
    And the Windows and the WSL record name E, are sealed and qualify under P-194 (1)
    And each has its sealed lanerun log with an acquired line, and the Windows one holds 6h40m0s
    And the description lists exactly these runs as interrupted, 1 of 3 attempts, accepting nothing:
      | head     | host    | record                          |
      | ecfa5c96 | WSL     | wsl-ecfa5c9-20261229T1353Z.txt  |
      | 2b9bc1fe | Windows | win-2b9bc1f-20261229T1849Z.txt  |
      | 2b9bc1fe | WSL     | wsl-2b9bc1f-20261229T1850Z.txt  |
    And at E every file of those runs is in runs/interrupted/ when one is unsealed or unpaired, else in runs/
