@story-harness:DSH-M3 @phase-dh-s-19-routes-access-event-stream-and-conversation-api @stage-stream-hub-tabs-and-interests @setup-compose
Feature: Stream hub tabs and interests
  The event stream hub (area A19, internal/host/stream) writes a session's journal
  once each in seq order with the latest value of each region, parks the
  longest-open stream of a plain-HTTP peer past its connection budget, never stalls
  its cursor on a renderer failure, caps a tab's interests and drops a tab its grace
  after its last stream closed, and draws only through the root UI contract.

  # DH-T-API-14, DH-T-API-15; TC-04a; proof: in-process
  Scenario: Events once and in order with slot replacement
    Given a stream hub on a fake clock with a source that owns region "#main"
    And a fake follower of session "s1" yielding seq 1 to 5
    And a renderer that replaces region "#main" twice while it draws seq 3
    When the hub writes the session stream to an in-memory writer
    Then the writer receives the session ids "s1:1,s1:2,s1:3,s1:4,s1:5" once each in order
    And region "#main" is written once, after "s1:3" and before "s1:4"
    And only the last replacement of region "#main" was rendered

  # DH-T-API-16; TC-04a; proof: in-process
  Scenario: Fifth stream parks the oldest
    Given a stream hub on a fake clock
    And plain-HTTP peer "p1" has 4 open session streams and an attention stream
    When a fifth session stream of peer "p1" connects
    Then the longest-open session stream receives a "park" event last and closes as parked
    And its tab is marked parked
    And the attention stream stays open
    And 4 session streams of peer "p1" remain open

  # DH-T-API-17; TC-04a; proof: in-process
  Scenario: Renderer failure never stalls the cursor
    Given a stream hub on a fake clock
    And a renderer that fails while it draws seq 2
    And a fake follower of session "s1" yielding seq 1 to 3
    When the hub writes the session stream to an in-memory writer
    Then the writer receives the session ids "s1:1,s1:2,s1:3" once each in order
    And event "s1:2" is the hub's fallback placeholder for seq 2
    And event "s1:3" is drawn by the renderer
    And the stream's cursor is 3

  # DH-T-API-18, DH-T-API-19; TC-04a; proof: in-process
  Scenario: Interest cap and tab grace
    Given a stream hub on a fake clock
    And a tab watching 128 interests
    When a 129th interest is watched
    Then the watch is refused with the interest cap
    And the tab still holds 128 interests
    When a stream of the tab opens and closes
    And the clock advances 2m
    Then the tab is still known
    When the clock advances 1s
    Then the tab has been dropped
    And the tab's next stream is written "reset" first

  # TC-10s; proof: service:go-toolchain
  Scenario: Stream imports only the root UI contract
    Given the harness module tree
    When archtest rule 6 runs over the tree
    Then internal/host/stream imports internal/ui
    And internal/host/stream depends on no internal/ui feature package
    And rule 6 reports no violation
    When archtest rule 6 runs over a seeded fixture where internal/host/stream imports internal/ui/shell
    Then rule 6 reports exactly the internal/ui/shell edge
