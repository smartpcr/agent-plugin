# DH-S-31 evidence

Closure status: open

Evidence record of impl.md DH-S-31 for story `harness:DSH-M4` (implementation-plan Stage 4.5, foreground
workflows, C129). The four steps are built on branch
`ws/harness-DSH-M4/phase-delegation-schedules-and-workflows-stage-foreground-workflows` (not merged).
DH-S-31 is **not** `built` yet: the gate lanes (`tools/harness-gate/lanes/win.ps1`, `wsl.sh`) have not run on
the evidence commit. Iteration 7 added the rest:

- The scenario tests of `DH-E-PTC-1` and `DH-E-PTC-5` are authored in
  `src/harness/internal/testkit/scenarios/workflow_scenario_test.go` (build tag `scenario`). The acceptance index
  records them as authored in DH-S-31. They run in DH-S-32 (`claude-session`).
- The two-member cancellation check was observed against the real `dsh` binary (register below).

`test/harness/acceptance-index.yaml` keeps `stage-status` `DH-S-31: open` until the lanes have run.

**Kind.** Build, P1. Entry: impl.md DH-S-31 entry line (DH-S-26, DH-S-29 and DH-S-13 built).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 31.1 | DH-D-PTC-2 supervised, sandboxed run with a stop ladder; the token is revoked on every ending (INV-11) | `a1fb13aa` + iteration 6 | `delegate/workflow/engine` (`engine.go`, `process.go`, `supervisor.go`, `component.go`) |
| 31.2 | DH-D-PTC-3 `workflow.runs` fold, projection, narration, honest end | `a1fb13aa` + iteration 6 | `delegate/workflow` (`events.go`, `fold.go`), `engine/resume.go` |
| 31.3 | DH-D-PTC-4 `workflow` tool, one bounded result, no `run_in_background` | `a1fb13aa` | `delegate/workflow/tools/tools.go`, `testdata/workflow/schema.golden` |
| 31.4 | DH-D-PTC-5 `workflow_agent` members with the run's owner and lineage | `a1fb13aa` + iteration 6 | `engine/member.go`, `tools/agent.go`. Iteration 6: member-start is flushed before the child exists; run-end waits for the last member-end; a member-end recording failure is reported. Iteration 7: run-end waits for an in-flight member-end even past the settle timeout, and its result carries that member-end's recording error |

## Scenarios

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Real `dsh` on a temp home: a script's `dsh tool call` works during the run, and the old token is `tools/token-rejected` after completion and after a stop (TC-17) | Windows | local | required | dev workstation, Windows, go1.27.4, `dsh` built by `testkit/launcher` on a `testkit/temphome` home | iteration 6 (uncommitted) | passed (`delegate/workflow/tools` `TestRealDshTokenRejectedAfterTheRun`, both subtests) | |
| TC-17 real `dsh` | Linux (WSL) | local | required | | | not run (WSL lane not run on the evidence commit) | |
| Two-member workflow cancelled mid-run over the SDK (`session/cancel`) on real `dsh`: no script or member process survives, both child turns are stopped, the old token is `tools/token-rejected`, and the log shows two cancelled member-ends plus run-end `cancelled` with `cleanup.state=complete` | Windows | local (e2e) | required | dev workstation, Windows, go1.27.4, `dsh` built with `testhook`, temp home, fake model route | iteration 7 (uncommitted) | passed (`test/e2e/harness-DSH-M4` `TestE2E_foreground_workflows_two_member_run_cancelled_leaves_no_process_or_token`) | |
| DH-E-PTC-1 | Linux (WSL) | acceptance (DH-S-32) | required | | | authored (`TestRealModelWorkflowLogsEveryMember`; session created in the fixture workspace under `workspace-write`); runs at DH-S-32 | |
| DH-E-PTC-5 | Linux (WSL) | acceptance (DH-S-32) | required | | | authored (`TestScriptCallingModeLoopsFromOneScript`; session in the fixture workspace; the final assistant text must hold exactly one token with digits, written as plain digits and equal to 13 (signed, decimal or affixed numbers such as "-13", "+13", "13.5" and "f13.txt" are rejected), checked by `selfCheckCountOracle`); runs at DH-S-32 | |

## Manual checks register

Every manual check of the stage's steps; a manual check never closes a step (M3-C-7).

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 31.4 | Run a two-member workflow by hand, cancel it mid-run, and record that no process and no call token survives | Seen, Windows: script pid 22468 and member client pids 101272 and 29444 had exited; the old token was rejected (`tools/token-rejected`); run-end `{stop: cancelled, cleanup: complete, members: {cancelled: 2}, agentsStarted: 2}` | engineer agent, driving the real binary through the e2e test above (not a person at a terminal) | iteration 7 (uncommitted, on `a3c5abe0`) | manual |

## Evidence record (impl.md sec. 7.3)

### Source and build identity
Branch head `a3c5abe0` plus the iteration 7 working tree; go1.27.4 windows/amd64. No lane build yet.

### Environment and fixture
Windows development workstation. Processes run under the trusted test sandbox (`trustedSandbox`); no
confined (bwrap) launch has run yet. Temp home from `testkit/temphome`.

### Exact tests and commands
- `go -C src\harness build ./...`: exit 0.
- `go -C src\harness vet ./internal/delegate/workflow/...`: exit 0.
- `go -C src\harness test -race ./internal/delegate/workflow/... ./internal/tools/core/ ./internal/tools/ ./internal/boot/catalog/ ./internal/delegate/subagent/...`: all ok.
- `go -C src\harness vet -tags scenario ./internal/testkit/scenarios/`: exit 0.
- `go -C src\harness test -tags e2e -run TestE2E_foreground_workflows_two_member -v ./test/e2e/harness-DSH-M4/`: PASS.
- Mutation check of TC-17: with both `RevokeScriptEnv` calls removed (the tool's and the pipeline's),
  `TestRealDshTokenRejectedAfterTheRun` fails in both subtests (`tools/unknown-tool` instead of
  `tools/token-rejected`, so the old token still authenticated). With either call in place, it passes.

### Run identifiers
None. No lane run record exists yet. Credential kind: `none` (no model).

### Budget and cancellation tests (exit evidence)
`engine`: `TestPolicyNarrowingCancelsTheRun`, `TestProcessStopKeepsTheEngineGrace`,
`TestStopLadderOrder`, `TestHostingCallEndCancelsRun`, `TestMembersAreAdmittedWithinTheRunsCap`,
`TestConcurrentMembersAreBounded`, `TestStoppingRunEndsItsMembersFirst`, `TestRunEndWaitsForTheLastMemberEnd`,
`TestMemberEndFailureIsReported`. `tools`: `TestResultIsBounded`, `TestStoppedCallCancelsTheRunAndRevokesTheToken`,
`TestStoppedRunDisposesItsMembers`, `TestUnrecordedMemberStartStartsNoChild`, `TestUnrecordedMemberEndIsReported`.

### Open items
The gate lanes on the evidence commit; the `DH-E-PTC-1/5` runs at DH-S-32; a confined (bwrap) launch;
cancellation when a write root is removed. Note: `wire.sdk` binds no agent preset to its sessions, so over the SDK
`workflow.tools` must be mounted at the root (as the e2e does). As a `preset.standard` child it is not in an SDK step.
