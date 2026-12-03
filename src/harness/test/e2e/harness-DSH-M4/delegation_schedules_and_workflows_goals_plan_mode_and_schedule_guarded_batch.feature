@story-harness:DSH-M4 @phase-delegation-schedules-and-workflows @stage-goals-plan-mode-and-schedule-guarded-batch @setup-inline
Feature: Goals, plan mode and the schedule guarded batch
  Plan mode is enforced in the tool executor (DH-D-JOBS-9): every origin of a
  call that may change state is denied plan/read-only, and a command runs only
  under the read-only sandbox clamp. A goal (DH-D-JOBS-7/8) stops for a recorded
  reason that the SDK run result carries (H-4). A schedule occurrence is
  delivered once across the death of the process that sent it; this file only
  rehearses that locally, and DH-E-JOBS-2 acceptance comes from the guarded
  batch, not from this feature.

  Rows tagged @lane-windows run on the win.ps1 lane (this host when it is
  Windows); rows tagged @lane-linux run on the wsl.sh lane: natively on Linux,
  or, from a Windows host, inside WSL. A missing lane fails the row; nothing is
  skipped.

  # proof: in-process; deps: none -- fake resolver
  @DH-T-JOBS-27 @DH-T-JOBS-26 @DH-T-JOBS-28
  Scenario: Plan mode denies effects in the executor
    Given plan mode "enforced" on a live agent whose sandbox resolver is a fake that cannot clamp
    When the model calls "write_file" directly, through `dsh tool call` from a hosted script, and a command that needs write access
    Then all three calls are denied "plan/read-only"
    And neither "write_file" nor the command ran
    And a child the agent creates inherits plan mode "enforced"
    And the child is denied "plan/read-only" for "write_file"
    And the child has no exit tool while its parent has one
    When the same calls run under plan mode "guidance"
    Then none of the three calls is denied
    And "write_file" ran twice and the command once

  # proof: service:linux-wsl; deps: wsl.sh lane and service:windows-host on win.ps1
  @DH-T-JOBS-27
  Scenario Outline: Read-only ceiling holds on real backends
    Given the <lane> lane with plan mode on
    When a command writes into the workspace under the <backend> backend
    Then the write fails on <backend>

    @lane-linux
    Examples: wsl.sh
      | lane   | backend |
      | wsl.sh | bwrap   |

    @lane-windows
    Examples: win.ps1
      | lane    | backend          |
      | win.ps1 | restricted-token |

  # proof: in-process; deps: none
  @DH-T-SDK-11
  Scenario: Goal stops for a recorded reason
    Given an SDK host whose agent arms a goal with a budget of 3 rounds on a fake clock
    When the prompt runs and the rounds run without meeting the goal
    Then exactly 3 rounds run
    And the SDK run result for the prompt carries stop reason "budget"
    And the run result is the last round's turn and answer

  # proof: local rehearsal only (fake SSE model, temp home, any host, no
  # harness-gate guarded run, no evidence RECORD). It is NOT DH-E-JOBS-2
  # acceptance evidence: that is the real scenario
  # (internal/testkit/scenarios/jobs_delivery_scenario_test.go) run through
  # the guarded batch on the Linux lane with a signed-in model.
  @local-rehearsal
  Scenario: Local rehearsal of schedule delivery once across a sender's death
    Given a scratch home and two real dsh processes on it, the first armed to stop after a schedule send
    And a one-shot schedule targets the first process's root session
    And the schedule tables are listed before the fire
    When the schedule falls due and the first process stops after its send
    And the schedule tables are listed after the send
    And the first process is killed
    Then the second process delivers within two wake caps of the first one's death
    And the schedule tables are listed after the delivery
    And the target session's log contains exactly one message from the schedule
    And the delivery table holds exactly one row, the receipt for that message
