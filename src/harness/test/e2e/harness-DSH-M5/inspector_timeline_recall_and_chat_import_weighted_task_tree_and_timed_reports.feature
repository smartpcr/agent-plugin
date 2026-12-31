@story-harness:DSH-M5 @phase-inspector-timeline-recall-and-chat-import @stage-weighted-task-tree-and-timed-reports @setup-inline
Feature: Weighted task tree and timed reports (harness:DSH-M5 Stage 9.3)
  x.timeline.tree (C225, DH-D-XINSPECT-4) keeps a session's weighted task tree in
  its log. x.timeline.reports (DH-D-XINSPECT-5, DH-ADR-XINSPECT-5) sends one
  model call per interval of work, off by default, and only what the log already
  holds (M5-TC-39, DH-T-XINSPECT-8, -9 and -10).

  # proof: service:sqlite-embedded; deps: modernc SQLite on a test-created temp home
  @M5-TC-39
  Scenario: Export then import is lossless across sessions
    Given a temp home with session S1 holding a three-level weighted tree:
      | id     | parent | title                  | weight | status  | priority | note              |
      | build  |        | Build it               | 3      | active  |          |                   |
      | api    | build  | The API                | 2      | done    |          | port < 7000 & up  |
      | ui     | build  | The UI                 | 3      | active  | top      |                   |
      | forms  | ui     | Forms "one" and <two>  | 1      | done    |          |                   |
      | charts | ui     | Größen und 図表        | 3      | paused  | high     | waits for the API |
      | docs   |        | Write it up            | 1      | blocked |          |                   |
    When the tree is exported, imported into a new session S2 and the home is reopened
    Then the one "timeline/tree" record of S2 read back from the store holds S1's tree
    And S2's View equals S1's: the same tree and shares, selected, 41.25% done
    And S1's records are unchanged

  # proof: service:sqlite-embedded; deps: temp home store, testkit/clock fake clock, scripted model fake
  @M5-TC-39
  Scenario: Report prompt committed before the model call
    Given a temp home with reports switched on and a scripted model fake whose handler reads the store when called
    And a session on the fake clock with a tree, whose open turn says "write the zebra API"
    When one report interval elapses on the fake clock
    Then the durable "timeline/report-request" event was already committed in the store when the model handler ran
    And the handler was sent exactly the logged system text and prompt, which hold the tree and "write the zebra API"
    And after the call exactly one "timeline/report-attempt" event referencing that request is persisted
    And until the next interval elapses there is no second request, attempt or call

  # proof: service:dsh-process; deps: dshbin and launcher on one test-created home
  @M5-TC-39 @edge
  Scenario: Task tree survives a host kill
    Given dshbin started by launcher on a test-owned temp home with a two-level tree:
      | id    | parent | title | weight | status  | priority | note         |
      | build |        | Build | 3      | active  |          |              |
      | api   | build  | API   | 2      | done    |          | on port 7431 |
      | ui    | build  | UI    | 1      | pending |          |              |
      | ship  |        | Ship  | 1      | pending |          |              |
    And the host asked its model for the report of an elapsed interval and has no answer
    When the host is killed and restarted on the same home
    Then "timeline/tree" returns the same tree to the restarted host's model
    And no report fires twice for one interval while the restarted host's turn stays open
    And the store holds one tree, one report request and its one attempt, "interrupted"

  # proof: in-process; deps: none -- pure scheduler and fake clock, no store
  @M5-TC-39
  Scenario: Reports off by default
    Given the default bundle and the pure scheduler with a fake clock
    When three intervals elapse
    Then the scheduler emits no report request
    And with the bundle's one switch on it emits one at each of the three intervals
