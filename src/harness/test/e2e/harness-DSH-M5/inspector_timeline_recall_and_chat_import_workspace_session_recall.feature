@story-harness:DSH-M5 @phase-inspector-timeline-recall-and-chat-import @stage-workspace-session-recall @setup-inline
Feature: Workspace session recall (harness:DSH-M5 Stage 9.4)
  x.recall.tools (C226, DH-D-XINSPECT-6) lets a model find earlier sessions of
  its own workspace. A search never returns a session of another workspace, and
  one page holds at most 100 sessions and says when more matched (M5-TC-38,
  DH-T-XINSPECT-11).

  # proof: service:sqlite-embedded; deps: temp home store
  @M5-TC-38
  Scenario: Recall limited to the workspace
    Given a temp home with sessions in workspaces A and B:
      | session | workspace | prompt                                      |
      | a-plan  | A         | the zebra rollout waits for the audit       |
      | a-done  | A         | zebra rollout finished on port 7431         |
      | a-notes | A         | tidy the release notes                      |
      | b-plan  | B         | the zebra rollout of the other team         |
      | b-code  | B         | the zebra rollout code is OCELOT-58         |
    And the home's store, closed and opened again, holds the phrase "zebra rollout" in sessions of both workspaces
    When a session in A searches a phrase present in both
    Then only A's sessions are returned
    And the sessions returned are "a-done, a-plan"
    And the answer names no session of B and quotes none of their text
    And the same search asked for B's sessions by id returns none
    And the same search by a session in B returns "b-code, b-plan"

  # proof: service:sqlite-embedded; deps: temp home store
  @M5-TC-38 @edge
  Scenario: Result cap
    Given a temp home with 150 matching sessions in workspace A
    And 5 matching sessions in workspace B
    When recall searches
    Then 100 results are returned with "truncated: true"
    And they are 100 different sessions of A
    And the next page returns the other 50 with "truncated: false"
    And a search of exactly 100 matching sessions returns 100 with "truncated: false"
