@story-harness:DSH-M4 @phase-delegation-schedules-and-workflows @stage-subagent-lineage-limits-and-in-process-children @setup-inline
Feature: Subagent lineage, limits and in-process children
  The delegation runtime bounds each tree's fan-out, records every child run
  in the root's ledger so lineage survives a restart, and caps a child's
  sandbox at its creator's mode.

  # proof: in-process; deps: none
  Scenario: Fan-out limit refuses the extra child
    Given a subagent tree whose limit is 3 concurrent children
    And a root agent "lead" that delegates through a component
    When the root spawns 4 children
    Then the fourth spawn returns "limit-fan-out"
    And the ledger of "lead" records 3 running children
    And the refused child was never created

  # proof: service:sqlite-embedded; deps: modernc SQLite temp home
  Scenario: Lineage survives restart
    Given a root "lead" with two finished children "a" and "b" on a temp SQLite home
    When the store is reopened
    Then the ledger fold of "lead" lists children "a" and "b" with end reason "completed"
    And the child sessions "a" and "b" name the root "lead"

  # proof: in-process; deps: none -- fake sandbox resolver
  Scenario: Child sandbox capped by parent
    Given a parent "lead" with a read-only sandbox policy
    When a child "k1" requests "workspace-write" access
    Then the child "k1" runs with the parent's "read-only" ceiling
    And widening the child "k1" to "workspace-write" is refused by the ceiling
