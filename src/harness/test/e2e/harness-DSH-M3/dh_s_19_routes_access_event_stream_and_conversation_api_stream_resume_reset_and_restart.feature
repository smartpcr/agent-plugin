@story-harness:DSH-M3 @phase-dh-s-19-routes-access-event-stream-and-conversation-api @stage-stream-resume-reset-and-restart @setup-compose
Feature: Stream resume, reset and restart
  The host's event stream routes (area A19, internal/host/stream) resume a
  session.follow stream from its cursor (Last-Event-ID or after=) exactly once
  each and in order, send reset first when the cursor is unusable or too far
  behind and to a tab the host no longer knows after a restart, answer a
  reconnect burst 429 with Retry-After, and the web profile pins the stream's
  liveness and resume limits.

  # DH-T-API-20; TC-04s; proof: service:loopback-http over service:sqlite-embedded
  Scenario: Resume by Last-Event-ID misses nothing and repeats nothing
    Given a host on 127.0.0.1:0 over a store in a temp home with session "s1" at seq 10
    When an SSE client on a new tab reads session "s1" through "s1:6"
    And the connection drops
    And session "s1" appends seq 11 to 14
    And the client reconnects with Last-Event-ID "s1:6"
    Then it receives seq 7 to 14 of "s1" exactly once each in order
    And nothing more arrives

  # DH-T-API-21; TC-04s; proof: service:sqlite-embedded reopened across two hosts
  Scenario: Resume after a host restart
    Given a store in a temp home with session "s1" at seq 14 and session "s2" holding 2500 events
    And a host on 127.0.0.1:0 over that store whose stream for tab "T1" was opened and closed
    When the host is stopped and a new host starts on the same home
    Then the stream for the old tab "T1" receives "reset" as its first event
    When the client registers its interests on a new tab "T2"
    And the client follows "/sessions/s1/live?after=12" on tab "T2"
    Then it receives seq 13 to 14 of "s1" exactly once each in order
    When session "s1" appends seq 15 to 16
    Then it receives seq 15 to 16 of "s1" exactly once each in order
    And nothing more arrives
    When the client follows "/sessions/s2/live?after=0" on tab "T2"
    Then it receives "reset" as its first event
    And nothing more arrives

  # TC-04s; proof: service:loopback-http
  Scenario: Burst answers 429 with Retry-After
    Given a host on 127.0.0.1:0 over a store in a temp home
    When one peer opens and closes "/events" 11 times within 10s on one tab
    Then the first 10 opens answered 200
    And the 11th answers 429 with a "Retry-After" header and a Problem body

  # TC-14g; proof: golden
  Scenario: Composed web profile pins the stream entry
    Given the updated web.yml bundle
    When the web profile composition runs
    Then its output equals the web section of "internal/boot/profile/testdata/composed.golden"
    And its host.stream entry pins heartbeat "15s", writeTimeout "10s", maxAge "30m" and replayLimit 2000
