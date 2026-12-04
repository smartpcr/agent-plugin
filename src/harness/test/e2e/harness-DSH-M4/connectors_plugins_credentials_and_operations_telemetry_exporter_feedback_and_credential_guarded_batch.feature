@story-harness:DSH-M4 @phase-connectors-plugins-credentials-and-operations @stage-telemetry-exporter-feedback-and-credential-guarded-batch @setup-inline
Feature: Telemetry exporter, local feedback and the credential guarded batch
  Stage 6.6 of DSH-M4 (impl.md DH-S-35, steps 35.5 to 35.7): host.otlplog
  exports OTLP/HTTP JSON logs only under a sharing permit, in requests bounded
  by bytes, and the off-switch ends it with nothing more sent (DH-D-HOST-5,
  TC-22); human.feedback keeps every remark's versions in the session log on
  the local SQLite store and dials nothing (DH-D-HUMAN-10); guarded batch 35.7
  runs the credential scenarios on scratch homes over the OS keychain.

  Nothing is skipped: the sink is otlpsink (httptest), the store is modernc
  SQLite on a temp home, and the keychain is this host's real one.

  # proof: service:otlp-sink; deps: httptest OTLP receiver started by the test
  @TC-22 @DH-T-HOST-20 @DH-D-HOST-5
  Scenario: Exporter bounded by bytes and switched off
    Given the OTLP sink and a telemetry permit from the sharing gate naming it
    And an exporter channel to the sink bounded at 64 KiB per request
    When 1 MiB of records are emitted
    Then the sink receives every emitted record
    And each received batch is within the 64 KiB bound
    And the bound split the records over at least 16 requests
    When a request is held in flight with 600 more records queued and the off-switch is set
    Then the channel ends and refuses a further record
    And the in-flight request is cancelled
    And no request reaches the sink after the switch
    And 600 records are reported cancelled and every earlier record delivered
    And every request the exporter made went to the sink

  # proof: service:sqlite-embedded; deps: modernc SQLite temp home; egress fake records zero dials
  @DH-D-HUMAN-10
  Scenario: Feedback saved locally with versions
    Given a temp home with the SQLite store, one session and human.feedback over a recording egress that allows nothing
    When "alice" records remark "the diff view wraps badly"
    And "bob" edits it at version 1 to "wraps at 80 columns"
    Then an edit at version 1 is refused "feedback/stale"
    When "alice" withdraws it at version 2
    Then the list shows one item "withdrawn" with 3 versions
    And the versions are "active" "the diff view wraps badly" by "alice", "active" "wraps at 80 columns" by "bob" and "withdrawn" by "alice", in rising seq
    And an edit of the withdrawn remark is refused "feedback/withdrawn"
    And the store reopened on the same home lists the same 3 versions
    And no network call was attempted

  # Batch 35.7 is lab-bare-metal (e2e-scenarios.md Phase 10): its venue record
  # is made by `harness-gate guarded --batch 35.7` on the WSL and Windows lanes,
  # and DH-E-LLM-6 needs a person signing in to a vendor test account. This gate
  # run executes the batch's keychain preflight and every scenario of it that is
  # runnable off the venue on this host's lane, for real: DH-E-STORE-1 in its
  # feedback form (TestTwoProcessesFileFeedbackAcrossATakeover, the testhook dsh
  # under dsh-scenario-driver, DSH_REQUIRE_SCENARIOS so a skip fails) and the
  # DH-E-HUMAN-3 keychain contract through the product's store over this host's
  # real keychain. It then checks that the evidence record claims no 35.7 pass
  # without a commit.
  # proof: service:os-keychain; deps: guarded venue, preflight writes/reads/deletes a probe item; scratch homes
  @DH-S-35 @DH-E-STORE-1 @DH-E-HUMAN-3
  Scenario: Guarded 35.7 on Windows and Linux
    Given the gate declares batch 35.7 running "DH-E-STORE-5", "DH-E-HUMAN-3", "DH-E-LLM-6" and "DH-E-STORE-1" on the WSL and Windows lanes with the keychain preflight and a secret scan
    And this host is one of the batch's lanes
    And the os-keychain preflight stores, reads back and deletes a probe item on this host's keychain
    When the batch runs DH-E-STORE-1 in its feedback form as a required scenario on scratch homes
    And the batch runs the DH-E-HUMAN-3 keychain contract on a scratch home over this host's keychain
    Then DH-E-STORE-1 records "pass" on this host's lane
    And the DH-E-HUMAN-3 keychain contract records "pass" on this host's lane
    And each run logged its scratch listing before and after
    And no planted value, probe value or keychain item value appears in any run record
    And no keychain item of the scratch homes is left on this host
    And the DH-S-35 evidence claims no 35.7 pass without a commit
