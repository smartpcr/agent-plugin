@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-typed-telemetry-channels-and-shell-usage-counting @setup-inline
Feature: Typed telemetry channels and shell usage counting
  The typed channels (host.report over host.otlplog) and the shell's usage
  counting (ui.usage) send only declared events, only under a kind the user
  switched on, and nothing at all on a fresh home or once the off-switch is set.
  Every host boots in process on a fresh temp home with util.egress replaced by
  a recorder that fails the scenario on any request but to uploadsink.

  Scenario: A fresh home sends nothing
    Given uploadsink is recording on loopback
    And each shipped profile is prepared on a fresh temp home with every M5 sender endpoint pointed at uploadsink and host.report's flushInterval set to 10 ms
    When each profile boots, the page is opened, a turn runs, a product and an operational event are recorded and the host idles for 50 report intervals on the real clock
    Then every shipped profile booted, ran its turn and stopped cleanly
    And uploadsink recorded zero requests
    And no profile made any outbound request
    And every reporter sent nothing and dropped both events

  Scenario: Fresh-home sharing rows read as P-23 settles
    Given a loopback model fake
    And a fresh temp home whose only configuration is a model provider route to the loopback model fake with "model-request" switched on
    When the web profile boots and sharing.Gate.Senders() is read
    Then the model provider route is registered
    And "web-fetch" reads "on" with no permitted origin
    And "model-request" reads "on"
    And every other kind reads "off" or "unavailable" with its description
    When the web profile boots on a fresh temp home with no model route and sharing.Gate.Senders() is read
    Then "model-request" reads "off"
    And "web-fetch" reads "on" with no permitted origin
    And every kind but "web-fetch" reads "off" or "unavailable" with its description

  Scenario: Sender registry unchanged by M5
    Given sharing.Senders() at HEAD
    When the sender table is rendered
    Then it lists 13 kinds in the order of sharing.Kinds()
    And it equals the committed golden "testdata/senders.golden"

  Scenario: Undeclared event refused
    Given uploadsink is recording on loopback
    And the web profile is booted with "analytics" on toward uploadsink, the typed channels and usage counting mounted
    And a "ui.page_view" record declared with fields "view" reaches uploadsink carrying only those fields
    When a caller records "ui.page_view" with an extra free-text field "note"
    Then the record is refused with "report/undeclared-field"
    And nothing is queued

  Scenario: Off-switch silences every automatic sender
    Given uploadsink is recording on loopback and the egress holds every request to it open
    And the web profile is booted with "analytics,telemetry" on toward uploadsink, the typed channels and usage counting mounted
    And the shell page is opened and an operational event is recorded
    And the egress holds an open request toward uploadsink from each of "analytics,telemetry"
    When the off-switch is set
    And the shell page is opened again and a product and an operational event are recorded
    Then no request reaches uploadsink within 50 report intervals
    And the reporter dropped the events recorded after the off-switch
    And each permit context of "analytics,telemetry" ends with "sharing/withdrawn"
