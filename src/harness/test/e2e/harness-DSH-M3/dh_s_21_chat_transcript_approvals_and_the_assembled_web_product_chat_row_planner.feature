@story-harness:DSH-M3 @phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product @stage-chat-row-planner @setup-compose
Feature: Chat row planner (C78, ui.chat)
  The planner gives each transcript node one row: its turn, whether it is
  input, process, reply or turn-level, whether it is hidden, and which process
  group it joins. It is a pure function, so the same nodes always plan to the
  same rows, answers stay visible, each turn's tool work folds into one group,
  and a node streamed in at the tail never moves an earlier row (TC-13a).

  Scenario: Planner is deterministic
    Given the recorded transcript "internal/ui/chat/testdata/transcript.jsonl" with two turns, three tool calls and one approval
    When the planner runs twice with the default preferences
    Then both results are equal
    And the plan matches the committed golden "internal/ui/chat/testdata/plan.golden" row for row
    And every answer row is visible and in no group
    And the tool rows are in one group per turn

  Scenario: Streamed insert keeps positions
    Given the recorded transcript "internal/ui/chat/testdata/transcript.jsonl" with two turns, three tool calls and one approval
    And a planned turn 3 that is still open
    When a new "tool" node is inserted at the tail and the planner runs again
    Then every earlier row keeps its Pos under every preference
    And only the new row is added under every preference
