# DH-S-31 evidence

Closure status: open

Evidence record of impl.md DH-S-31 for story `harness:DSH-M4` (implementation-plan Stage 4.5, foreground
workflows, C129). The four steps are built on branch
`ws/harness-DSH-M4/phase-delegation-schedules-and-workflows-stage-foreground-workflows` (not merged).
DH-S-31 is **not** `built` yet. Three things are still missing:

- The gate lanes (`tools/harness-gate/lanes/win.ps1`, `wsl.sh`) have not run on the evidence commit.
- The scenario tests of `DH-E-PTC-1` and `DH-E-PTC-5`, which this stage authors and DH-S-32 runs, are not
  written yet.
- The manual check below has not been done.

`test/harness/acceptance-index.yaml` therefore keeps `DH-S-31: []` and `stage-status` `DH-S-31: open`.

**Kind.** Build, P1. Entry: impl.md DH-S-31 entry line (DH-S-26, DH-S-29 and DH-S-13 built).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 31.1 | DH-D-PTC-2 supervised, sandboxed run with a stop ladder; the token is revoked on every ending (INV-11) | `a1fb13aa` + iteration 6 | `delegate/workflow/engine` (`engine.go`, `process.go`, `supervisor.go`, `component.go`) |
| 31.2 | DH-D-PTC-3 `workflow.runs` fold, projection, narration, honest end | `a1fb13aa` + iteration 6 | `delegate/workflow` (`events.go`, `fold.go`), `engine/resume.go` |
| 31.3 | DH-D-PTC-4 `workflow` tool, one bounded result, no `run_in_background` | `a1fb13aa` | `delegate/workflow/tools/tools.go`, `testdata/workflow/schema.golden` |
| 31.4 | DH-D-PTC-5 `workflow_agent` members with the run's owner and lineage | `a1fb13aa` + iteration 6 | `engine/member.go`, `tools/agent.go`. Iteration 6: member-start is flushed before the child exists; run-end waits for the last member-end; a member-end recording failure is reported |

## Scenarios

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Real `dsh` on a temp home: a script's `dsh tool call` works during the run, and the old token is `tools/token-rejected` after completion and after a stop (TC-17) | Windows | local | required | dev workstation, Windows, go1.27.4, `dsh` built by `testkit/launcher` on a `testkit/temphome` home | iteration 6 (uncommitted) | passed (`delegate/workflow/tools` `TestRealDshTokenRejectedAfterTheRun`, both subtests) | |
| TC-17 real `dsh` | Linux (WSL) | local | required | | | not run (WSL lane not run on the evidence commit) | |
| DH-E-PTC-1 | Linux (WSL) | acceptance (DH-S-32) | required | | | not run (scenario test not authored yet) | |
| DH-E-PTC-5 | Linux (WSL) | acceptance (DH-S-32) | required | | | not run (scenario test not authored yet) | |

## Manual checks register

Every manual check of the stage's steps; a manual check never closes a step (M3-C-7).

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 31.4 | Run a two-member workflow by hand, cancel it mid-run, and record that no process and no call token survives | | | | manual |

## Evidence record (impl.md sec. 7.3)

### Source and build identity
Branch head `a1fb13aa` plus the iteration 6 working tree; go1.27.4 windows/amd64. No lane build yet.

### Environment and fixture
Windows development workstation. Processes run under the trusted test sandbox (`trustedSandbox`); no
confined (bwrap) launch has run yet. Temp home from `testkit/temphome`.

### Exact tests and commands
- `go -C src\harness build ./...`: exit 0.
- `go -C src\harness vet ./internal/delegate/workflow/...`: exit 0.
- `go -C src\harness test -race ./internal/delegate/workflow/... ./internal/tools/core/ ./internal/tools/ ./internal/boot/catalog/ ./internal/delegate/subagent/...`: all ok.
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
The gate lanes on the evidence commit; the `DH-E-PTC-1/5` scenario tests; a confined (bwrap) launch;
cancellation when a write root is removed; the manual check.
