@story-harness:DSH-M4 @phase-delegation-schedules-and-workflows @stage-durable-schedules-and-delivery-authority @setup-inline
Feature: Durable schedules and delivery authority
  A due occurrence is claimed by one instance at a time under a fenced epoch,
  a fault between the send and its receipt still delivers exactly once, and a
  model may only schedule work for its own session.

  # proof: service:sqlite-embedded -- one modernc SQLite file under a temp home, opened by two instances
  Scenario: Two instances race one occurrence
    Given two schedule service instances on one temp-home database file
    And a schedule of session "ses_a" that is due
    When both instances claim the same due occurrence at once
    Then exactly one claim wins and the loser sees "schedule/claimed"
    And the loser claiming again while the winner lives sees "schedule/claimed"
    When the winning instance dies holding its claim
    Then the surviving instance takes the dead claim over under the same message id
    And the dead holder's receipt is refused with "schedule/stale-claim"
    And the takeover's receipt is recorded as the only delivery row

  # proof: service:dsh-process -- two real dsh processes via testkit/launcher on one temp home
  Scenario: Fault between send and receipt delivers once
    Given a first dsh process holding a turn on its root session, armed to crash after a schedule send
    And a one-shot schedule due one second later targets that root session
    When the first dsh is killed after the send is durable and before its receipt
    Then the target's log has one message from the schedule and the delivery table no row
    When a second dsh process resumes on the same home
    Then the target's log has exactly one message from the schedule
    And the delivery table has exactly one row, the receipt for that message
    And the one-shot schedule has ended

  # proof: in-process
  Scenario: Authority confines the model
    Given session "ses_a"'s schedule tool
    When it tries to create a schedule targeting session "ses_b"
    Then it is denied "authority/other-session"
    And no schedule exists for session "ses_b"
    And the same tool may still create a schedule targeting its own session
