@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-session-log-contribution-to-the-vendor @setup-inline
Feature: Session log contribution to the vendor (harness:DSH-M5 Stage 3.3)
  session.logupload attaches the session's export lines the vendor has not yet
  accepted to the session's own model requests, as the top-level field
  "session_log" (C177, DH-D-STORE-9, DH-ADR-STORE-10). An event whose line cannot
  fit in maxBytes is sent as an elision record and the upload continues past it;
  a vendor rejection opens the session's breaker; an excluded event type never
  leaves. Each scenario mounts the real component over a SQLite store on a temp
  home and sends real deepseek-official requests over egress to the loopback
  fake vendor (testkit/vendorlog).

  # proof: service:loopback-http; deps: fake vendor endpoint; temp home store
  Scenario: Oversized event elided, upload continues
    Given the fake vendor endpoint on the loopback
    And a session on a temp home store with session-log contribution on and maxBytes 1048576
    And the session's next turn holds a small "before" event, a 5 MiB event and a small "after" event
    When the session's next turn sends its model request to the fake vendor
    Then the fake received exactly one session-log field, accepted, for the session and at most 1048576 bytes
    And the field carries the "before" and "after" events whole
    And the field carries exactly one elision record, naming the big event's seq with its size and SHA-256 and without its data
    And the session's log records the big event elided and the field's last seq accepted
    When the session's next turn sends its model request to the fake vendor
    Then the second session-log field starts after the accepted seq

  # proof: service:loopback-http; deps: fake vendor endpoint; service:sqlite-embedded
  Scenario: Vendor rejection opens the breaker
    Given the fake vendor endpoint on the loopback
    And a session on a temp home store with session-log contribution on
    And the fake vendor answers 400 to the next request that carries the session log
    And the session's next turn sends its model request to the fake vendor
    When two more turns run
    Then exactly one request carried the session log, and it was answered 400
    And every other request carried no session log and was answered 200
    And the session's breaker is open
    And the reopened home store holds exactly one "logupload/breaker-open" event and no "logupload/accepted" event

  # proof: service:loopback-http; deps: fake vendor endpoint
  Scenario: Excluded events never leave
    Given the fake vendor endpoint on the loopback
    And a session on a temp home store with session-log contribution on
    And the exclusion "secret/*" is registered
    And the session's next turn holds a small "one" event, a "secret/x" event with the body "hunter2-e2e" and a small "two" event
    When the session's next turn sends its model request to the fake vendor
    Then the fake received exactly one session-log field, accepted, for the session
    And the field carries the "one" and "two" events whole
    And no request the fake received carries a "secret/x" line or the body "hunter2-e2e"
