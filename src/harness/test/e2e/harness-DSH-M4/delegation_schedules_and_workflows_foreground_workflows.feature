@story-harness:DSH-M4 @phase-delegation-schedules-and-workflows @stage-foreground-workflows @setup-inline
Feature: Foreground workflows
  A workflow runs its script once, in the foreground: the script's call token
  dies with the run however it ends, the tool offers no background form, and
  a cancelled run goes down the stop ladder -- interrupt, the grace, then kill.

  # proof: service:dsh-process -- the real dsh binary on a temp home, a fake model route
  Scenario: Workflow token revoked when the run is stopped (TC-17)
    Given a real dsh host on a temp home with the workflow tool mounted
    And a workflow whose script loops calling "dsh tool call read" until it is stopped
    When the run is stopped while its script loops
    Then every "dsh tool call" the script made while its run lived was accepted
    And the next "dsh tool call" with the run's old token returns "tools/token-rejected"
    And the session log records the run ended "cancelled"

  # proof: service:dsh-process -- the real dsh binary on a temp home, a fake model route
  Scenario: Workflow token revoked when the call ends with the run finished (TC-17)
    Given a real dsh host on a temp home with the workflow tool mounted
    And a workflow whose script loops calling "dsh tool call read" 3 times and exits
    When the run finishes and its workflow call ends
    Then every "dsh tool call" the script made while its run lived was accepted
    And the next "dsh tool call" with the run's old token returns "tools/token-rejected"
    And the session log records the run ended "completed"

  # proof: golden -- internal/delegate/workflow/tools/testdata/workflow/schema.golden
  Scenario: Tool schema has no background form
    Given the "workflow" tool declaration
    When its schema is rendered
    Then it equals the committed golden "testdata/workflow/schema.golden"
    And it offers no "run_in_background" parameter

  # proof: in-process -- a fake process supervisor and a fake clock
  Scenario: Stop ladder order
    Given a workflow engine over a fake process supervisor and a fake clock with a 5s grace period
    And a running workflow whose process tree ignores the interrupt
    When the run is cancelled
    Then the ladder revokes the token and interrupts the tree, then waits the 5s grace period
    And the tree is not killed before the grace period has passed
    And once the grace period passes the ladder kills the tree
    And the run ends "cancelled" with a complete cleanup
    And the ladder ran "revoke, interrupt, kill, close" in that order
