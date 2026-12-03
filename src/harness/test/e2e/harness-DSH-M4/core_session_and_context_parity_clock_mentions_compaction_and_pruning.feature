@story-harness:DSH-M4 @phase-core-session-and-context-parity @stage-clock-mentions-compaction-and-pruning @setup-inline
Feature: Clock, mentions, compaction and pruning
  Compaction summarises a session under window pressure without rewriting a
  stored row, the request rebuilt after it is stable, and a session mention
  never crosses a principal's visibility.

  Scenario: Compaction preserves every stored row
    Given a recorded session on a temp home SQLite store over a fake window of 8000 tokens
    And the session holds a first turn of 7600 tokens
    And the stored event rows are dumped
    When compaction runs on the next turn
    And the store is closed and reopened
    Then every pre-compaction row is present byte-identical
    And only new compaction group rows were added
    And the surface view hides the shadowed nodes
    And the full log view keeps the shadowed nodes

  Scenario: Request rebuilt after compaction is stable
    Given a recorded session on a temp home SQLite store over a fake window of 8000 tokens
    And the session holds a first turn of 7600 tokens
    When compaction runs on the next turn
    Then the request built after compaction equals the committed golden "testdata/compact/request-after.golden"

  Scenario: Summarised once under pressure
    Given a scripted session over a fake window of 8000 tokens
    And the session holds a first turn of 7600 tokens
    When two more turns run
    Then exactly one compaction model call occurred
    And the second turn proceeded on the checkpoint without another compaction

  Scenario: Mention of another principal's session refused
    Given sessions of principals "A" and "B" in a query fake
    When "A" mentions the session of "B"
    Then resolution fails with "not-visible"
    And nothing of "B"'s content enters the request
    And "A" mentioning its own session resolves into the request
