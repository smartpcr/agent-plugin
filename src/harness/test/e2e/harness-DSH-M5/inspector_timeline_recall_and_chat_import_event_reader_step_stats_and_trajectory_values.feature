@story-harness:DSH-M5 @phase-inspector-timeline-recall-and-chat-import @stage-event-reader-step-stats-and-trajectory-values @setup-inline
Feature: Event reader, step statistics and trajectory values (harness:DSH-M5 Stage 9.2)
  The owner reads a session's log and its token totals as pages, the step_stats
  projection keeps one row per step, and the trajectory shows a tool's typed value
  only while the session runs.

  # proof: golden; deps: committed golden over a temp SQLite store
  Scenario: Step stats projection
    Given the recorded session fixture loaded into the SQLite store of a temporary home
    When the "stepStats" projection is rebuilt into that store, which held no row of it
    Then the rows read from the reopened store equal "src/harness/internal/x/stats/testdata/step_stats.golden"

  # proof: service:dsh-process; deps: dshbin, launcher, temp home
  Scenario: Typed values never durable
    Given a temporary home with "fs.tools" on and room for 2 typed values of a session
    And a model on 127.0.0.1 that asks for three tool calls in one message
    And the built "dsh web" started on that home, its owner signed in
    And a live session whose three tool calls returned their values
    When the host stops and starts again on that home
    Then the oldest value was "evicted" and the other two were shown whole before the restart
    And all three are "not-live" after it
    And no file of the home holds a typed value after either stop, while the store's file holds the three calls

  # proof: service:sqlite-embedded; deps: modernc SQLite on a testkit/temphome home, the committed recorded session, the page handlers called with httptest request recorders, no listener
  Scenario: Log pages and totals of a recorded session
    Given the recorded session fixture loaded into the SQLite store of a temporary home
    And it fills more than one log page and holds two settled model attempts with different usage
    When the owner reads every log page and the statistics page through httptest request recorders
    Then the seq values read are those of the session's export, each once and in order
    And the totals row equals the sum of the two attempts for each kind of token

  # proof: service:go-toolchain; deps: the Go toolchains of src/harness/go.mod and tools/harness-gate/go.mod, a checkout with origin/main fetched
  Scenario: The acceptance scenario holds step (5)
    Given a clean checkout of this stage's PR head with "origin/main" fetched
    When these commands run in it:
      | command                                                                                                                  |
      | GOWORK=off go -C src/harness vet -tags=scenario ./internal/testkit/scenarios                                             |
      | DSH_GATE_SELF=1 GOWORK=off go -C tools/harness-gate test -count=1 -v -run '^TestS17InputsValueShapes$' .                 |
      | git diff origin/main...HEAD -- src/harness/internal/testkit/scenarios/xinspect_browser_scenario_test.go                  |
    Then the first two exit 0 and the second prints "--- PASS: TestS17InputsValueShapes"
    And the diff adds the log check and the totals check of step (5) between steps (4) and (6)
    And the diff removes the comment that left step (5) to this stage
    And the diff adds no "DSH_SCENARIO_" name

  # proof: golden; deps: committed render golden
  Scenario: Overview render
    Given the recorded session fixture loaded into the SQLite store of a temporary home as "s1"
    When the owner requests the trajectory overview of that session
    Then the overview equals "src/harness/internal/ui/work/trajectory/testdata/trajectory.golden"
