@story-harness:DSH-M4 @phase-delegation-schedules-and-workflows @stage-agent-messaging-delegation-tools-and-team-board @setup-inline
Feature: Agent messaging, delegation tools and team board
  Children are part of a session's lineage: a recorded tree replays keylessly,
  a message to a child is durable across a host restart, and a delegation tool
  checks its route against the catalogue before it creates anything.

  # proof: golden -- the committed internal/delegate/subagent/testdata/replay/children.golden
  Scenario: Replay of a session with children matches
    Given a recorded root lead whose reviewer children are exported with it
    When llm/replay replays the exported tree keylessly
    Then the replayed event stream equals the recorded one
    And the replayed event stream equals "testdata/replay/children.golden"
    And each replayed session sent the requests it sent when recorded

  # proof: service:dsh-process -- the real dsh binary over modernc SQLite on a temp home
  Scenario: Message to a child survives host restart
    Given two dsh processes run one after the other on one temporary home
    When the root messages its waiting child and the first host is killed before delivery
    Then the original message is persisted in the child's inbox but not yet taken
    When the second host resumes the root, whose model resends call m1 with different text
    Then the child receives the persisted original exactly once, never the resent text
    And the child was resumed once, by the resent send_message call

  # proof: in-process
  Scenario: Delegation tool refuses an unknown route
    Given the subagent tool for target "reviewer" authorised for route "vendor/model-a"
    When the lead calls it with route "vendor/none"
    Then it returns "llm/unknown-route"
    And no child is created
