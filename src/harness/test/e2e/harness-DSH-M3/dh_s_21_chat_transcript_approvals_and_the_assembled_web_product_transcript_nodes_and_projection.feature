@story-harness:DSH-M3 @phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product @stage-transcript-nodes-and-projection @setup-compose
Feature: Transcript nodes and projection (C79, ui.transcript)
  The transcript projection keeps one row per node of a session on storage.db,
  so the session page and the event stream draw the same rows, the rows survive
  a restart, and sent user text is drawn as plain escaped text (H-8).

  Scenario: Page and stream agree
    Given a recorded session "s1" with two turns on a SQLite store in a temp home
    When it is rendered as a page and replayed as "session" events through Renderer.Events into an in-memory DOM model
    Then the streamed and the paged "transcript" markup are identical
    And the "transcript" markup equals the committed golden "internal/ui/transcript/testdata/transcript.golden"
    And both "stream-cursor" elements name the last recorded seq

  Scenario: Projection persists and reopens
    Given a recorded session "s1" with two turns on a SQLite store in a temp home
    And the transcript projection on storage.db is folded over its log by Page
    When the store is closed and reopened and Page runs
    Then the projection rows for (session, node key) were on storage.db before Page ran again
    And the projection rows for (session, node key) are the same rows as before close
    And the fold position is the same as before close
    And "stream-cursor" names the last folded seq

  Scenario: User text stays plain
    Given a session "s1" on a SQLite store in a temp home with the user message "**hi** <script>x</script>"
    When its node is rendered
    Then the node contains the literal escaped text "**hi** &lt;script&gt;x&lt;/script&gt;"
    And the rendered page contains no "<strong>"
    And the rendered page contains no "<script"
