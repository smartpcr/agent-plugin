@story-harness:DSH-M3 @phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product @stage-live-session-list @setup-compose
Feature: Live session list (C82, ui/nav)
  The shell's #nav lists every session the principal may see, grouped by
  workspace, each row marked with its one status (Pending > Running > Unread).
  Reading records persisted on storage.db make a session Unread once its log
  holds a record past the one its reader last opened.

  Scenario: Status precedence
    Given a session "s1" that is running, has a pending approval and has unread records
    When its row status is computed
    Then it reads "pending"
    And its "#nav-list" row is drawn with data-status "pending"
    When the pending approval is answered
    And its row status is computed
    Then it reads "running"
    And its "#nav-list" row is drawn with data-status "running"
    When its turn ends with the records still unread
    And its row status is computed
    Then it reads "unread"
    And its "#nav-list" row is drawn with data-status "unread"

  Scenario: Reading records persist
    Given a SQLite store in a temp home holding session "S" whose last record is seq 12
    When the owner opens session "S" at seq 12
    Then session "S" does not read unread
    When the store is closed and reopened
    And session "S" gains seq 13
    Then the reading record of session "S" is still at seq 12
    And session "S" reads unread
    And its "#nav-list" row is drawn with data-status "unread"
    When the owner opens session "S" at seq 13
    Then session "S" does not read unread
    And its "#nav-list" row is drawn with no status

  Scenario: List markup pinned
    Given two workspaces with a pending, a running and an unread session in each
    When "#nav" renders in "en" and "zh"
    Then the markup equals the committed golden "internal/ui/nav/testdata/list.golden"
