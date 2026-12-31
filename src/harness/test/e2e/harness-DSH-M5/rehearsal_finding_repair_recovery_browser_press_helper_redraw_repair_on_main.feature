@story-harness:DSH-M5 @phase-rehearsal-finding-repair-recovery @stage-browser-press-helper-redraw-repair-on-main @setup-inline
Feature: Browser Press Helper Redraw Repair on Main
  Stage 23.7 (P-282). A page can redraw an element after the browser test kit found it and before
  it is pressed. The kit then finds the element again and presses it, once, for all its callers.

  Scenario: A press whose element is redrawn after it was found presses exactly once
    Given Chrome, and this checkout's browser test kit with a page of one button and one text field
    And an overlay outside the checkout that only logs what each test found and what its page counted
    When "TestPressFindsANodeARedrawMoved" moves the container once in each press, and replaces it by a copy once in each press
    Then "Click", "MiddleClick", "RightClick" and "SendKeys" each return no error after one second try, in both cases
    And the page has counted exactly one press with that button for each click, and none elsewhere
    And the field holds the typed text exactly once

  Scenario: Another error ends the press as before
    Given Chrome, and this checkout's browser test kit with a page of one button and one text field
    And an overlay outside the checkout that only logs what each test found and what its page counted
    When "TestPressRepeatsNoOtherError" hides the button after "Click" found it, in the same run
    Then "Click" returns the DevTools error of the hidden element after one try
    And the page has counted no press

  Scenario: The proof is of the pushed code, and the test fails without the repair
    Given this stage's PR, read live with its "Browser press helper (P-282)" block, and origin/main fetched
    When the "git log" command of the stage's third step runs on the PR head
    And each hosted run of C, or of the merge of main on top of it that the block names, is read with "gh run view"
    Then the last commit is C
    And session (a) has exactly the command of P-282 (4), exit code 0, 20 "--- PASS" and no "--- FAIL" or "--- SKIP"
    And session (b) is marked "without the repair (expected to fail)", and has the command of P-282 (4) with an overlay and 3 "--- FAIL"
    And every subtest of (b) fails at its press with "Could not find node with given id (-32000)"
    And the quoted diff of the overlay applies to "browser.go" at C and only makes the condition of P-282 (2) false
    And the hosted head is C or a clean merge of main on top of it
    And the block names every hosted run of that head, each with both jobs "success", in at most 3 attempts of which none failed
    And the block says that "SendKeys" has the repair

  Scenario: The repair is one helper and changes no caller
    Given this stage's PR head X, with origin/main fetched and M their merge base
    When "git diff <M> <X>" is read without this stage's e2e files
    Then it changes only "browser.go", "browser_test.go" and "browser_chromium_test.go" of "internal/testkit/browser"
    And the second try is reached only by an error with code -32000 and message "Could not find node with given id"
    And "Click", "MiddleClick", "RightClick" and "SendKeys" press only through that helper
    And the bound is one constant of 10 seconds that the failure text names
    And no added line of "browser.go" holds "time.Sleep", ".click()" or "chromedp.Sleep"
    And no test or check of M is removed
    And no added line holds "t.Skip"
