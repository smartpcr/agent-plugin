@story-harness:DSH-M3 @phase-dh-s-19-routes-access-event-stream-and-conversation-api @stage-conversation-commands @setup-compose
Feature: Conversation commands (DH-S-19 Stage 2.7)
  host.conversation (C61, DH-D-API-5) answers the commands a carrier needs that no
  single spine service offers: Create reuses a blank session under its lease,
  Prompt admits a request id once, Continue retries after a continuable failure
  and Fork cuts a session at a completed turn. The session store is a
  modernc.org/sqlite file under a testkit/temphome home in t.TempDir() and the
  model answers from embed.FS recordings through the replay layer.

  Scenario: Concurrent duplicate prompts give one message
    Given a session on a store in t.TempDir() and replay recordings from embed.FS
    When two goroutines call Prompt with the same request id "r1"
    Then the log holds one user message
    And both receipts carry the same Seq
    And exactly one receipt reads Duplicate: true

  Scenario: Duplicate after store reopen
    Given a prompt accepted with request id "r1"
    When the store is closed and reopened and Prompt("r1") is repeated
    Then the first receipt is returned
    And no second message is appended

  Scenario: Blank session reused under lease
    Given a workspace with one blank session holding the lease
    When Create runs twice for that workspace
    Then both return the blank session's id
    And the store holds one session

  Scenario: Fork and continue
    Given a session with two completed turns
    When Fork(sid, at=last completed) and then Continue(child) run
    Then the child's log starts with the parent's events up to that seq
    And its continuation fold names the parent's preset and model
    And the child continues on the parent's model

  Scenario: Failure codes map to Problems
    Given each of the six confirmed continuation failure codes as a fake command error
      | code               | status | detail key                         |
      | llm/empty-response | 503    | conversation.failure.empty-response |
      | llm/rate-limit     | 429    | conversation.failure.rate-limit     |
      | llm/server         | 503    | conversation.failure.server         |
      | llm/timeout        | 503    | conversation.failure.timeout        |
      | llm/transport      | 503    | conversation.failure.transport      |
      | llm/stream-closed  | 503    | conversation.failure.stream-closed  |
    When the mapper runs
    Then each yields its documented status and code with an en and a zh detail key
