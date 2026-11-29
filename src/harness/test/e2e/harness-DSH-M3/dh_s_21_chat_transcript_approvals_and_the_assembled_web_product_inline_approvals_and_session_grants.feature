@story-harness:DSH-M3 @phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product @stage-inline-approvals-and-session-grants @setup-compose
Feature: Inline approvals and session grants
  The web UI's "ui" answerer draws each pending approval with "Allow once"
  focused, lets the first answer from any tab of the owner settle it, and
  draws session grants that end with the session's incarnation (Stage 4.7).

  # [proof: in-process; deps: none -- fake registry]
  Scenario: Option set and default
    Given a pending approval for a write under "/w/a"
    When its item is built
    Then the options are "Allow once" as the default, "Allow for this session" scoped to "/w/a", and "Deny"
    And the drawn form focuses only "Allow once"

  # [proof: service:loopback-http; deps: ephemeral httptest server, in-memory registry, service:sqlite-embedded store]
  Scenario: First answer wins across tabs
    Given a loopback host over an embedded sqlite store with a live session "s1"
    And one pending approval of session "s1" drawn in two tabs of the owner
    When both tabs post POST /interactions/{iid} allowing once at the same time
    Then exactly one answer reaches Registry.Answer and the other answers 409
    And both tabs receive the settled row
    And the write is allowed once

  # [proof: service:sqlite-embedded; deps: ephemeral store via testkit/temphome plus service:loopback-http]
  Scenario: Grant ends with the incarnation
    Given a loopback host over an embedded sqlite store with a live session "s1"
    And "Allow for this session" is granted for writes under "/w/a" in session "s1"
    And GET /sessions/s1/grants lists that grant
    When the host restarts over the same store and "s1" is resumed by session.prompt
    Then GET /sessions/s1/grants lists no grant
    And the next write under "/w/a" in session "s1" asks again
