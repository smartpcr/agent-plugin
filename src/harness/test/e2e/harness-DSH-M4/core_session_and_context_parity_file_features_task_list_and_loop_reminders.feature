@story-harness:DSH-M4 @phase-core-session-and-context-parity @stage-file-features-task-list-and-loop-reminders @setup-inline
Feature: File features, task list and loop reminders
  Stage 2.6 (DH-S-24): the read-before-edit policy refuses stale edits, a turn's
  changed files are recorded from real Git, a repeating agent is reminded and
  then stopped, and the todo list folds from the session log across a reopen.

  # proof: service:tempfs -- t.TempDir() workspace, real tool pipeline
  Scenario: Edit refused without a fresh read
    Given a temp workspace with "a.txt" holding "one" and the read-before-edit policy on
    When the model edits "a.txt" replacing "one" with "two" without reading it
    Then the edit is refused with "not-observed"
    And "a.txt" on disk is "one"
    When the model reads "a.txt"
    And an outside writer changes "a.txt" to "one, changed outside"
    And the model edits "a.txt" replacing "one" with "two"
    Then the edit is refused with "changed-since-read"
    And "a.txt" on disk is "one, changed outside"
    When the model reads "a.txt"
    And the model edits "a.txt" replacing "one" with "two"
    Then the edit succeeds
    And "a.txt" on disk is "two, changed outside"

  # proof: service:git -- the lane's git binary on a t.TempDir() repository, modernc SQLite
  Scenario: Changed files recorded from real Git
    Given a temp Git repository with a committed file "a.txt"
    When a turn modifies "a.txt" and adds "b.txt"
    Then the turn's changed-files event lists exactly "a.txt" as "M" and "b.txt" as "A"
    When the changes store is closed and reopened
    Then the stored session events are unchanged by the reopen
    And the turn's changed-files event lists exactly "a.txt" as "M" and "b.txt" as "A"

  # proof: in-process -- testkit/model scripted responses
  Scenario: Repeating agent reminded then stopped
    Given a scripted model that repeats one identical "echo" tool call 4 times
    And the repeat guard reminds at 3 and stops the turn at 4
    When the agent loop runs
    Then only tool result 3 carries the repeat reminder
    And the turn ends blocked by the repeat guard with reason "loop-detected" after 4 steps

  # proof: service:sqlite-embedded -- modernc SQLite on a temp home
  Scenario: Task list fold survives reopen
    Given a todo session on an embedded SQLite home
    When the model adds three tasks
    And the model completes one task
    Then the folded task list has 3 items with 1 done
    When the todo store is closed and reopened
    Then the folded task list has 3 items with 1 done
    And the stored todo events are unchanged by the reopen
