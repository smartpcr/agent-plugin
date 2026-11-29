@story-harness:DSH-M3 @phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product @stage-live-tail-streaming @setup-compose
Feature: Live tail streaming
  The transcript's live tail draws the in-flight model attempt from coalesced
  stream flushes, drops stale ones, settles into the journal record without
  flicker, and is rebuilt from the attempt's baseline on reconnect; no event
  carries a FrameSeq cursor (TC-12g, TC-04s).

  Background:
    Given session "s1" holds a turn start, a step start and a user message at seq 0 to 2
    And the replay model's reply of 200 frames for attempt 1 of turn 1 step 1

  Scenario: Stale flush dropped
    Given a live tail of tab "t1" at FrameSeq 7
    When flushes for Seq 6 and 7 arrive
    Then neither changes the tail
    When a flush for Seq 8 arrives
    Then it replaces the tail through Seq 8
    When the attempt settles
    Then the settling event empties the tail and the tail position is reset
    And a later flush of the settled attempt draws nothing

  Scenario: Live coalescing bounded in virtual time
    Given the host-owned web.Config.LiveMinInterval is 50 ms
    And the session live handler invoked directly with an in-memory recorder inside clock.Run
    When the replay model emits its 200 frames one every 5 ms of virtual time and clock.Advance reaches the settle at virtual t = 1000 ms and the request context is cancelled
    Then the recorded body holds at most 21 live events, the first being the connect baseline
    And each non-baseline live event falls in its own half-open 50 ms window and draws exactly the frames sent before it
    And no two non-baseline live events are less than 50 ms of virtual time apart
    And exactly one session event follows the last live event

  Scenario: Settle without flicker over loopback
    Given a real httptest server on loopback and a tab following the session
    When the replay model emits its 200 frames and the reply settles
    Then the client receives at least one live event drawing the reply
    And then exactly one session event equal to "internal/ui/transcript/testdata/settle.golden" carrying the settled message and the emptied tail
    And no live event after it

  Scenario: Reconnect rebuilds the tail
    Given a real httptest server on loopback and a tab that disconnects mid reply
    When it reconnects with Last-Event-ID "s1:2"
    Then it first receives the tail baseline of the running attempt
    And no event carries a FrameSeq cursor
