@story-harness:DSH-M3 @phase-dh-s-19-routes-access-event-stream-and-conversation-api @stage-agent-streamframe-notice @setup-compose
Feature: Agent StreamFrame Notice
  The driver sends each model attempt to the observers as agent.StreamFrame
  notices (C65): one Start, a Chunk per text or reasoning delta and one End,
  with Seq counting the frames of one attempt from 0. Frames are observe-only:
  the settled assistant message is the log's record and no frame is journaled.

  # proof: in-process; deps: none -- in-memory replay model and fake clock
  Scenario: Frames arrive in order per attempt
    Given a replay recording with one retried attempt of three deltas each
    And an observer collecting agent.StreamFrame notices
    When the turn runs to idle on the fake clock
    Then the observer sees Start, Chunk x3, End for attempt 1 and for attempt 2
    And the frames of each attempt carry Seq 0 to 4
    And the settled message text equals attempt 2's chunks joined

  # proof: service:sqlite-embedded; deps: ephemeral store via testkit/temphome
  Scenario: Frames are never journaled
    Given a session run on a SQLite store in a temp home
    And an observer collecting agent.StreamFrame notices
    When the turn settles and the log is read back
    Then the observer saw the 5 frames of the attempt
    And no stream-frame record exists in the log
    And the assistant message is present once
