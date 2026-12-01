@story-harness:DSH-M4 @phase-core-session-and-context-parity @stage-message-projections-fork-and-log-only-hand-off @setup-inline
Feature: Message projections, fork and log-only hand-off
  A fork copies its parent's prefix without touching the parent, a log-only
  change queued by another process is applied exactly once even when the
  holder dies mid-apply, and a message projection is a pure, versioned
  function of the log.

  # proof: service:sqlite-embedded (modernc SQLite on a temp home)
  Scenario: Fork keeps the parent prefix byte-identical
    Given a temp home whose SQLite session database is opened in-process
    And a recorded 40-event session "parent" closed on that home
    When "parent" is forked at its event 17 into "child"
    And the child appends a turn of its own and is closed
    Then the child's first 17 stored events equal the parent's byte for byte
    And the child header names parent "parent" and event 17
    And the child's own events start with the fork end seed and close the open turn 3 as forked
    When the session database is closed and reopened
    Then the parent's 40 rows are unchanged
    And the stored child header still names parent "parent" and event 17

  # proof: service:dsh-process (testhook dsh build, two processes on one temp home)
  Scenario: Log-only change applied exactly once across processes
    Given a testhook build of dsh and a fresh shared temp home
    And dsh process A holds session "S" on that home
    When dsh process B records three log-only changes r1, r2 and r3 on session "S"
    Then process B reports r1, r2 and r3 queued in submission order
    When process A is killed in the middle of applying a change
    Then request "r3" is still pending after the kill
    When process A is restarted on the same home and drains the pending requests
    Then the log of session "S" contains changes 1, 2 and 3 exactly once each in submission order
    And the request table of session "S" shows three applied rows r1, r2 and r3 each pointing at its change

  # proof: golden (committed projection goldens)
  Scenario: Projection is pure and versioned
    Given the fixed projection event list stored behind a write-counting store fake
    When projection "messages" version 1 runs twice and version 2 runs once
    Then both version 1 outputs equal the committed golden "testdata/views/projection-v1.golden"
    And the version 2 output equals the committed golden "testdata/views/projection-v2.golden"
    And the version 2 output elides the 2 images before the last prompt and keeps "att_0003"
    And no projection run wrote to the store fake
    And an unknown projection version is refused
