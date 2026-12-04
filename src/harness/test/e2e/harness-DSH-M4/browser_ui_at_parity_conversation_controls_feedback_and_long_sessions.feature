@story-harness:DSH-M4 @phase-browser-ui-at-parity @stage-conversation-controls-feedback-and-long-sessions @setup-inline
Feature: Conversation controls, feedback and long sessions (Stage 8.4, DH-S-42, TC-29, TC-30)
  Sent user text is drawn by ui/usertext through the transcript: mentions as the
  composer's chips, credentials masked. Model output with remote images draws
  no <img> until the person clicks a slot's load button; the host then fetches
  the address once and answers with an image on its own origin. In a real
  headless Chromium (DSH_BROWSER, else the machine's Chrome; the preflight
  fails, never skips) the built dsh web shows a recorded plan-mode session's
  plan review live, and approving it ends plan mode.

  # [proof: golden; deps: committed transcript golden testdata/ui/usertext.golden]
  Scenario: Sent text masks credentials
    Given a session whose user message reads "compare @src/main.go with [the plan](dsh-session:s2), key <api-key>, password hunter2, see [notes.txt](dsh-attachment:file:abc) **not bold** <b>"
    And "<api-key>" is the API-key-shaped string "sk-proj-" followed by "Ab3x" 8 times
    And the secret store has released the value "hunter2"
    When the transcript renders the session in "en"
    Then the user node's HTML equals "testdata/ui/usertext.golden"
    And the drawn page contains neither the API key nor "hunter2"
    And the key is drawn as one masked span of format "openai"
    And the mentions "@src/main.go", "the plan" and "notes.txt" are drawn as composer chips
    And no language draws a credential or the held-open notice

  # [proof: golden; deps: committed card HTML golden testdata/ui/remoteimage.golden]
  Scenario: Remote image waits for a click
    Given a session whose model output reads "See ![chart](https://img.example/c.png \"Chart\"), ![logo](http://img.example/l.svg) and ![gone](https://img.example/404.png).\n\n```\n![code](https://img.example/code.png)\n```"
    And a fetcher that answers "https://img.example/c.png" with a PNG
    When the transcript renders the session in "en"
    Then the transcript HTML equals "testdata/ui/remoteimage.golden"
    And no img element is drawn and no remote address is a src
    And the page offers 3 load buttons, none for the image inside code
    And nothing was fetched before a click
    When the load button of image 1 is clicked
    Then the slot answers with one img whose src is on the host's own origin
    And only "https://img.example/c.png" was fetched, once
    And the host serves the fetched PNG at that src

  # [proof: service:chromium; deps: hosted Chrome via DSH_BROWSER, browser.Preflight]
  Scenario: Live stream and plan review in Chromium
    Given Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight
    And the built dsh web replays a plan-mode session whose model calls exit_plan_mode with "# Plan\n\nDraw the docks." then answers "Plan approved; starting on the docks."
    When the owner enters plan mode from the docks, sends "Plan the docks." and approves the plan review
    Then plan mode was off before and on after the toggle
    And the plan review card offered approve, request changes and dismiss and showed "Draw the docks."
    And after the approval plan mode is off on the live docks
    And the review card is no longer open
    And the answer "Plan approved; starting on the docks." arrived on the live tail without a reload
    And the turn ended
    And the run tripped no tripwire
