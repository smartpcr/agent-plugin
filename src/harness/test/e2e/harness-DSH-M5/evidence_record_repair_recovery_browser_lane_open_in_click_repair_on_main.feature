@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-browser-lane-open-in-click-repair-on-main @setup-inline
Feature: Browser Lane Open In Click Repair on Main (Stage 22.19, P-270)
  Stage 22.19 makes both openings of the session panel in TestLaneOpenInAndCreatePlugin, and each audited click that its
  audit calls affected, one wait that no redraw of the page can part. "This stage's PR" is its merged pull request, X its
  head and M the merge base of X with origin/main; the block is the PR's "Lane click repair (P-270)" and names B and C.
  The PR is merged, so the suite holds X as a constant and scenarios 2 and 4 check it against the live PR, read as
  P-87 (3) (a) to (d) says. Scenario 1 runs on the Windows lane machine with its Chrome. A missing host, browser or gh
  fails, it never skips.

  Scenario: The session panel opens while the header is being redrawn
    Given the Windows lane machine with its Chrome and Go 1.27.5
    And a clean checkout of this stage's PR head
    And outside it one overlay for each of the two openings and for the affected board click, which redraws "#shell-header" through "htmx.swap" from before that opening or press until it has returned
    When the test of each overlay runs with "PROBE=forced" and "-count=10"
    Then each session exits 0 with 10 "--- PASS" lines, no "--- FAIL" and no "Could not find node with given id"
    And every run has its one line "PROBE forced <site> redraws=<n> err=<nil>" with <n> of at least 1

  Scenario: All three other clicks have a finding and only affected ones change
    Given this stage's PR, read live, whose head X is the one the other scenarios use, with origin/main fetched
    And its Lane click repair (P-270) block, which names B and C
    When the block's audit part is read
    And "git diff --name-only <M> <X>" runs, leaving out this stage's e2e files
    Then the audit ran at B, whose src/harness is the tree of M
    And it has one finding each for lane_forge_panel_test.go:103, lane_plan_test.go:55 and lane_work_test.go:311, with 20 plain runs and their 20 lines "PROBE pending <site> replaced_ms=<n> err=<nil>"
    And each finding gives the redraws and the wait before the click by file and line, and those lines are there at B
    And each verdict is the one that P-270 (3)'s rule gives for those values, and the board's is "affected"
    And the affected clicks are the ones scenario 1 forces, and the diff lists lane_open_in_test.go and exactly their files

  Scenario: The repair weakens no check
    Given this stage's PR head X, with origin/main fetched and M their merge base
    When the files that "git diff --name-only <M> <X>" lists, leaving out this stage's e2e files, are read at both
    Then no added line holds "t.Skip", "time.Sleep" or a new time limit
    And "laneWait" is 60 s at both
    And every t.Error, t.Errorf, t.Fatal and t.Fatalf of M is still there under the same conditions, save the three that only report the error of a replaced Click
    And every r.waitFor, r.redraw, r.keep and r.kept call of M is still there
    And no r.b.Click of an affected control or of "#session-panel-toggle" is left where the repair replaced one

  Scenario: The proof is quoted on the pushed commit and its baselines fail
    Given this stage's PR, read live, whose head X is the one the other scenarios use, with origin/main fetched
    And its Lane click repair (P-270) block, which names B and C
    When "git merge-base --is-ancestor <C> <X>" runs
    And "git log --first-parent --no-merges --format=%H <C>..<X> -- src/harness" runs
    And the hosted run that the block names is read with "gh run view"
    Then C is X or an ancestor of it, and the log lists only this stage's e2e commits
    And the block's sessions ran in clean checkouts of B and C, with the probe that scenario 1 uses
    And it quotes for C exit code 0 with 20 passes and no failure for TestLaneOpenInAndCreatePlugin and for the test of each affected click
    And it quotes for C exit code 0 with 10 passes for each forced session, and a "PROBE forced" line with a redraw and "err=<nil>" for every run
    And it quotes for B, for each forced session, such a line for every run and at least one failure at that click
    And its table gives the same eight results
    And the hosted run's head is C, with both jobs "success" in at most 3 attempts
