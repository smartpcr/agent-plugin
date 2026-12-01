@story-harness:DSH-M4 @phase-core-session-and-context-parity @stage-search-listing-export-and-retention @setup-inline
Feature: Search, listing, export and retention (Stage 2.3)
  The session store indexes committed messages for full-text search with the
  stock FTS5 module, the list_session tool pages only the caller's sessions,
  transcripts and archives are byte-stable, and retention removes only the
  blobs nothing references.

  # proof: service:sqlite-embedded (modernc SQLite, FTS5 compiled in, temp home)
  Scenario: FTS5 search finds CJK and Latin text in a second process
    Given a temp home where process A appends events containing "我们需要一个回滚计划来处理失败的部署" and "Here is the rollback plan for the deploy."
    When process B opens the same home and searches "回滚计划" and "rollback plan" in ranked and literal mode
    Then process B finds "回滚计划" at event 0 of session "s1" in ranked and literal mode
    And process B finds "rollback plan" at event 1 of session "s1" in ranked and literal mode
    And process B saw event_fts declared as "CREATE VIRTUAL TABLE event_fts USING fts5" with no extension loaded

  # proof: golden (committed transcript goldens of internal/session/transcript)
  Scenario: Export bytes stable
    Given a recorded session with a tool call, a quoted message and an uncommitted draft
    When WriteArchive and WriteTranscript run over it
    Then the archive bytes equal the committed golden "transcript/archive"
    And the transcript bytes equal the committed golden "transcript/transcript"
    And neither output holds the uncommitted draft

  # proof: service:sqlite-embedded (modernc SQLite plus a temp blob directory)
  Scenario: Retention keeps referenced blobs only
    Given a temp home with one blob referenced by an attachment, one by a fork parent and one unreferenced past expiry
    When retention runs
    Then only the unreferenced blob file and row are removed
    And the store reopens consistent and still references the other two blobs

  # proof: in-process
  Scenario: Listing is bounded and scoped
    Given an in-memory query fake holding 300 sessions for principals A and B
    When list_session runs for principal A with page size 50
    Then it returns 50 of A's sessions and a cursor
    And none of the returned sessions belong to B
