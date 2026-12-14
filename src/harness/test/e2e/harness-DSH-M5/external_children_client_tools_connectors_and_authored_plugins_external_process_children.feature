@story-harness:DSH-M5 @phase-external-children-client-tools-connectors-and-authored-plugins @stage-external-process-children @setup-inline
Feature: External process children
  Stage 5.1 (C187, P-19): a subagent can be another process. The acp provider
  drives an ACP agent, here testkit/stubacp, and the dsh-sdk provider drives
  another dsh over the SDK. The manager admits, records and stops these
  children as it does local ones. The host keeps each external child's
  creator, root and depth, read from the subagent/started record in its
  root's log. Each scenario runs the real manager in a probe process and
  real children: stubacp and a dsh built from this checkout. They live in
  temp dirs and a temp home, and nothing is skipped.

  Scenario: Cancelled ACP child leaves no process
    Given stubacp in hang-on-cancel mode, with a descendant process that ignores stop signals, delegated a task with a stop grace of 1 second
    When the parent turn is cancelled
    Then the stop ladder ends the child
    And procwait reports the child's process tree, its descendant included, gone within the ladder timeout

  Scenario Outline: ACP approval forwarded through Ask
    Given stubacp requesting a file-write approval
    And the root's answerer answers "<outcome>"
    When the child runs
    Then the root session receives one Ask with the child's id
    And the answer reaches the child, which replies "<reply>"

    Examples:
      | outcome      | reply    |
      | allowed-once | done     |
      | denied       | rejected |

  Scenario: dsh child resumes on the same home
    Given a temporary dsh home
    And the dsh binary is built with tags "testhook"
    And the home's sdk profile routes the fake model to a local server
    When a child session is started with dsh as the sdkchild binary
    And the host is killed with launcher
    And the child is resumed by a new host on the same home
    Then the resumed child continues the same session id
    And it runs with the depth and creator of its subagent/started record in the root's log
    And the child's own header has no creator

  Scenario: Settled external child stays in its tree across restart (P-19)
    Given a root R on a SQLite temp home whose member M started a stubacp child C that settled
    And a second root R2
    When the manager is reopened on the same home and M sends a message to C, R2 sends a message to C, and R2 resumes C
    Then the first resolves C's creator to M and its root to R from R's subagent/started record
    And the second and third are refused subagent/not-in-tree with no child process started
