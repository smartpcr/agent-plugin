# DH-S-24 evidence

Closure status: open

Evidence record of impl.md DH-S-24 for story `harness:DSH-M4` (implementation-plan Stage 2.6, file
features, task list and loop reminders). The steps are built on branch
`ws/harness-DSH-M4/phase-core-session-and-context-parity-stage-file-features-task-list-and-loop-reminders`
(not merged). DH-S-24 is **not** `built`: the `03730dbc` lanes stopped at gate 2/14 vet (below), no lane has
run on the tree with DH-D-FS-9's line counts, hunk blob and Git-failure fallback, and DH-D-FS-7's
`read_image` `region` waits for the store's crop, so the steps stay unchecked in the implementation plan.

**Kind.** Build, P1. Entry: impl.md DH-S-24 entry line.

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 24.1 | DH-D-FS-5 (C97) `internal/world/fs/observe` | `f55ee919` to `a1cccf3b` | every read logs an observation; the opt-in policy refuses `not-observed` and `changed-since-read` |
| 24.2 | DH-D-FS-7 (C97) `read_image` in `internal/world/fs/tools` | iteration 7/8 diff | `AdmitImage` and `SaveAdmitted` of `storage/attachments`; hidden on a route that does not accept images; `region` waits for the store's crop |
| 24.3 | DH-D-FS-10 (C97) `internal/world/deliver/present`, `internal/tools/prompt/filerefs.go` | iteration 7/8 diff | opt-in `tool.present`; event only for a final, non-error result; guidance only for a carrier that shows links |
| 24.4 | DH-D-FS-9 (C98) `internal/world/fs/changes`, component `fs.changes` | `6f8c5a23`, `631da234`, iteration 7/8 diff | git as a confined helper; turn barrier for a lagging `turn/end`; capture on `fs.BeforeMutation` (only where an ignore rule hid the path at turn start); manifest baseline every turn, used without Git and on any Git failure (reason recorded); line counts; hunks as one `data` blob within `turnDiffBytes`, cited by the event |
| 24.5 | DH-D-TOOLS-7 (C99) repeat guard in `internal/tools` | `185aa57a` to `631da234` | reminder, block and `loop-detected` stop; fails closed when enforcing |
| 24.6 | DH-D-TOOLS-8 (C100) `internal/tools/items/todo`, `ui/toolcard/todo.go` | `4e83b5f5` | `todo/write` fold cleared at `turn/start`; transcript row |

## Scenarios

| Scenario | Variant | Venue | Leg | Environment | Result | Test |
| --- | --- | --- | --- | --- | --- | --- |
| Edit refused without a fresh read | Windows | local | required | dev workstation, `t.TempDir()` | passed | `world/fs/observe` `TestEditRefusedWithoutAFreshRead` |
| Changed files recorded from real Git | Windows | local | required | dev workstation, git on PATH, modernc SQLite | passed | `world/fs/changes` `TestChangedFilesFromRealGitSurviveReopen` |
| Changed files of a real agent turn, lagging `turn/end` | Windows | local | required | dev workstation, git | passed | `agent/driver` `TestTurnRecordsChangedFiles`, `TestTurnChangesSurviveLaggingDelivery` |
| Ignored tool output captured | Windows | local | required | dev workstation, git | passed | `world/fs/changes` `TestCaptureListsIgnoredToolOutput` |
| Snapshot stays authoritative for covered paths (shell then file tool) | Windows | local | required | dev workstation, git | passed | `world/fs/changes` `TestCaptureKeepsTheSnapshotOfCoveredPaths` |
| Changed files from a manifest without Git, survives reopen | Windows | local | required | dev workstation, modernc SQLite | passed | `world/fs/changes` `TestChangedFilesFromAManifestWithoutGit` |
| Hunks blob read back after a store reopen | Windows | local | required | dev workstation, git, modernc SQLite, blob store on the temp home | passed | `world/fs/changes` `TestChangedFilesFromRealGitSurviveReopen` |
| Git failure at turn start or end falls back to the manifest with the reason | Windows | local | required | dev workstation, git, refusing sandbox seam | passed | `world/fs/changes` `TestGitFailureFallsBackToTheManifest` |
| Hunks past `turnDiffBytes` leave files uncompared | Windows | local | required | dev workstation, git, 1 KiB budget | passed | `world/fs/changes` `TestHunksPastTheBudgetLeaveFilesUncompared` |
| Without Git and on a refused `diff-tree`, captured tool changes keep counts and hunks; shell and child-agent changes are `other` and uncompared; survives reopen | Windows | local | required | dev workstation, git, refusing sandbox seam, blob store | passed | `world/fs/changes` `TestFallbackKeepsCapturedComparisonsAndLabels` |
| Fallback hunks count each file's whole patch against `turnDiffBytes`; one byte under keeps the first file and leaves the second uncompared | Windows | local | required | dev workstation, blob store | passed | `world/fs/changes` `TestFallbackHunksCountTheWholePatch` |
| A shell's change before the tool's first mutation keeps the manifest's turn-start status (A stays A, a rewrite with the shell's bytes is not dropped) | Windows | local | required | dev workstation, blob store | passed | `world/fs/changes` `TestFallbackKeepsTheTurnStartStatus` |
| A mode-only change (byte-equal tool rewrite, then `chmod +x`) stays `M` with `old mode`/`new mode` hunks on the fallback | Linux (WSL) | local | required | WSL Ubuntu, go1.27.4, blob store | passed | `world/fs/changes` `TestFallbackKeepsAModeOnlyChange` (skipped on Windows) |
| Lagging end's failed append reported and kept | Windows | local | required | dev workstation | passed | `world/fs/changes` `TestLaggingEndAppendFailureIsReportedAndKept` |
| Repeating agent reminded then stopped | any | local | required | in-process, `testkit/model` | passed | `agent/driver` `TestRepeatGuard*` |
| Task list fold survives reopen | Windows | local | required | modernc SQLite on a temp home | passed | `tools/items/todo` `TestTodoListFoldsRefusesAndSurvivesReopen` |
| `read_image` admission and refusal | Windows | local | required | dev workstation | passed | `world/fs/tools` `TestReadImage*` |
| `present` records only final results | Windows | local | required | dev workstation | passed | `world/deliver/present` `TestPresentRecordsOnlyFinalResults` |
| All rows | Windows | local lane | required | dev workstation, detached worktree, go1.27.4 | failed at gate 2/14 vet (`win-03730db-20261202T1510Z.txt`, sha256 `0D60228B…`); gofmt passed | commit `03730dbc` |
| All rows | Linux (WSL) | local lane | required | Ubuntu-24.04 ext4 clone, go1.27.4 | failed at gate 2/14 vet (`wsl-03730db-20261202T1511Z.txt`, sha256 `1D39F513…`); release rehearsal passed (`…-rehearse.txt`, `14455807…`) | commit `03730dbc` |
| All rows | macOS | | required | | not run (macos-return-stage) | |

