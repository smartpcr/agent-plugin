@story-harness:DSH-M3 @phase-dh-s-19-routes-access-event-stream-and-conversation-api @stage-guarded-shared-machine-state-scenario @setup-compose
Feature: Guarded shared machine state scenario (DH-S-19 Stage 2.11)
  DH-E-STORAGE-1 runs a web host A and a command-line process B on one scratch
  home: A adds workspace w1 over HTTP, B runs a real-model turn in it, A
  archives with stop=1 and unarchives, and both processes must agree on the
  registry afterwards. It is a guarded scenario: the harness-gate guarded batch
  runs it only after the M3 entry check passes and after the M2 signed-in route
  preflight answered a real prompt on claude-code. The batch's entry refusal is
  proved against committed records-only fixture trees and a committed golden.

  # Gate variant: everything the guarded batch decides about STORAGE-1 before a
  # model is reached runs on every host, with no key and no sign-in.
  @TC-07b @DH-E-STORAGE-1 @proof:service:linux-scratch-home
  Scenario: STORAGE-1 is planned behind the Claude Code preflight and never skips
    Given the guarded batch for story "harness:DSH-M3" stage "DH-S-19" on the WSL lane
    Then its gates run in the order "entry, require, inputs, build, preflight, scenarios"
    And DH-E-STORAGE-1 needs the "claude-session" sign-in and the "claude-code" route preflight
    And the route preflight reads "DSH_SCENARIO_CLAUDE_CODE_MODEL, DSH_SCENARIO_PREFLIGHT_LAYER, DSH_SCENARIO_PREFLIGHT_PROMPT"
    And the harness-gate test "TestGuardedPreflightGatesStorage1" passes: a failing or skipped preflight starts no scenario
    When DH-E-STORAGE-1 is required with no built dsh and none of its inputs
    Then the scenario fails "required scenario skipped" naming "DSH_SCENARIO_STORAGE1_LAYER", "DSH_SCENARIO_STORAGE1_LONG_PROMPT", "DSH_SCENARIO_STORAGE1_LIST" and "DSH_SCENARIO_WEB_ARGS"
    And its report row reads "failed", never "skipped"
    And the scenario's credential and visibility checks pass without a model

  # Ephemeral variant (service:linux-scratch-home provisioned in-process): one
  # SQLite home in the test's temp tree opened by two store instances, A serving
  # the shipped workspaces routes on IPv4 loopback and B running its own agent
  # on a replay route. It runs on every host and checks the machine-state
  # contract the two processes share (lease, archive marks, registry revision,
  # stop=1). It is a supporting check, tagged @supports and not
  # @DH-E-STORAGE-1: both processes run in one OS process on a replay model, so
  # it never stands in for the two-process, real-model proof. Only the guarded
  # lab scenario below is DH-E-STORAGE-1's evidence.
  #
  # Known open item, tagged @pending-impl: B's turn cannot end on A's stop=1
  # mark until the B-side GuardSteps stop or mark watcher (DH-D-STORAGE-7)
  # lands. Nothing in B acts on A's mark today, so the strict step "B's turn
  # ends cancelled within one refresh" fails by design, and its "control:" line
  # names the gap. The gate suite excludes @pending-impl (tags
  # "~@pending-impl"), so the scenario is not a required PASS in the
  # guarded-shared-state or guarded_shared_state jobs. Its result is recorded
  # as open, never as passed. When DH-D-STORAGE-7 merges, remove the tag and
  # put the scenario back in both required-PASS lists.
  @TC-07b @supports:DH-E-STORAGE-1 @proof:service:linux-scratch-home @pending-impl @open:DH-D-STORAGE-7
  Scenario: Web host and command line share machine state on an ephemeral scratch home
    Given an ephemeral scratch home opened by web host A and command-line process B, each through its own store instance
    And B has started session "s1" in folder "w1" on a replay route, its first turn answered
    When A adds workspace "w1" with POST /workspaces adopt=true
    Then B's own registry lists it with "s1" in it within 2 seconds of A's answer
    When B runs a long turn in "s1"
    And A archives "s1" without stop
    Then A answers 409 naming B's lease and both processes read "s1" unarchived
    When A archives "s1" with "stop=1"
    Then A answers 204 and both processes read "s1" archived
    And B's turn ends cancelled within one refresh, with no model request after the archive
    When A unarchives "s1"
    Then A answers 204, both processes read "s1" unarchived and B's next turn in it is answered
    And A's GET /workspaces and B's registry both show "w1" with "s1" in it unarchived
    And after cleanup the scratch home is gone

  # Supporting check for what follows the stop. The scenario above stays strict
  # and stays open (@pending-impl, outside the gate suite) until B acts on A's
  # mark by itself. Today only the web host reads archive marks; see that
  # scenario's "control:" line. Here B
  # stops its own turn explicitly once it reads the mark, as DH-D-STORAGE-7 has
  # the lease holder do, so unarchive, the registry agreement and cleanup are
  # proved on their own. It never counts as the cancellation proof.
  @TC-07b @supports:DH-E-STORAGE-1 @proof:service:linux-scratch-home
  Scenario: Machine state survives unarchive after B stops its own turn on the archive mark
    Given an ephemeral scratch home opened by web host A and command-line process B, each through its own store instance
    And B has started session "s1" in folder "w1" on a replay route, its first turn answered
    When A adds workspace "w1" with POST /workspaces adopt=true
    Then B's own registry lists it with "s1" in it within 2 seconds of A's answer
    When B runs a long turn in "s1"
    And A archives "s1" with "stop=1"
    Then A answers 204 and both processes read "s1" archived
    When B reads the archive mark of "s1" and stops its own turn
    Then B's turn ends cancelled within one refresh, with no model request after the archive
    When A unarchives "s1"
    Then A answers 204, both processes read "s1" unarchived and B's next turn in it is answered
    And A's GET /workspaces and B's registry both show "w1" with "s1" in it unarchived
    And after cleanup the scratch home is gone

  # The real-model DH-E-STORAGE-1 needs a Linux scratch home under WSL and the
  # tester's own Claude Code sign-in (a personal credential no gate host holds),
  # and a replay run never counts. It runs only through the guarded batch, so the
  # M3 entry check, the lane's ext4 and sandbox preflight and the Claude Code
  # route preflight all come first. It is selected only with DSH_E2E_LAB=wsl (the
  # lab-wsl-storage1 job of
  # .github/workflows/e2e-dh-s-19-routes-access-event-stream-and-conversation-api.yml
  # and the lab_wsl_storage1 job of
  # test/e2e/dh-s-19-routes-access-event-stream-and-conversation-api/azure-pipeline.yml);
  # selected, a missing input fails it and nothing skips. Off the lab it is not
  # run, and the suite says so; it is never reported as passed.
  @TC-07b @DH-E-STORAGE-1 @proof:service:linux-scratch-home @proof:service:model-route-claude-code @setup-lab-wsl-claude-code
  Scenario: Web host and command line share machine state
    Given the WSL lane machine with the tester's Claude Code sign-in, providing DSH_SCENARIO_STORAGE1_LAYER, DSH_SCENARIO_STORAGE1_LONG_PROMPT, DSH_SCENARIO_STORAGE1_LIST, DSH_SCENARIO_WEB_ARGS, DSH_SCENARIO_CLAUDE_CODE_MODEL, DSH_SCENARIO_PREFLIGHT_LAYER and DSH_SCENARIO_PREFLIGHT_PROMPT
    And the lane's checks and guarded preflight passed on a clean checkout: wsl.sh --guarded-preflight
    When the guarded batch runs: harness-gate guarded --lane wsl --story "harness:DSH-M3" --stage "DH-S-19" --evidence RECORD
    Then it exits 0 and RECORD shows the gates "entry, require, inputs, build, preflight, scenarios" in that order
    And RECORD's row for "DH-E-STORAGE-1" reads "passed"
    And the run logged both processes' views of the registry and that the home is gone after cleanup

  @TC-07b @DH-E-STORAGE-1 @proof:golden
  Scenario: Guarded batch refuses to start before entry
    Given the committed records-only fixture tree "testdata/entry/m3/m2_open"
    And run is the guarded batch for story "harness:DSH-M3" stage "DH-S-19" on the WSL lane
    When the test takes gs from run.gates over that tree and runs gs[0]
    Then gs[0] is the "entry" gate
    And the call returns an error naming "DH-S-17" and "M2 reached"
    And its output equals "tools/harness-gate/testdata/guarded/m3_refused.golden"
    And running every gate stops after "entry", so "require", "inputs", "build", "preflight" and "scenarios" never start
    Given the committed records-only fixture tree "testdata/entry/m3/m2_closed"
    When the test takes gs from run.gates over that tree and runs gs[0]
    Then the call returns nil, so the refusal is the entry check and not a configuration failure
    And the harness-gate test "TestGuardedM3RefusesBeforeEntry" passes
