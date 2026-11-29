@story-harness:DSH-M3 @phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product @stage-tool-cards-with-honest-states @setup-compose
Feature: Tool cards with honest states (C80, ui.toolcard)
  A tool card folds the journal's evidence about one call and draws one of nine
  states. No state is drawn that the journal has not recorded, and a call the
  host died under reads outcome-unknown after a restart, with nothing to cancel.

  Scenario: Every state pinned
    Given a tool card in each of the nine states, folded from its journal history
    When each card is rendered in "en" and "zh"
    Then each rendering equals its committed golden under "internal/ui/toolcard/testdata"
    And 18 goldens were compared

  Scenario: No state without a journal record
    Given the journal of call "c1" records its tool/call and an approval/asked with no approval answer
    When the fold runs through the "tool" node definition
    Then the card reads "waiting-approval", never "running"
    And the drawn card's state attribute is "waiting-approval" and its badge is not the "running" label
    When the same evidence is folded again
    Then the card still reads "waiting-approval"

  Scenario: Restart shows outcome unknown
    Given a stored session "tc-restart" in a temp home whose last tool entry "c1" was "running" when its process was killed
    When the built "dsh web --port 0 --no-open" is restarted on the same home and the session page is fetched by the owner signed in through its launch link
    Then the page answers 200
    And the card for "c1" reads "outcome-unknown"
    And the page offers no cancel action
