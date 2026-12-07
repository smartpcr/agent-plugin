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

  # Batch 35.7 is lab-bare-metal (e2e-scenarios.md Phase 10). Its record is made by
  # `harness-gate guarded --batch 35.7` on the Windows and WSL lane machines
  # (runner labels forge-lab-hw + dsh-m4-guarded + desktop-keychain, GitHub
  # environment dsh-m4-guarded, ADO variable group forge-dsh-m4-lab; see
  # .github/workflows/e2e-connectors-plugins-credentials-and-operations.yml).
  # The lab job sets DSH_E2E_GUARDED_35_7_LANE. Off the lab that variable is
  # unset and this scenario alone is skipped, saying so; a lane value that does
  # not match this OS fails it.
  # proof: service:os-keychain; service:vendor-key; deps: guarded venue (the
  # vendor-account sign-in probe was withdrawn by DH-ADR-41, step 35.9)
  @setup-lab-bare-metal @venue:guarded @DH-S-35 @DH-E-STORE-5 @DH-E-HUMAN-3 @DH-E-LLM-6 @DH-E-STORE-1
  Scenario: Guarded 35.7 on Windows and Linux
    Given the lab lane opts in to guarded batch 35.7 through DSH_E2E_GUARDED_35_7_LANE
    When harness-gate guarded --batch 35.7 runs on that lane with the committed 35.7 inputs
    Then the guarded run exits 0 and its rows name this checkout's commit
    And "DH-E-STORE-5", "DH-E-HUMAN-3", "DH-E-LLM-6" and "DH-E-STORE-1" each record "passed" on that lane
    And the record lists the scratch tree before and after and the os-keychain preflight
    And the record's secret scan passed and no credential value of this environment appears in it

  # The rehearsal always runs on the gate host. It executes the batch for real on
  # this host's lane: the os-keychain preflight; the batch's authored scenario tests
  # DH-E-STORE-1 (feedback form), DH-E-STORE-5, DH-E-HUMAN-3 and DH-E-LLM-6 (images
  # uploaded once and reused on the key route, re-authored by step 35.9), required, under
  # the testhook dsh and dsh-scenario-driver with the committed 35.7 inputs; and the
  # DH-E-HUMAN-3 keychain contract through the product's store. STORE-1 must pass.
  # STORE-5, the HUMAN-3 venue form and LLM-6 must fail closed on their missing inputs
  # and must not pass or skip: LLM-6 gets no run-time vendor key while binding
  # m4-llm6-guarded-binding is open. The evidence must claim no pass.
  # proof: service:os-keychain; deps: preflight writes/reads/deletes a probe item; scratch homes
  @DH-S-35 @DH-E-STORE-1 @DH-E-STORE-5 @DH-E-HUMAN-3 @DH-E-LLM-6
  Scenario: Guarded 35.7 rehearsed on this host's lane
    Given the gate declares batch 35.7 running "DH-E-STORE-5", "DH-E-HUMAN-3", "DH-E-LLM-6" and "DH-E-STORE-1" on the WSL and Windows lanes with the keychain preflight and a secret scan
    And this host is one of the batch's lanes
    And the os-keychain preflight stores, reads back and deletes a probe item on this host's keychain
    When the batch runs DH-E-STORE-1, DH-E-STORE-5, DH-E-HUMAN-3 and DH-E-LLM-6 as required scenarios on scratch homes with the committed 35.7 inputs
    And the batch runs the DH-E-HUMAN-3 keychain contract on a scratch home over this host's keychain
    Then DH-E-STORE-1 records "pass" on this host's lane
    And "DH-E-STORE-5" fails closed on this host's lane naming "DSH_SCENARIO_STORE5_START"
    And "DH-E-HUMAN-3" fails closed on this host's lane naming "DSH_SCENARIO_HUMAN3_SET"
    And "DH-E-LLM-6" fails closed on this host's lane naming "DSH_SCENARIO_LLM6_KEY"
    And the DH-E-HUMAN-3 keychain contract records "pass" on this host's lane
    And each run logged its scratch listing before and after
    And no planted value, probe value or keychain item value appears in any run record
    And no keychain item of the scratch homes is left on this host
    And the DH-S-35 evidence claims no 35.7 pass without a commit