## Lane findings at `03730dbc`

Records in `docs/stories/harness-DSH-M1/evidence/runs/`. The vet gate's own analyzers flagged:

- This stage, fixed in the next commit: `tools/guard/repeat/repeat.go:291` unchecked type assertion
  (DH-ADR-TOOLCHAIN-8); `agent/driver/changes_test.go:77,142` `time.Sleep` polling (QG-4), now waiting on a
  `session.Committed` signal. `go vet -vettool=<harness-gate>` with `HARNESS_GATE_VETTOOL=1` and tags none,
  `replay,scenario,bench` and `e2e` passes on every package this stage changed.
- Base (on `origin/main`): `delegate/subagent/inherit_test.go:186,191`, `local_test.go:467` (QG-5, #438);
  `ui/menu/context_scenario_test.go:98,237`, `ui/kit/dock/panes_scenario_test.go:334,364` (QG-4, #440).
  Until a base fix merges, no lane of this branch passes gate 2.

## Package checks

Run from the worktree root with go1.27.4 on Windows, on the tree of iteration 11 (after the `dd168a51` base merge):

| Command | Result |
| --- | --- |
| `go -C src/harness build ./...` | passed |
| `go -C src/harness test -race ./internal/world/fs/changes ./internal/agent/driver` (iteration 11) | passed |
| `go -C src/harness test -race ./internal/world/fs/changes ./internal/agent/driver` (iteration 12) | passed |
| `go -C src/harness test ./internal/world/fs/... ./internal/storage/... ./internal/boot/catalog ./internal/session/store/allevents ./internal/world/deliver/present ./internal/tools/...` (iteration 12) | failed: only allevents `TestInventory` on `agent/inbox/spliced` (base; separate repair workstream) |
| `go -C src/harness test -race ./internal/world/fs/changes ./internal/agent/driver` (iteration 13) | passed |
| same wider set (iteration 13) | failed: only allevents `TestInventory` on `agent/inbox/spliced` (base) |
| `go -C src/harness test -race ./internal/world/fs/changes ./internal/agent/driver` (iteration 14, Windows) | passed |
| `go test ./internal/world/fs/changes` in WSL on the worktree (iteration 14) | passed |
| `go -C src/harness test ./internal/world/fs/... ./internal/agent/driver ./internal/boot/catalog ./internal/storage/...` (iteration 11) | passed |
| `go vet -vettool=<harness-gate>` (`HARNESS_GATE_VETTOOL=1`; tags none, `replay,scenario,bench`, `e2e`) on `world/fs/changes`, `agent/driver` (iteration 11) | passed |
| `go -C src/harness test ./internal/tools/... ./internal/agent/driver ./internal/world/fs/... ./internal/world/deliver/... ./internal/boot/catalog ./internal/ui/toolcard` | passed |
| `go -C src/harness test -race ./internal/world/fs/changes ./internal/world/fs/tools ./internal/agent/driver ./internal/world/deliver/present ./internal/tools/core ./internal/tools/items/todo` | passed |
| `go -C src/harness test ./internal/boot/profile` | failed: `TestBuiltinProfilesCompose` (`ui.menu` provides `ui.menu.registry` undeclared; base, #440) |
| `go -C src/harness test ./internal/ui/msg` | failed: `TestEveryKeyHasBothLanguages` (gallery keys; base) |
| `go -C src/harness test ./internal/session/store/allevents` | failed: `TestInventory` only on `agent/inbox/spliced` (base; separate repair workstream) |
| `go -C src/harness test ./internal/boot/builtin` | failed: `TestReleaseStorage6Seed` only (base fixture) |
| `go -C src/harness test ./internal/archtest` | failed: `TestNoHTTPClientOutsideEgress`, `TestEgressCensus`, `TestNoSetenvOutsideTheStarter` only (base) |

## Known failures outside this stage

`session/store/allevents` `TestInventory` (`agent/inbox/spliced`, a separate repair workstream);
`archtest` `TestNoHTTPClientOutsideEgress`, `TestEgressCensus`, `TestNoSetenvOutsideTheStarter`;
`boot/builtin` `TestReleaseStorage6Seed` (its `pixel.png` fixture). All fail on the base as well.
