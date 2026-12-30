@story-harness:DSH-M5 @phase-rehearsal-finding-repair-recovery @stage-terminal-reload-browser-test-repair-on-main @setup-inline
Feature: Terminal Reload Browser Test Repair on Main
  Stage 23.2 (P-274, P-276, P-280). TestLaneTerminalSurvivesReload outlives a redraw of the
  side panel at each place where it used to lose its terminal.

  A failed run says nothing about the repair when each of its failure lines is the browser's
  net::ERR_NO_BUFFER_SPACE and none is at S1 to S7. By P-274 (5) "Limits" its whole session is
  then run again, at most twice, and the last one counts. Any other failure fails the scenario.

  Scenario: The terminal test outlives one redraw at each site
    Given the Windows lane machine with its Chrome and Go 1.27.5
    And a clean checkout of this stage's PR head
    And an overlay outside it that redraws "#aside" once through "htmx.swap" at the point that P-274 (5) gives for "PROBE"
    When "TestLaneTerminalSurvivesReload" runs with "-count=5" for each of S1 to S7
    Then every session exits 0 with 5 "--- PASS" lines
    And every run has its one line "PROBE site=<name> redraws=1 error=" with nothing behind "error="

  Scenario: A redraw right after the command does not send it twice
    Given the Windows lane machine with its Chrome and Go 1.27.5
    And a clean checkout of this stage's PR head
    And an overlay outside it that redraws "#aside" once through "htmx.swap" at the point that P-274 (5) gives for "PROBE"
    When "TestLaneTerminalSurvivesReload" runs with "PROBE=SENT" and "-count=5", and types "echo lanefence" once after the output has shown
    And it runs once more and also types "echo lanemark" a second time after the redraw
    Then the session of 5 exits 0 with 5 "--- PASS" lines
    And each of its runs has "PROBE site=SENT redraws=1 error=" and "SENT outputs=1"
    And the single run prints "SENT outputs=2"

  Scenario: The repair changes one test file and weakens nothing
    Given this stage's PR head X, with origin/main fetched and M their merge base
    When "git diff --name-only <M> <X>" runs, leaving out this stage's e2e files
    And the test file is read at both
    Then the diff lists "src/harness/internal/testkit/web/lane_term_test.go" and nothing else, since the branch made no P-280 repair
    And no added line holds "t.Skip", "time.Sleep" or a new time limit, and "laneWait" is still 60 s
    And each condition that a waitFor, t.Error or t.Fatal of the test checks at M is still checked at X
    And "echo lanemark" is in one expression only, which marks the page before its one input, types nothing when marked, asks for the owner and an open socket, and reads no screen text
    And nothing else in the file sets or clears that mark

  Scenario: Sixty plain runs pass where the old test failed
    Given this stage's PR, read live with its block, and origin/main fetched
    When "git merge-base <C> origin/main" runs
    And "git merge-base --is-ancestor <C> <X>" runs
    And "git log --first-parent --no-merges --format=%H <C>..<X> -- src/harness" runs
    And the hosted run that the block names is read with "gh run view"
    Then the first prints B, the second exits 0, the third lists only this stage's e2e commits, and X has the test file of C
    And the block's table of sessions goes with the runs it quotes, and no site has more than three sessions at one commit
    And it quotes for C three plain sessions that count, with exit code 0 and 20 passes each
    And it quotes for C one session with one redraw for each of S1 to S7, with exit code 0 and 5 passes each, and the "SENT" session with "SENT outputs=1" in each run beside its control run with "SENT outputs=2"
    And it quotes for B a plain session of 40 runs with at least one failure at one of S1 to S7
    And the result at B of each of S1 to S7 is the one that its quoted runs give, "shown" with a failure at the site in a run with a valid probe line, and no run ended before the probe
    And a session at C that was replaced failed only with "net::ERR_NO_BUFFER_SPACE" and not at S1 to S7, was run again whole at most twice, and the last repeat counts
    And the block says that the cause is not known, gives the machine's readings, and lists the error under "Failures at C without an owner"
    And the block's probe is the one that the first two scenarios use
    And the hosted run's head is C or a clean merge of main on top of it, with both jobs "success" in at most 3 attempts
