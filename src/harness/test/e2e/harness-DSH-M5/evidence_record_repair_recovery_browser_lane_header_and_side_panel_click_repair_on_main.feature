@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-browser-lane-header-and-side-panel-click-repair-on-main @setup-inline
Feature: Browser Lane Header and Side Panel Click Repair on Main (Stage 22.20, P-272, P-274)
  Stage 22.20 makes six clicks of the browser tests one evaluated expression each, which finds the control, checks it and
  presses it once, so that no redraw of the page can part them. "This stage's PR" is its merged pull request, X its head
  and M the merge base of X with origin/main; the block is the PR's "Lane click repair (P-272)" and names B and C. A run
  "passes the click" by P-274 (1): it passes, or it fails only at statements behind the test's last repaired click and the
  wait after it. A run that ended in front of a click says nothing about it, so its session is run again by P-272 (4) (ii)
  and the last one counts; a failure at a click is final. The PR is merged, so the suite holds X as a constant and
  checks it against the live PR, read as P-87 (3) (a) to (d) says. Scenario 1 runs on the Windows lane machine with its Chrome. A missing host, browser or gh fails, it
  never skips.

  Scenario: Each repaired click lands while its region is being redrawn
    Given the Windows lane machine with its Chrome and Go 1.27.5
    And this stage's PR, read live, whose block lists the six clicks of P-272
    And a clean checkout of this stage's PR head
    And outside it one overlay for each of those clicks, which redraws the click's region through "htmx.swap" from before the click until its wait has returned
    When the test of each click runs with "PROBE=forced" and "-count=10", one session for each click, which is run again at most twice when a run ended in front of a click with no failure at one
    Then in every session all 10 runs pass the click with no failure outside the test's own statements, and each failure behind it is named with its statement and owner
    And every run has its one line "PROBE forced <site> redraws=<n> err=<nil>" with <n> of at least 1

  Scenario: Every click with a recorded failure is repaired and no other file changes
    Given this stage's PR, read live, whose block lists the six clicks of P-272
    When "git diff --name-only <M> <X>" runs, leaving out this stage's e2e files
    And the five files of P-272 (2) are read at X
    And the log of each hosted run that the block names for a click is read
    Then the diff lists exactly those five files and the files of the clicks that the block adds, at most three, all under src/harness/internal/testkit/web/
    And no Click on "#side-toggle", on "#aside form.side-new button" or on the preset's "-use" button is left in the five files
    And each of those logs has a line with "with given id" for that click's test

  Scenario: The repair weakens no check and presses once
    Given this stage's PR head X, with origin/main fetched and M their merge base
    When the files that "git diff --name-only <M> <X>" lists, leaving out this stage's e2e files, are read at both
    Then no added line holds "t.Skip", "time.Sleep" or a new time limit
    And "laneWait" is 60 s at both
    And every t.Error, t.Errorf, t.Fatal and t.Fatalf of M is still there under the same conditions, save those that only report the error of a replaced Click or of the replaced choice of the preset
    And every r.waitFor call of M is still there
    And each new expression checks the control's height and what covers its centre, marks the window, and only then makes its one "click()"
    And it is true without a press when the mark or the result of P-272 (3) is there

  Scenario: The proof is quoted on the pushed commit and its baselines fail
    Given this stage's PR, read live, whose block lists the six clicks of P-272
    When "git merge-base --is-ancestor <C> <X>" runs
    And "git log --first-parent --no-merges --format=%H <C>..<X> -- src/harness" runs
    And the hosted run that the block names is read with "gh run view"
    Then C is X or an ancestor of it, and the log lists only this stage's e2e commits
    And the block's sessions ran in clean checkouts of B and C, with the probe that scenario 1 uses
    And the sessions that count are one plain one at C for each of the five tests, and a forced one at B and at C for each click
    And it quotes for C 20 of 20 plain runs and 10 of 10 forced runs that pass the click
    And it quotes for B at least one failure at the click in each forced session
    And every forced run has its "PROBE forced" line with a redraw and "err=<nil>", save a run at B that is marked "ended before the probe" and failed in front of the probe
    And its table gives the results of the sessions it quotes
    And every failure line at C is listed with its statement at C and its owner, and the ones without an owner have their own list
    And the eight sessions of "proof-2.log" and "proof-3.log" are extra without a failure at a repaired click, the control and each earlier trial that the block names are no part of the proof, and no session was run again
    And the hosted run's head is C, with both jobs "success" in at most 3 attempts
