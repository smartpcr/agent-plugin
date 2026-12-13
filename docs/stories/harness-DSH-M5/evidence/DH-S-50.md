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

Tests this stage guards, by adding `requireSelfGate(t)` as their first line and changing nothing else (P-41 (3)). They
are not in the code at `0ae24709`, so commands 1 to 4 there run them. The reasons are under "Guarding decision" below.
Commands 4a and 4b on the re-measure commit use all 18 names.

| Test | File | Guarded by |
| --- | --- | --- |
| `TestFuzzCheckRunsInVetGate` | `gates_test.go` | Stage 3.9 |
| `TestCrossCompileNamesFailingTarget` | `gates_test.go` | Stage 3.9 |
| `TestCrossCompileRejectsACloudImportBehindNotCgo` | `gates_test.go` | Stage 3.9 |

### Results

Measured commit: `0ae247097a05a344853cc3a89de9717be9196940`, go1.27.5 (windows/amd64), on the shared Windows lane
machine. The runs started at 2026-12-13T20:54:38Z under the lane lock. About 20 other workstreams' gate processes were
running on the machine at the start. Logs (outside the repository, in `E:\work\lanes\`):

- Commands 1 to 3: `s39-0ae2470-measure.out` (progress, with each step's exit code and wall time),
  `s39-0ae2470-plain-json.log`, `s39-0ae2470-forge.log`, `s39-0ae2470-self.log`, and `s39-0ae2470-lanerun.log`.
- Commands 4a and 4b at `0ae24709` were queued but cancelled before they started, once this stage guarded three more
  tests. The guarding commit's run replaces them.
- Re-measure on the guarding commit `b5d95a4961ba52a54b92419dc2eb75c758f75871`, in the clean worktree
  `E:\work\lanes\s39-measure-b5d95a4`, queued under the lane lock at 2026-12-13T21:33Z. It runs command 2 (P-52), then
  4a and 4b with the 18 names, then command 3 (`-timeout 120m`). Logs: `s39-b5d95a4-remeasure.out` (progress),
  `s39-b5d95a4-forge.log`, `s39-b5d95a4-guarded-unset.log`, `s39-b5d95a4-guarded-self.log`, `s39-b5d95a4-self.log`,
  and `s39-b5d95a4-lanerun.log`.

Results that are final now:

- The bound Stage 1.4 left (P-41 (7); the last clause of the scenario "The self gate fits its own bound"):
  - Stage 1.4's T = 4108.394 s, so 1.5 x T = 6162.591 s = 102.71 min.
  - The smallest whole multiple of 10 minutes at least that is 110 min.
  - `selfTimeout` at `0ae24709` is `110 * time.Minute`, so it is at least that bound.
- The two thresholds this stage's T is judged by are the same number:
  - Raise rule: `selfTimeout` stays 110 min while 1.5 x T is at most 6600 s, that is T is at most 4400 s.
  - Scenario bound: two thirds of 110 min is 4400 s.

| Check | Threshold | Result |
| --- | --- | --- |
| Command 2 (P-52), root package's `ok` line, and exit code | at most 1200 s, exit 0 | exceeded at `0ae24709` by the sum below, so guarding is needed; the time is judged again on the guarding commit |
| Command 3, T from the root package's `ok` line | at most 4400 s keeps `selfTimeout` at 110 min | pending: queued at `0ae24709` after its command 2, and at `b5d95a49` after its 4b; guards do not change T, because the self gate runs every test |
| Command 4a, the guarded tests | each `--- SKIP` naming `DSH_GATE_SELF` | the 15: met at `01cc50f4` (see below); all 18: queued at `b5d95a49` |
| Command 4b, the guarded tests | each `--- PASS`, none `--- SKIP` | all 18: queued at `b5d95a49`, after its command 2 |

Command 4a outcome, the 15 guarded tests with `DSH_GATE_SELF` unset:

- Run at `01cc50f424a525caa92b3353b55bde269bbc4f0d` with go1.27.5, in this stage's worktree. That commit differs from
  `0ae24709` only in this record (`git diff --quiet 0ae24709 01cc50f4 -- tools/ src/` exits 0), so the package and its
  tests are the same.
- The command, with `<guarded>` the anchored alternation of the 15 names in the table above:
  `GOWORK=off go -C tools/harness-gate test -count=1 -v -run '<guarded>' .`
- It exits 0 with `ok  github.com/smartpcr/agent-plugin/tools/harness-gate 0.175s` (27 s including the build).
- The log has 15 `=== RUN` lines and 15 `--- SKIP` lines, one per listed test, and no `--- PASS` or `--- FAIL`.
- Each skip prints `slow gate test: runs only under the self gate (DSH_GATE_SELF=1)` (for example `gates_test.go:137`
  for `TestSeededViolationFailsNamedGate`), so each names `DSH_GATE_SELF`.
- Log: `E:\work\lanes\s39-01cc50f4-guarded-unset-fg.log`.
- Each test skips at its first line, so this run starts no gate, `go` subprocess or scratch module. That is why it ran
  in the iteration and not under the lane lock.

Guarding decision (P-41 (3)), from command 1's log at 2026-12-13T21:27Z:

- Command 1 had finished 97 of the root package's roughly 300 tests. The sum of their `Elapsed` was 1838.67 s.
- Command 1's log has no `pause` or `cont` event, so no root-package test runs in parallel. The package's time is
  therefore at least the sum of its tests' `Elapsed`.
- Command 2 skips only `TestBudget*`, `TestStageFailureBeforeReadyReprobesOnce` and `TestRepositoryPassesEveryGate`.
  Of the 97 finished tests, those it skips sum to 7.35 s (`TestBudgetGateClearsOverrides`).
- So command 2's root package runs at least 1831.32 s of these tests alone. That is more than 1200 s, so P-41 (3) applies.
  At least 631.32 s must be guarded away, plus whatever the remaining ~200 tests add.
- Longest first, the three slowest tests in the table below together took 875.45 s (358.27 + 260.39 + 256.79). The two
  slowest took 618.66 s, which is less than 631.32 s, so all three are needed.
- This stage guards those three. Both cross-compile tests call `crossCompileGate` directly, not `buildGate`, so guarding
  them removes their whole time. `TestFuzzCheckRunsInVetGate` saves less than its 358.27 s, because the gate build it
  paid for moves to the next `buildGate` caller (see the last paragraph).
- Whether a fourth test is needed is decided from command 1's full listing and the re-measure on the guarding commit.
  The next candidate is `TestGuardedBuildLoadsReplay`.

The slowest unguarded tests command 1 had finished by 21:27Z. The seconds are interim `Elapsed` values from `-json`, at
`0ae24709`. Each test spawns `go` or the built gate, most of them on a scratch module, so each may be guarded. The full
elapsed-time listing replaces this table when command 1 ends.

| Test | File | Interim s | What it spawns |
| --- | --- | --- | --- |
| `TestFuzzCheckRunsInVetGate` | `gates_test.go` | 358.27 | `buildGate` (`go build` of the gate) and the vet gate's `go vet` on a scratch module |
| `TestCrossCompileNamesFailingTarget` | `gates_test.go` | 260.39 | the cross-compile gate's `go build` for every target on the scratch module `cross-broken` |
| `TestCrossCompileRejectsACloudImportBehindNotCgo` | `gates_test.go` | 256.79 | the cross-compile gate's `go build` for every target on the scratch module `cross-cloud` |
| `TestGuardedBuildLoadsReplay` | `guardedrun_test.go` | 143.03 | `go build` of `dsh` from the repository |
| `TestOwnAnalyzersRunInVetGate` | `gates_test.go` | 109.42 | the built gate (`runGate`) on a scratch module |
| `TestCoverageBinaryIsBounded` | `gates_test.go` | 62.60 | the coverage gate's `go test` on the scratch module `coverage-blocked` |

`buildGate` builds the gate once per test binary, so whichever caller runs first also pays for the build. If one of
these tests is guarded, the build moves to the next caller. The re-measure on the guarding commit therefore decides
whether one more test is needed.

A failure in code this stage does not touch, recorded and not investigated (open question):

- Command 1 at `0ae24709`: `--- FAIL: TestLanediagKeepsAnOrderDependentDeadlockOwn (104.42s)`.
- Its log line (`s39-0ae2470-plain-json.log`, line 634 and on) reads `lanediag_test.go:927: seed 1: class file: ...
  run not-load-interrupted`. It wants `class github.com/smartpcr/agent-plugin/src/m/p load` and run `load-interrupted`.
- The test classes a diagnosis by the machine's load, and the machine was heavily loaded. Scenario 1 needs command 2 to
  exit 0 on the final evidence commit, so this stays open until that run.

## ClosureRecord
