@story-harness:DSH-M5 @phase-rehearsal-finding-repair-recovery @stage-feedback-dialog-redraw-repair-on-main @setup-inline
Feature: Feedback Dialog Redraw Repair on Main
  Stage 23.6 (P-281). Each connect of a page's stream draws the page header again. An open
  feedback form outlives that with its text, its preview, its running upload and its result.

  Scenario: An open feedback form keeps its text, preview and result when the header is drawn again
    Given Chrome, and this checkout's "TestLaneFeedbackDialogSurvivesARedraw", which builds the host with session upload enabled against its own endpoint
    And an overlay outside the checkout that only logs what the form, the Send button and the endpoint do
    When the test runs once, and the page's stream is cut and connects again after the text is written, with the preview shown, while the upload is held at the endpoint, and after it has ended
    Then the test passes on a host that serves the form with "hx-preserve=true"
    And after each of the four redraws the form is open with the same text
    And the preview has the same digest and record count after its redraw
    And one mouse click on Send gives exactly one upload at the endpoint, which holds it during the third redraw
    And the result reads data-sent="true" with that digest after the last redraw

  Scenario: The proof is of the pushed code, and the test fails without the repair
    Given this stage's PR, read live with its "Feedback form redraw (P-281)" block, and origin/main fetched
    When "git merge-base <C> origin/main" runs
    And the "git log" command of the stage's third step runs on the PR head
    And each hosted run of C is read with "gh run view"
    Then the first prints B and the second prints C
    And session (a) has exactly the command of P-281 (4), exit code 0, 20 "--- PASS", no "--- FAIL" and 10 lines "feedback form served: hx-preserve=true"
    And session (b) is marked "baseline (expected to fail)", and its environment differs only in "GOFLAGS", which holds "-overlay=<absolute path>" while its command holds no "-overlay"
    And it has 3 lines "feedback form served: hx-preserve=none", a host SHA-256 that is not the one of (a), and 3 "--- FAIL" at the first check after a redraw
    And "DSH_LANE_BIN" is unset in both sessions
    And the overlay file replaces only "src/harness/internal/ui/feedbackui/session.go", by its text at B
    And the block names every hosted run of C, each with both jobs "success", in at most 3 attempts of which none failed

  Scenario: The repair is small and weakens no check of the two scenarios
    Given this stage's PR head X, with origin/main fetched and M their merge base
    When "git diff <M> <X>" is read without this stage's e2e files
    Then it changes only the form, "lane_notices_test.go", "human_feedback_payload_scenario_test.go" and two files of "internal/testkit/scenario", all under "src/harness"
    And "session.go" gains the one attribute on "#feedback-dialog" and nothing else, and no golden file holds the form
    And "view_upload_consent_scenario_test.go" is the same at both
    And "human5Submit" has no "b.Click("#feedback-open")" and presses the button only while the form is closed
    And no assertion or wait of M is removed or made longer
    And no added line holds "t.Skip" or "time.Sleep"
