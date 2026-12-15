@story-harness:DSH-M3 @phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product @stage-guarded-two-process-web-scenarios @setup-compose
Feature: Guarded two-process web scenarios (DH-S-21 Stage 4.14)
  The DH-S-21 guarded batch (impl.md 21.13) runs DH-E-HUMAN-2 (only the creator
  answers; with nobody the answer is no) and DH-E-BOOT-2 (shared-profile edits
  reach the peer and not the other profile) after the M3 entry check passes and
  after the M2 signed-in route preflight answered a real prompt on claude-code.
  BOOT-2 needs only the dsh process: here it runs against this checkout's
  testhook build on a scratch home on every host. HUMAN-2 needs the tester's
  Claude Code sign-in and Chromium, so its real-model run is the lab scenario;
  on the gate the batch is proved to plan it behind the preflight and to record
  a run without its inputs as "not run" naming every leg, never as passed. The
  batch's entry refusal is proved against committed records-only fixture trees
  and a committed golden.

  # service:dsh-process, provisioned in-test: this checkout's dsh built with
  # -tags testhook into the suite's temp dir (testkit/launcher), started three
  # times on one testkit/temphome home holding testkit-control and
  # config/testkit.yml (testkit/probe.Bundle): A and B as `dsh web --no-open
  # --port 0` on the shared web profile and C as `dsh headless -` on the headless
  # profile, its standard input held open. Each launch's testhook control
  # (boot/testkit_testhook.go) is reached on loopback with its own token.
  @TC-18b @DH-E-BOOT-2 @proof:service:dsh-process
  Scenario: Shared-profile edits reach the peer and not the other profile
    Given this checkout's dsh built with the "testhook" tag into a temp dir
    And a scratch home holding the testkit control directory, the probe bundle and an empty "web" profile layer
    And processes A and B run "dsh web --no-open --port 0" and process C runs "dsh headless -" on that home
    And every process reports probe1 and probe2 started through its token-guarded control
    When A changes "probe1.value=one"
    Then B reports probe1's change within 2 seconds of A's answer
    And C reports no change to probe1
    When A edits "probe2.left=L" and B edits "probe2.right=R" at the same moment
    Then both edits succeed, retried only after a "config/stale" refusal
    And the shared "web" profile layer holds both probe2 fields
    When a syntax error is saved into the shared "web" profile layer
    Then A and B report the same file:line:col rejection of that layer
    And neither A nor B restarted a probe
    When the syntax error is fixed with probe1 value "fixed"
    Then A and B both apply the fix within 2 seconds
    When A takes the shared layer's lock and is killed holding it
    Then B's edit "probe1.value=after-kill" succeeds within the lock bound of 10 seconds
    And B reports probe1 value "after-kill"
    And a control call without the launch's token is refused 403

  # Gate variant: what the guarded batch decides about HUMAN-2 before a model or
  # a browser is reached runs on every host, with no key and no sign-in.
  @TC-17b @DH-E-HUMAN-2 @proof:service:model-route-claude-code
  Scenario: HUMAN-2 is planned behind the Claude Code preflight and a run without its inputs is never passed
    Given the guarded batch for story "harness:DSH-M3" stage "DH-S-21" on the WSL lane
    Then its gates run in the order "entry, require, inputs, build, preflight, scenarios"
    And "DH-E-HUMAN-2" needs the "claude-code" route preflight
    When DH-E-HUMAN-2 is required with no built dsh and none of its inputs
    Then the scenario fails and its report row reads "not run (leg 1 sdk allow, leg 2 cancelled, leg 3 unavailable, leg 4 cli deny: setup: DSH_SCENARIO_HUMAN2_SDK is not set)"
    And the guarded batch records that row as the same "not run" reason, never "passed" or "skipped"
    And the live acceptance index lists "DH-E-HUMAN-2" under "DH-S-21" with evidence "real-model" and credential "claude-session"
    And the M3 closure judges a DH-S-21 record row for DH-E-HUMAN-2 by its evidence:
      | evidence   | result   | verdict                                                         |
      | replay     | passed   | refused: replay evidence cannot close a real-model row (M3-C-6) |
      | real-model | recorded | refused: not run counts as open (M2-C-2)                       |
      | real-model | passed   | accepted                                                        |
    # For a harness:DSH-M3 stage the batch prints each row in the M3 Scenarios
    # shape, its Evidence cell taken from the acceptance index entry and its
    # Artifacts cell the --evidence RECORD it writes (relative to the repository
    # root when RECORD is under it), so the row a healthy lab run writes is the
    # one the reader accepts. A row with no record keeps Artifacts empty and is
    # refused as evidence (last reader row below).
    And for a "passed" result recorded with --evidence "artifacts/harness/DH-S-21-guarded-wsl.txt" the batch prints rows in the M3 Scenarios shape, Evidence from the acceptance index and Artifacts the record:
      | id           | row                                                                                                                                       |
      | DH-E-HUMAN-2 | \| DH-E-HUMAN-2 \| Linux (WSL) \| guarded \| required \| real-model \| scratch home \| 0123abc \| passed \| artifacts/harness/DH-S-21-guarded-wsl.txt \| |
      | DH-E-BOOT-2  | \| DH-E-BOOT-2 \| Linux (WSL) \| guarded \| required \| no-model \| scratch home \| 0123abc \| passed \| artifacts/harness/DH-S-21-guarded-wsl.txt \|    |
    And the row the batch printed for "DH-E-HUMAN-2" is accepted as evidence "real-model", result "passed" by the reader of RECORD's rows
    And the row the batch printed for "DH-E-BOOT-2" is accepted as evidence "no-model", result "passed" by the reader of RECORD's rows
    And the harness-gate test "TestGuardedM3RowsCarryIndexEvidence" passes
    And the reader of RECORD's rows reads each printed row for "DH-E-HUMAN-2" by the M3 Scenarios header:
      | row                                                                                                                  | evidence   | result | verdict                              |
      | \| DH-E-HUMAN-2 \| Linux (WSL) \| guarded \| required \| scratch home \| 0123abc \| passed \| \|                      | real-model | passed | refused: it has no Evidence cell     |
      | \| DH-E-HUMAN-2 \| Linux (WSL) \| guarded \| required \| replay \| scratch home \| 0123abc \| passed \| run.txt \|     | real-model | passed | refused: evidence "replay"           |
      | \| DH-E-HUMAN-2 \| Linux (WSL) \| guarded \| required \| real-model \| scratch home \| 0123abc \| not run (setup) \| \| | real-model | passed | refused: result "not run (setup)"    |
      | \| DH-E-HUMAN-2 \| Linux (WSL) \| guarded \| required \| real-model \| scratch home \| 0123abc \| passed \| run.txt \| | real-model | passed | accepted                             |
      | \| DH-E-HUMAN-2 \| Linux (WSL) \| guarded \| required \| real-model \| scratch home \| 0123abc \| passed \| \|         | real-model | passed | refused: records no artifacts        |
    And the scenario tests "TestHuman2LegsCountOnlyCompletedBodies, TestHuman2SetupFailureNamesEveryLegNotRun, TestHuman2EventsFileIsReadStrictly, TestHuman2BodyMarkMayTrailTheDecision, TestHuman2AnswerIsTheWebInputsLastLine, TestHuman2SecondFirstTurnAskIsNotTurnTwo, TestHuman2UnusableBinNamesEveryLegNotRun" pass
    And the scenario driver tests "TestHuman2LayersProvisionEveryProfile, TestHuman2AnswerNamesOnlyTheInteractionRefusals, TestHuman2TurnsReplyByTurnNotByCount" pass
    And the harness-gate test "TestGuardedRowNamesLegsNotRun" passes
    And the harness-gate inputs test "TestGuardedDHS21CarriesEveryScenarioInput" passes

  # The real-model DH-E-HUMAN-2 needs the tester's own Claude Code sign-in and
  # Chromium on the WSL lane, and a replay run never counts. It runs only
  # through the guarded batch, so the M3 entry check, the lane's preflight and
  # the Claude Code route preflight come first. It is selected only with
  # DSH_E2E_LAB=wsl (the lab-wsl-human2 job of the phase's GitHub workflow on the
  # runner labels [self-hosted, linux, wsl, dsh-lane-wsl, dsh-signed-in-claude,
  # dsh-chrome-cft] in environment dsh-m3-guarded-s21, and the lab_wsl_human2 job
  # of its Azure pipeline on pool forge-lab-hw with variable group dsh-m3-lab);
  # selected, a missing input
  # fails it and nothing skips. Off the lab it is not run, and the suite says
  # so; it is never reported as passed. RECORD's rows are read verbatim under the
  # M3 Scenarios header, Evidence a cell of its own and Artifacts the RECORD the
  # batch wrote: no cell is inferred. The
  # batch prints them in that shape (gate scenario above,
  # TestGuardedM3RowsCarryIndexEvidence); the lab job is enabled only once that
  # gate test passes, so the M2-shaped row can never reach a lab run.
  @TC-17b @DH-E-HUMAN-2 @DH-E-BOOT-2 @proof:service:model-route-claude-code @proof:service:chromium @proof:service:dsh-process @setup-lab-wsl-claude-code
  Scenario: Only the creator answers; with nobody the answer is no
    Given the WSL lane machine with the tester's Claude Code sign-in and Chromium in DSH_BROWSER, providing DSH_SCENARIO_CLAUDE_CODE_MODEL, DSH_SCENARIO_PREFLIGHT_LAYER and DSH_SCENARIO_PREFLIGHT_PROMPT
    And the lane's checks and guarded preflight passed on a clean checkout: wsl.sh --guarded-preflight
    And the harness-gate test "TestGuardedM3RowsCarryIndexEvidence" passed on that checkout
    When the guarded batch runs: harness-gate guarded --lane wsl --story "harness:DSH-M3" --stage "DH-S-21" --evidence RECORD
    Then it exits 0 and RECORD shows the gates "entry, require, inputs, build, preflight, scenarios" in that order
    And the legs "leg_1_sdk_allow, leg_2_cancelled, leg_3_unavailable, leg_4_cli_deny" of "TestOnlyTheCreatorAnswersAndNobodyMeansNo" passed
    And RECORD's row for "DH-E-HUMAN-2" reads evidence "real-model", result "passed"
    And RECORD's row for "DH-E-BOOT-2" reads evidence "no-model", result "passed"
    And the run logged the scratch home's entries before removal

  @TC-17b @TC-18b @proof:golden
  Scenario: Guarded batch refuses before entry
    Given the committed records-only fixture tree "testdata/entry/m3/m2_open"
    And run is the guarded batch for story "harness:DSH-M3" stage "DH-S-21" on the WSL lane
    When the test takes gs from run.gates over that tree and runs gs[0]
    Then gs[0] is the "entry" gate
    And the call returns a non-nil error naming "DH-S-17" and "M2 reached"
    And its output equals "tools/harness-gate/testdata/guarded/m3_refused.golden"
    And running every gate stops after "entry", so "require", "inputs", "build", "preflight" and "scenarios" never start
    Given the committed records-only fixture tree "testdata/entry/m3/m2_closed"
    When the test takes gs from run.gates over that tree and runs gs[0]
    Then the call returns nil, so the refusal is the entry check and not a configuration failure
    And the harness-gate test "TestGuardedM3RefusesBeforeEntry/DH-S-21" passes
