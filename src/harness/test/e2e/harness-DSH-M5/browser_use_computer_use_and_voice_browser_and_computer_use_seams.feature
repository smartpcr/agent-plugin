@story-harness:DSH-M5 @phase-browser-use-computer-use-and-voice @stage-browser-and-computer-use-seams @setup-inline
Feature: Browser and Computer Use Seams
  Stage 6.1 (DH-D-MEDIA-5, DH-D-MEDIA-6, DH-T-MEDIA-12): the browser seam with
  the in-process fake provider, the browser and computer tools on a real tool
  pipeline (tools/core) with the approval service and its session grants, and
  the browser conformance suite. Everything runs in-process; no browser, MCP
  server or network is used.

  A website grant is asked for on every origin only when the seam drives the
  user's own browser (attach mode, document-browser-computer.md §6.2); a
  launched browser asks only on a signed-in origin. So the per-origin scenario
  runs the seam attached.

  Scenario: Website grant required per origin
    Given the fake browser provider in the browser seam attached to the user's own browser
    And a session without grants
    And the approver allows the first request for the session and denies every later one
    When the model navigates to "https://a.example/"
    Then an approval is requested for the website "https://a.example"
    And the navigation is allowed once and the session holds a website grant of "https://a.example"
    When the model navigates to "https://a.example/docs"
    Then no approval is requested
    And the navigation is allowed by the website grant of "https://a.example"
    When the model navigates to "https://b.example/"
    Then an approval is requested for the website "https://b.example"
    And the navigation is rejected and the browser never loaded "https://b.example/"
    And the session holds only the website grant of "https://a.example"

  Scenario Outline: No provider says what is missing
    Given the computer seam with no provider registered
    When the model calls the computer tool "<tool>" with arguments <args>
    Then the call fails with "computer/unavailable"
    And the message names the missing provider and the "x.computermcp" entry
    And no approval is requested
    And the computer seam's status is "unavailable"

    Examples:
      | tool                  | args                                                       |
      | computer_list_apps    | {}                                                         |
      | computer_list_windows | {"app":"a1"}                                               |
      | computer_snapshot     | {"app":"a1","window":"w1"}                                 |
      | computer_screenshot   | {"app":"a1","window":"w1"}                                 |
      | computer_click        | {"app":"a1","window":"w1","ref":"e1"}                      |
      | computer_type         | {"app":"a1","window":"w1","ref":"e1","text":"hello"}       |
      | computer_key          | {"app":"a1","window":"w1","keys":"Enter"}                  |
      | computer_scroll       | {"app":"a1","window":"w1","dx":0,"dy":120}                 |

  Scenario: Fake provider passes conformance
    Given the fake browser provider serving the conformance fixture site
    When the conformance suite runs
    Then every case passes
    And the cases run include "navigate", "guard-redirect", "guard-submission", "credential-field" and "download"

  Scenario: The conformance suite fails a provider that skips the navigation guard
    Given the fake browser provider serving the conformance fixture site, skipping the navigation guard
    When the conformance suite runs
    Then exactly the cases "guard-redirect" and "guard-submission" fail
