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

- Commands 1 to 3 at `0ae24709`: `s39-0ae2470-measure.out` (progress, with each step's exit code and wall time),
  `s39-0ae2470-plain-json.log`, `s39-0ae2470-forge.log`, and `s39-0ae2470-lanerun.log`.
- Commands 4a and 4b at `0ae24709` were queued but cancelled before they started, once this stage guarded three more
  tests. The guarding commit's run replaces them.
- Re-measure on the guarding commit `b5d95a4961ba52a54b92419dc2eb75c758f75871`, in the clean worktree
  `E:\work\lanes\s39-measure-b5d95a4`, queued under the lane lock at 2026-12-13T21:33Z. It runs command 2 (P-52), then
  4a and 4b with the 18 names, then command 3 (`-timeout 120m`). Logs: `s39-b5d95a4-remeasure.out` (progress),
  `s39-b5d95a4-forge.log`, `s39-b5d95a4-guarded-unset.log`, `s39-b5d95a4-guarded-self.log`, `s39-b5d95a4-self.log`,
  and `s39-b5d95a4-lanerun.log`.
- Planned, not yet confirmed: command 3 at `0ae24709` is to be stopped shortly after it starts. That frees the lane
  lock for the `b5d95a49` run about an hour sooner.
  - The first watcher (`s39-0ae2470-cutself.ps1`, started 21:41Z) was stopped before it acted, at 21:44Z. It would have
    force-killed lanerun itself, bypassing lanerun's cleanup.
  - Its replacement is `s39-0ae2470-cutself2.ps1`, log `s39-0ae2470-cutself2.out`, started 21:44:48Z. It first checks
    that pid 14672 is lanerun 95100's `measure.ps1` pwsh. It polls every 2 s.
  - When `s39-0ae2470-measure.out` shows `start self`, it stops only that pwsh. lanerun then does its own cleanup
    (`holdLane` in `lanerun.go`): it kills the rest of the job-object tree, checks the tree is empty, and only then
    releases the lock.
  - The watcher verifies each step: the pwsh is gone, lanerun is gone, lanerun's log has its `lanerun: exit` line and no
    `tree not emptied`, and `s39-0ae2470-self.log` has no result line. It reports every error and ends
    `status=ok` or `status=failed` with the reason.
  - Command 3 starts within milliseconds of `start self`, so it may run for up to a few seconds before it is stopped.
    The outcome is recorded here once the watcher's log ends.
  - Commands 1 and 2 at `0ae24709` still run to the end. Command 2 there gives P-52's time before this stage's guards.
  - Command 3 at `0ae24709` would duplicate command 3 at `b5d95a49`. With `DSH_GATE_SELF=1`, `requireSelfGate` does not
    skip, so both commits run the same tests and T does not depend on the guards. T is taken at `b5d95a49`.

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
| Command 2 (P-52), root package's `ok` line, and exit code | at most 1200 s, exit 0 | pending: not measured yet. Command 1's partial times estimate it above 1200 s at `0ae24709` (see "Guarding decision"), which is only the provisional reason for the guards. The result is P-52's own `ok` line and exit code at `b5d95a49`, queued |
| Command 3, T from the root package's `ok` line | at most 4400 s keeps `selfTimeout` at 110 min | pending: taken at `b5d95a49` after its 4b (command 3 at `0ae24709` is planned to be stopped, see above); guards do not change T, because the self gate runs every test |
| Command 4a, the guarded tests | each `--- SKIP` naming `DSH_GATE_SELF` | all 18: met at `0dcd1dba`, whose `tools/` and `src/` equal `b5d95a49` (see below); the 15: met earlier at `01cc50f4`. The queued lane-lock 4a at `b5d95a49` repeats it |
| Command 4b, the guarded tests | each `--- PASS`, none `--- SKIP` | all 18: queued at `b5d95a49`, after its command 2 |

Command 4a outcome, all 18 guarded tests with `DSH_GATE_SELF` unset:

- Run at `0dcd1dba` with go1.27.5 (windows/amd64), in this stage's worktree, at 2026-12-13T21:49Z.
  `git diff --quiet b5d95a49 0dcd1dba -- tools/ src/` exits 0, so the package and its tests are those of the guarding
  commit `b5d95a49`.
- The command, with `<guarded>` the anchored alternation of the 18 names in the two tables above:
  `GOWORK=off go -C tools/harness-gate test -count=1 -v -run '<guarded>' .`
- It exits 0 with `ok  github.com/smartpcr/agent-plugin/tools/harness-gate 0.156s` (10 s including the build).
- The log has 18 `=== RUN` lines and 18 `--- SKIP` lines, one per listed test. It has no `--- PASS` or `--- FAIL`.
- Each skip prints `slow gate test: runs only under the self gate (DSH_GATE_SELF=1)`, so each names `DSH_GATE_SELF`.
  The three this stage guards skip at `gates_test.go:314` (`TestFuzzCheckRunsInVetGate`), `gates_test.go:689`
  (`TestCrossCompileRejectsACloudImportBehindNotCgo`) and `gates_test.go:749` (`TestCrossCompileNamesFailingTarget`).
- Log: `E:\work\lanes\s39-0dcd1dba-guarded-unset-fg.log`.
- As below, each test skips at its first line and starts no gate, `go` subprocess or scratch module. So this check ran
  in the iteration and not under the lane lock. 4b, which runs the 18 for real, stays queued under the lock.

Command 4a outcome, the 15 guarded tests with `DSH_GATE_SELF` unset (earlier run):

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

Guarding decision (P-41 (3)). This is a provisional estimate from command 1's log at 2026-12-13T21:27Z, not a
measurement of command 2. It is why the guards were added before command 2 had run. Whether command 2 fits 1200 s, and
whether all three guards are needed, is decided only by command 2's own `ok` line and exit code at `b5d95a49`. The
message of commit `b5d95a49` says command 1 "shows" command 2 runs at least 1831 s. Read that as this estimate.

- Command 1 had finished 97 of the root package's roughly 300 tests. The sum of their `Elapsed` was 1838.67 s.
- Command 1's log has no `pause` or `cont` event, so within that run the root package's tests ran one after another.
- Command 2 skips only `TestBudget*`, `TestStageFailureBeforeReadyReprobesOnce` and `TestRepositoryPassesEveryGate`.
  Of the 97 finished tests, those it skips sum to 7.35 s (`TestBudgetGateClearsOverrides`).
- So, at command 1's times, command 2's root package would spend about 1831.32 s in those tests alone. That is above
  1200 s by 631.32 s, before the remaining ~200 tests are counted.
- This is an estimate. Command 2 is a separate run, with `-p=8` building other packages alongside, a different build
  cache state and a different machine load. Its root-package time can differ from command 1's sum either way.
- Longest first, the three slowest unguarded tests together took 875.45 s in command 1 (358.27 + 260.39 + 256.79). The
  two slowest took 618.66 s, short of the estimated 631.32 s, so the estimate called for three. Measuring command 2 at
  `b5d95a49` decides whether that holds.
- Each of the three spends its time in its own `go` work, not in the shared gate build (see the last paragraph), so
  guarding one removes about its own time and moves no cost to another test.
- If command 2 at `b5d95a49` still exceeds 1200 s, the next candidate is `TestGuardedBuildLoadsReplay`.

The slowest tests command 1 had finished by 2026-12-13T21:36Z (126 tests and subtests, `Elapsed` sum 2407.46 s), with
this stage's three guards shown. The seconds are interim `Elapsed` values from `-json`, at `0ae24709`. Only tests that
spawn `go`, the built gate or a scratch module may be guarded (P-41 (3)). The full elapsed-time listing replaces this
table when command 1 ends.

| Test | File | Interim s | What it spawns | Guarded |
| --- | --- | --- | --- | --- |
| `TestFuzzCheckRunsInVetGate` | `gates_test.go` | 358.27 | the vet gate's `go vet` on a scratch module, with the gate (already built, from `buildGate`) as vet tool | Stage 3.9 |
| `TestCrossCompileNamesFailingTarget` | `gates_test.go` | 260.39 | the cross-compile gate's `go build` for every target on the scratch module `cross-broken` | Stage 3.9 |
| `TestCrossCompileRejectsACloudImportBehindNotCgo` | `gates_test.go` | 256.79 | the cross-compile gate's `go build` for every target on the scratch module `cross-cloud` | Stage 3.9 |
| `TestGuardedBuildLoadsReplay` | `guardedrun_test.go` | 143.03 | `go build` of `dsh` from the repository | no; next candidate |
| `TestM3S21ReadyNamesEachBlocker` | `m3s21close_test.go` | 133.18 | nothing: it calls the gate's `run` in process (`runClosureGate`) over fixture trees | no; not eligible |
| `TestOwnAnalyzersRunInVetGate` | `gates_test.go` | 109.42 | `buildGate` (`go build` of the gate, paid here) and the built gate (`runGate`) on a scratch module | no |
| `TestLanediagKeepsAnOrderDependentDeadlockOwn` | `lanediag_test.go` | 104.42 (FAIL) | `git` and a lane diagnosis over a scratch module | no; failing, see below |
| `TestBrokenBenchFileFailsVet` | `linters_test.go` | 96.87 | the built gate (`runGate`) on a scratch module | no |
| `TestStaticcheckFindingStopsTheGate` | `linters_test.go` | 89.53 | the built gate (`runGate`) on the scratch module `staticcheck-seeded` | no |
| `TestStaticcheckChecksBenchFiles` | `linters_test.go` | 77.56 | the staticcheck gate's `staticcheck` binary on a scratch module | no |
| `TestBrokenE2EFileFailsVet` | `linters_test.go` | 64.18 | the built gate (`runGate`) on a scratch module | no |
| `TestCoverageBinaryIsBounded` | `gates_test.go` | 62.60 | the coverage gate's `go test` on the scratch module `coverage-blocked` | no |

`buildGate` (`gates_test.go:37`) builds the gate once per test binary, so the first caller that runs pays for the
build. In command 1 that was `TestOwnAnalyzersRunInVetGate` (`runGate` at `gates_test.go:251`):
- It ran from 12:57:45 to 12:59:34 (log lines 191 to 194).
- `TestFuzzCheckRunsInVetGate` (`buildGate` at `gates_test.go:328`) ran after it, from 12:59:34 to 13:05:32 (lines 200
  to 203), so the build was already done.
- The earlier `runGate` callers in file order, `TestSeededViolationFailsNamedGate` (line 149) and
  `TestNoExemptionFileIsHonoured` (line 232), are guarded by Stage 1.4 and skip in the plain run.

So guarding `TestFuzzCheckRunsInVetGate` moves no build cost. Its 358.27 s is its own `go vet` work.

A failure in code this stage does not touch, recorded and not investigated (open question):

- Command 1 at `0ae24709`: `--- FAIL: TestLanediagKeepsAnOrderDependentDeadlockOwn (104.42s)`.
- Its log line (`s39-0ae2470-plain-json.log`, line 634 and on) reads `lanediag_test.go:927: seed 1: class file: ...
  run not-load-interrupted`. It wants `class github.com/smartpcr/agent-plugin/src/m/p load` and run `load-interrupted`.
- The test classes a diagnosis by the machine's load, and the machine was heavily loaded. Scenario 1 needs command 2 to
  exit 0 on the final evidence commit, so this stays open until that run.

## ClosureRecord
