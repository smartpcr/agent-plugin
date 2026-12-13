# DH-S-50 evidence

Closure status: open

Evidence record of [impl.md DH-S-50](../../../harness/impl.md#dh-s-50), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2: no step is built, no scenario has run, and nothing below is a record of a run. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 50.1 | DH-D-HOST-6 |  |  |
| 50.2 | DH-D-UICORE-9 |  |  |
| 50.3 | DH-D-VIEW-9 |  |  |
| 50.4 | DH-D-STORE-9 |  |  |
| 50.5 | DH-D-STORE-10 |  |  |
| 50.6 | DH-D-HOST-9 |  |  |
| 50.7 | DH-D-CLI-8, DH-D-WEBAPP-10 |  |  |
| 50.8 | DH-D-HUMAN-10, DH-D-UISIDE-9 |  |  |
| 50.9 | DH-D-WEBAPP-5, DH-D-WEBAPP-1 |  |  |

## Scenarios

A `later` row is authored by this stage and runs at its DH-S-58 step; its result is recorded in [DH-S-58.md](DH-S-58.md).

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-STORE-3 | 50.9 | -- | guarded |  |  | pending |  |  |  |
| DH-E-STORE-4 | 50.9 | -- | guarded |  |  | pending |  |  |  |
| DH-E-VIEW-4 | 50.9 | -- | guarded |  |  | pending |  |  |  |
| DH-E-ELECTRONUPDATER-2 | 50.9 | -- | guarded |  |  | pending |  |  |  |
| DH-E-WEBAPP-3 | 50.9 | -- | guarded |  |  | pending |  |  |  |
| DH-E-HOST-3 | 58.2 | -- | later |  |  | pending |  |  |  |
| DH-E-UISET-2 | 58.2 | -- | later |  |  | pending |  |  |  |
| DH-E-HUMAN-5 | 58.2 | -- | later |  |  | pending |  |  |  |
| DH-E-ELECTRONUPDATER-1 | 58.2 | -- | later |  |  | pending |  |  |  |
| DH-E-HOST-5 | 58.3 | -- | later |  |  | pending |  |  |  |
| DH-E-UISIDE-4 | 58.3 | -- | later |  |  | pending |  |  |  |
| DH-E-UICHAT-6 | 58.3 | -- | later |  |  | pending |  |  |  |
| DH-E-HOST-10 | 58.18 | -- | later |  |  | pending |  |  |  |
| DH-E-HOST-12 | 58.18 | -- | later |  |  | pending |  |  |  |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## Evidence record (impl.md sec. 7.3)

### Exact tests and commands

Gate test timing of `tools/harness-gate` (implementation-plan Stage 3.9; P-41 (3), (6), (7); P-52).

P-41 (6) check, on this stage's branch from `main` at `0ae247097a05a344853cc3a89de9717be9196940`:

- `git merge-base --is-ancestor b5ac8439 HEAD` exits 0: Stage 1.4's squash commit
  `b5ac84396f3245633546cd3ba1b2888e7f41f247` ("[impl] Main Catalogue and Persisted Notes Repair (#680)") is an ancestor.
- P-41 (1) is present: `tools/harness-gate/gates.go` declares `SelfGateEnv = "DSH_GATE_SELF"`, and the `self` gate's
  `go test` runs with `c.env(SelfGateEnv+"=1")`.
- P-41 (2) is present: `tools/harness-gate/selfgate_test.go` declares `requireSelfGate(t *testing.T)`, which calls
  `t.Skipf` naming `DSH_GATE_SELF` unless that variable is `1`.
- This stage edits neither. The `selfTimeout` Stage 1.4 left is `110 * time.Minute`, from T = 4108.394 s at `e1da8767`.

Measurement commands, run once each in this order on the shared Windows lane machine, in a fresh clean `git worktree` of
`0ae24709` under the lane lock (`harness-gate lanerun --lock C:\ProgramData\dsh-lanes\lanes.lock`), with
`GOTOOLCHAIN=go1.27.5` (the floor of `src/harness/go.mod`, as `win.ps1` selects it):

1. P-41 (3) listing, `DSH_GATE_SELF` unset:
   `GOWORK=off go -C tools/harness-gate test -count=1 -json -timeout 120m -skip '^TestRepositoryPassesEveryGate$' .`
2. Forge's per-iteration command (P-52), `DSH_GATE_SELF` unset:
   `GOWORK=off go -C tools/harness-gate test -count=1 -timeout 30m -p=8 -skip '^(TestBudget|TestStageFailureBeforeReadyReprobesOnce$|TestRepositoryPassesEveryGate$)' ./...`
3. P-41 (7) self-gate time T:
   `DSH_GATE_SELF=1 GOWORK=off go -C tools/harness-gate test -tags= -count=1 -timeout 120m -skip '^TestRepositoryPassesEveryGate$' ./...`
4. Guarded-test contract, run as two commands, where `<guarded>` is the anchored alternation
   `^(<name>|<name>|...)$` of the guarded tests below:
   - 4a, `DSH_GATE_SELF` unset (each test must report `--- SKIP` naming `DSH_GATE_SELF`):
     `GOWORK=off go -C tools/harness-gate test -count=1 -v -run '<guarded>' .`
   - 4b, `DSH_GATE_SELF=1` (each must report `--- PASS`, none `--- SKIP`):
     `DSH_GATE_SELF=1 GOWORK=off go -C tools/harness-gate test -count=1 -v -timeout 120m -run '<guarded>' .`

   4b adds `-timeout 120m`, the bound of commands 1 and 3. Without it `go test` applies its default of 10 minutes, and
   the 15 guarded tests run back to back cannot finish in that: P-41's facts record one root-package test at 364 s on
   this machine, and Stage 1.4's T was 4108.394 s. 4a needs no timeout because every test skips at once. The `-timeout` flag changes only the
   package's deadline. It changes no test or assertion, and the test names and `--- PASS` / `--- SKIP` lines are the
   same with or without it.

Tests that call `requireSelfGate(t)` as their first line at `0ae24709`, all guarded by Stage 1.4 (P-41 (3)); found by
listing the call sites in the root package's `_test.go` files. `TestRequireSelfGateSkipsOutsideTheSelfGate`
(`selfgate_test.go`) calls it only inside its subtests to test the helper, so it is not a guarded test.

| Test | File | Guarded by |
| --- | --- | --- |
| `TestSeededViolationFailsNamedGate` | `gates_test.go` | Stage 1.4 |
| `TestCoverageMergesChildProcesses` | `gates_test.go` | Stage 1.4 |
| `TestNoExemptionFileIsHonoured` | `gates_test.go` | Stage 1.4 |
| `TestLayerTaggedTestsAreExcludedFromDefaultGate` | `gates_test.go` | Stage 1.4 |
| `TestCrossCompileBuildsSixTargets` | `gates_test.go` | Stage 1.4 |
| `TestCrossCompileRejectsAHiddenCgoDependency` | `gates_test.go` | Stage 1.4 |
| `TestModulesGatePassesOnRepository` | `modules_gate_test.go` | Stage 1.4 |
| `TestModulesGateNamesRM4` | `modules_gate_test.go` | Stage 1.4 |
| `TestRehearseSnapshotSixArchives` | `rehearse_test.go` | Stage 1.4 |
| `TestS48RunnerAdmitsItsOwnStageRequirement` | `s48run_test.go` | Stage 1.4 |
| `TestScenarioGatesRunThePlan` | `scenariorun_test.go` | Stage 1.4 |
| `TestScenarioGatesS17OrderAndRecordedLeg` | `scenariorun_test.go` | Stage 1.4 |
| `TestVariantRunS18Handoff` | `scenariorun_test.go` | Stage 1.4 |
| `TestTraceGateRunsTraceTests` | `tracetests_test.go` | Stage 1.4 |
| `TestVetGateHonoursTheBaselineOnlyForKnownFindings` | `vetbaseline_test.go` | Stage 1.4 |

The measured times, the plain run's root-package time, T, the resulting `selfTimeout` and the contract outcomes are
added under Results when the runs end.

## ClosureRecord
