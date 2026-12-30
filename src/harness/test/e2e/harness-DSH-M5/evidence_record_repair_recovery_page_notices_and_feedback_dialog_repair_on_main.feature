@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-page-notices-and-feedback-dialog-repair-on-main @setup-inline
Feature: Page Notices and Feedback Dialog Repair on Main (Stage 22.16, P-266, P-267, P-270, P-271)
  Stage 22.16 adds the reload prompt and the sign-in notice, makes the feedback dialog fit its window, makes the prompt
  helper wait for the composer, and moves the browser lane's long tests to a package of their own.
  The PR is merged. X is its head and also its proof commit C: a review fix changed src/harness after the first C, so the
  whole proof was made again on X, and the block names X. The second scenario checks both against the live PR.
  The last scenario runs at R270 instead, the squash commit of Stage 22.19, which repairs a race of that test on main (P-270).
  The three scenarios that need no browser come first, so that no slow browser run can take their time.
  A missing host, browser or gh fails, it never skips.

  Scenario: The Windows browser lane ends well inside its package limit with no test lost
    Given the browser lane run on C that the PR's block names, with the lane.json of its Windows and its Linux job
    And B, the merge base of the PR head with origin/main, which the block names
    When the TestLane tests of "./internal/testkit/web/..." are listed at B and at C, and "git diff --name-only B C" runs
    Then each file has a package pass event for "web" and for every package below it that has a TestLane test at C, no fail event and no "test timed out"
    And each of these events of the Windows file has an Elapsed of at most 480
    And every TestLane test of B is listed at C exactly once and passed in both files
    And both files have a pass event for TestLaneS48OfficePreview "without_LibreOffice" and "with_LibreOffice"
    And the tests listed below "web" are the five that P-267 (2) gives "lanelong"
    And the block closes each of the three further moves as not needed, with the id of that run
    And the diff does not hold ".github/workflows/harness-browser-lane.yml"

  Scenario: The proof is quoted on the pushed commit
    Given this stage's PR, read live, whose head is X, with origin/main fetched
    And its Page repairs (P-266) block, which names C and the browser lane run on it
    When "git merge-base --is-ancestor <C> <X>" runs
    And "git log --first-parent --no-merges --format=%H <C>..<X> -- src/harness" runs
    And the browser lane run is read with "gh run view"
    Then C is an ancestor of X
    And every commit after C under src/harness is an e2e commit of this stage: it changes there only the suite's own files, the README.md beside them, go.mod and go.sum
    And the run on C has C as its head, and both of its jobs concluded success
    And the block quotes exit code 0 for the reload test on Windows and in WSL, the latter with its DSH_BROWSER path
    And it quotes exit code 0 for the prompt test, with 200 sessions, 400 turns and 0 failed turns
    And it quotes exit code 0 for the repaired dialog run
    And it quotes each package's seconds in both browser jobs, as the lane.json files have them
    And it quotes exit code 1 for the baseline of TestLaneOpenInAndCreatePlugin, with "waited 1m0s for the operator's application in the panel"
    And it quotes exit code 1 for the dialog's baseline, with the printed box and "feedback dialog: Send is not reachable by mouse"
    And the baseline's worktree differs from C only in "style.css", by the nine lines the repair adds to B's, and one line of "assets.go", and its manifest test exits 0
    And the Lane click repair (P-270) block of Stage 22.19's merged PR quotes, for that stage's own proof commit, exit code 0 with 20 "--- PASS" and no "--- FAIL" for TestLaneOpenInAndCreatePlugin
    And "git diff --name-only" of that commit and R270 prints nothing for "lane_open_in_test.go"

  Scenario: The merged sign-in change has an independent review
    Given this stage's merged PR with its head X and its squash commit R266, and the three sign-in files of P-271 (3)
    When the PR's reviews and its conversation comments are read
    And "git diff --name-only <X> <R266>" runs for the three files
    Then the newest review or comment that starts with "P-271 review of " and R266's full hash says that it is an independent reviewer agent's
    And it has exactly one line "P-271 item (k): pass" for each k of 1 to 4, each followed by a path and line or a test name that R266 has
    And it is a review with the state COMMENTED of X, or a comment that was never edited and whose second line names X and GitHub's refusal of the review
    And no review or comment with that first line holds a "fail" line
    And the diff prints nothing
    And the same check refuses that text with one item removed, with one "pass" changed to "fail", with another commit in its first line and, for a comment, with another hash in its second line

  Scenario: A page of the old release offers a reload and never reloads itself
    Given a clean checkout of this stage's PR head X on the Windows lane host and one in its WSL distribution
    When TestReloadPromptAfterAnotherRelease runs in Chrome on both, in WSL with DSH_BROWSER set to P-237 (2)'s wrapper
    Then on both "another release" passes, and it took at least 30 s
    And that case sets a mark on the page, serves "r2" at the address of "r1", and finds the page live with "#release-notice" shown
    And it finds the mark still set after 30 s, and after a click on "#release-reload" the mark gone and "#ui-state[data-release]" at "r2"

  Scenario: The same release shows no prompt
    Given a clean checkout of this stage's PR head X on the Windows lane host and one in its WSL distribution
    When TestReloadPromptAfterAnotherRelease runs in Chrome on both, in WSL with DSH_BROWSER set to P-237 (2)'s wrapper
    Then on both "same release", "page release unknown" and "host release unknown" pass
    And each of them waits for a redrawn notices region and then finds "#release-notice" hidden

  Scenario: Open pages show a new browser's sign-in until it is dismissed
    Given a clean checkout of this stage's PR head X on the Windows lane host
    When TestLaneSignInNotice runs there in Chrome
    Then it passes once, with no failure and no skip
    And it finds one notice with its time and the "sign out everything" action in each open tab of the first profile, and none on the second profile's page
    And it finds no launch token, peer id or browser label in the notice
    And it finds the notice after a reconnect, and gone only from the tab where it is dismissed
    And it finds one post to "/auth/revoke-all" with the page's form token, after which both profiles are answered 401

  Scenario: The feedback dialog fits its window and its Send button can be clicked
    Given a clean checkout of this stage's PR head X on the Windows lane host
    When TestLaneFeedbackDialogFitsItsWindow runs there in Chrome
    Then it passes once, with no failure and no skip
    And it prints a window of 758 by 426 px and a dialog box inside it on all four sides
    And it prints a scroll height greater than the client height
    And it prints an element at Send's centre, which the test finds to be the button or inside it
    And it clicks Send with the mouse and finds exactly one upload authorised

  Scenario: Every prompt reaches the model
    Given a clean checkout of the PR's proof commit C on the Windows lane host
    When TestEveryPromptReachesTheModel runs there with DSH_SCENARIO_PROMPT_SESSIONS=200
    And "git grep -n composer-send" reads the scenarios package at C
    Then the run exits 0 and prints "prompts: 200 sessions, 400 turns, 0 failed turns"
    And the test fails a turn that has no model request within 20 s of its click
    And every click on "#composer-send" comes after a tcComposerReady wait of its own in the same function

  Scenario: Opening an application and creating a plugin survive a redraw of the page
    Given a clean checkout of R270, the squash commit of Stage 22.19's merged PR on origin/main, on the Windows lane host
    When TestLaneOpenInAndCreatePlugin runs there 20 times in one process with DSH_TEST_RECONNECT_SCALE=0.05
    Then the run exits 0 with 20 "--- PASS" lines and no "--- FAIL"
    And the test opens the session panel in one evaluated expression both times, never by a click on a toggle it found before
    And the test cuts the page's streams before each of its three waits inside the session panel and the row menu
    And it looks for the application's button in the panel, the row menu and the file browser
    And it presses "Create your plugin" only while that is the element at its own centre, and waits for the new session, its draft and the creator preset
