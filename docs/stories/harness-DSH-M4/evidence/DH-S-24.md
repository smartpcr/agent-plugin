# DH-S-24 evidence

Closure status: open

Evidence record of impl.md DH-S-24 for story `harness:DSH-M4` (implementation-plan Stage 2.6, file
features, task list and loop reminders). The steps are built on branch
`ws/harness-DSH-M4/phase-core-session-and-context-parity-stage-file-features-task-list-and-loop-reminders`
(not merged). DH-S-24 is **not** `built`: the gate lanes have not run on the evidence commit, and parts of
DH-D-FS-7 and DH-D-FS-9 listed below are still to come.

**Kind.** Build, P1. Entry: impl.md DH-S-24 entry line.

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 24.1 | DH-D-FS-5 (C97) `internal/world/fs/observe` | `f55ee919` to `a1cccf3b` | every read logs an observation; the opt-in policy refuses `not-observed` and `changed-since-read` |
| 24.2 | DH-D-FS-7 (C97) `read_image` in `internal/world/fs/tools` | iteration 7/8 diff | `AdmitImage` and `SaveAdmitted` of `storage/attachments`; hidden on a route that does not accept images; `region` waits for the store's crop |
| 24.3 | DH-D-FS-10 (C97) `internal/world/deliver/present`, `internal/tools/prompt/filerefs.go` | iteration 7/8 diff | opt-in `tool.present`; event only for a final, non-error result; guidance only for a carrier that shows links |
| 24.4 | DH-D-FS-9 (C98) `internal/world/fs/changes`, component `fs.changes` | `6f8c5a23`, `631da234`, iteration 7/8 diff | git as a confined helper; turn barrier for a lagging `turn/end`; capture on `fs.BeforeMutation`; line counts, hunks and the manifest still to come |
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
| Lagging end's failed append reported and kept | Windows | local | required | dev workstation | passed | `world/fs/changes` `TestLaggingEndAppendFailureIsReportedAndKept` |
| Repeating agent reminded then stopped | any | local | required | in-process, `testkit/model` | passed | `agent/driver` `TestRepeatGuard*` |
| Task list fold survives reopen | Windows | local | required | modernc SQLite on a temp home | passed | `tools/items/todo` `TestTodoListFoldsRefusesAndSurvivesReopen` |
| `read_image` admission and refusal | Windows | local | required | dev workstation | passed | `world/fs/tools` `TestReadImage*` |
| `present` records only final results | Windows | local | required | dev workstation | passed | `world/deliver/present` `TestPresentRecordsOnlyFinalResults` |
| All rows | Windows, Linux (WSL) | local lane | required | | not run (lanes start on the evidence commit only) | |
| All rows | macOS | | required | | not run (macos-return-stage) | |

## Known failures outside this stage

`session/store/allevents` `TestInventory` (`agent/inbox/spliced`, a separate repair workstream);
`archtest` `TestNoHTTPClientOutsideEgress`, `TestEgressCensus`, `TestNoSetenvOutsideTheStarter`;
`boot/builtin` `TestReleaseStorage6Seed` (its `pixel.png` fixture). All fail on the base as well.
