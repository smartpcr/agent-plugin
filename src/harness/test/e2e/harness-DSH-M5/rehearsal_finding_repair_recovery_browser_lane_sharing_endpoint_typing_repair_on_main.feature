@story-harness:DSH-M5 @phase-rehearsal-finding-repair-recovery @stage-browser-lane-sharing-endpoint-typing-repair-on-main @setup-inline
Feature: Browser Lane Sharing Endpoint Typing Repair on Main (Stage 23.3, P-277)
  Two browser tests typed the sharing endpoint and then pressed its Save, and a redraw of the section in between took the
  field away. Stage 23.3 sets the field and presses Save in one evaluated expression. "This stage's PR" is its merged pull
  request, X its head and M the merge base of X with origin/main; the block is the PR's "Endpoint typing repair (P-277)"
  and names B and C. A run "passes the typing" by P-277 (4): it passes, or it fails only at statements behind the wait for
  the stored endpoint. The PR is merged, so the suite holds X as a constant and checks it against the live PR. No commit
  after C changes the two files, so P-276 (5) asks for no new C, and the branch made no P-280 repair, so none of its three
  files may be in the diff. Scenario 1 runs on the Windows lane machine with its Chrome. A missing host, browser or gh
  fails, it never skips.

  Scenario: The endpoint is typed and saved while its section is redrawn
    Given the Windows lane machine with its Chrome and Go 1.27.5
    And a clean checkout of this stage's PR head
    And outside it one overlay for each of the two tests, which redraws "#settings-sharing" through "htmx.swap" every 10 ms with the markup it has at that moment, from before the typing until the press on Save has returned or 60 s have passed
    When "TestLaneFirstRunWithoutCSPViolations" and "TestLaneSettingsProvidersFromAFreshHome" run with "PROBE=forced" and "-count=10", one session for each, which is made again at most twice when a run ended in front of the typing
    Then in both sessions all 10 runs pass the typing, and each failure behind it is named
    And every run has its one line "PROBE forced <site> redraws=<n> err=<nil>" with <n> of at least 1
    And no run has a "PROBE bound" line

  Scenario: The typing repair changes two test files and weakens nothing
    Given this stage's PR head X, with origin/main fetched and M their merge base
    When "git diff --name-only <M> <X>" runs, leaving out this stage's e2e files
    And the two files are read at both
    Then the diff lists "lane_first_run_test.go" and "settings_providers_test.go" under src/harness/internal/testkit/web/ and nothing else
    And no SendKeys, typeIn or click on "sharing-model-request-endpoint" or its Save is left in the two files
    And no added line holds "t.Skip", "time.Sleep" or a new time limit
    And every waitFor, wait, t.Error, t.Errorf, t.Fatal and t.Fatalf of M is still there under the same conditions
    And each file has one new wait, whose expression calls lanePress, asks for a bound form, and sets the field and checks its value
    And lanePress asks for that before it marks the window and makes its one press

  Scenario: The typing proof is quoted on the pushed commit
    Given this stage's PR, read live with its block, and origin/main fetched
    When "git merge-base <C> origin/main" runs
    And "git merge-base --is-ancestor <C> <X>" runs
    And "git log --first-parent --no-merges --format=%H <C>..<X> -- src/harness" runs
    And "git diff <B> <C> -- src/harness/internal/testkit/web" is read
    And the hosted run that the block names is read with "gh run view"
    Then the first prints B, the second exits 0, the third lists only this stage's e2e commits, and X has the two files of C
    And the block has the time of its search for other calls and its result "none", and the diff from B to C changes no call but the two repaired ones
    And the block's sessions ran in clean checkouts of B and C, and its result lines, exit codes and tables go with the runs it quotes
    And it quotes for C at least 20 plain runs and 10 forced runs of each test that got to the typing, and each of them passes it
    And for each test its result at B is the one that all counted sessions at B give together, "shown" or, after two of them, "not shown"
    And every forced run that got to the probe has its line with at least one redraw and "err=<nil>"
    And the block's probe is the one that scenario 1 uses and redraws every 10 ms, every counted forced session was made after the last one with a redraw every 1 ms, and none of those is counted
    And the hosted run's head is C or a clean merge of main on top of it, with both jobs "success" in at most 3 attempts
