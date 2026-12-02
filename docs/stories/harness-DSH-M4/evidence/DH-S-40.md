# DH-S-40 evidence

Closure status: open

Evidence record of impl.md DH-S-40 for story `harness:DSH-M4`. This file holds **part 2**
(implementation-plan Stage 8.2, the UI kit and core additions, steps 40.4 to 40.8). Part 1 (Stage 8.1,
steps 40.1 to 40.3 and 40.9) merged in #428 with its suite in #429, and its own rows and manual checks
are recorded by that workstream. Both halves of Stage 8.2's TC-28 proof are green on the evidence commit
(Results below). DH-S-40 is **not** `built` yet. For a harness:DSH-M4 stage the gate reads `built`
only from this status line (`closed`) or from the index's `built-through`
(`closure.ReadStageStates`). Neither may move while the items under Open items stay open:
`harness-gate entry --story harness:DSH-M4 --stage DH-S-40` refuses with DH-S-26, DH-S-27, DH-S-19 and
DH-S-20 not built.

**Kind.** Build, P1. Entry: impl.md DH-S-40 entry line (DH-S-26, DH-S-27, DH-S-19, DH-S-20).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 40.1 | DH-D-API-7 (C150) | `b8b83ff0` (#428) | Stage 8.1; recorded by its workstream |
| 40.2 | DH-D-API-8 (C150) | `b8b83ff0` (#428) | Stage 8.1; recorded by its workstream |
| 40.3 | DH-D-API-9 (C150) | `b8b83ff0` (#428) | Stage 8.1; recorded by its workstream |
| 40.4 | DH-D-UICORE-8 (C151) | `b75f2546` (branch `ws/harness-DSH-M4/phase-browser-ui-at-parity-stage-ui-kit-and-core-additions`, not merged) | `<dsh-upload>` pick, drop and paste through `session.upload` and C88 admission; refs scoped to the uploading session (kv `routes.sessions.uploads`) |
| 40.5 | DH-D-UIKIT-6 (C151) | `b75f2546` | `ui/kit/dock` reducer, `kit/panes` partial and the `k-panes` island |
| 40.6 | DH-D-UIKIT-7 (C151) | `b75f2546` | `ui/menu` registry, routes `menu.session` and `menu.workspace`, the `k-context` island |
| 40.7 | DH-D-UIKIT-8 (C151) | `b75f2546` | `ui/keys` shortcut map, lookup page, per-device override |
| 40.8 | DH-D-UTIL-12 (C151) | `b75f2546` | `util/textsearch` pick-list filter, `util/jsonscan` streaming reader for preparing tool cards |
| 40.9 | DH-D-API-10 (C150) | `b8b83ff0` (#428) | Stage 8.1; recorded by its workstream |

## Scenarios

No indexed scenario belongs to DH-S-40 (`DH-S-40: []` in `test/harness/acceptance-index.yaml`). impl.md
says its scenarios are "authored here, run in DH-S-48", and DH-E-UICORE-4 is indexed and recorded
under DH-S-48, so this table has no rows. The Stage 8.2 checks are under Stage checks (TC-28) below,
not here.

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |

## Stage checks (TC-28)

The workstream's own test scenarios (implementation-plan Stage 8.2). These are not DH-E scenario
records and the gate does not read this table.

| Check | Platform | Where | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- |
| Pick-list filter and argument reader (TC-28 gate half, in-process) | Windows | dev workstation | go1.27.4 | `b75f2546` | passed | `util/textsearch`, `util/jsonscan`, `ui/transcript/live`, `ui/toolcard` |
| Rendered kit HTML and island hashes stable (golden) | Windows | dev workstation | go1.27.4 | `b75f2546` | passed | goldens of `ui/kit/...`, `ui/menu`, `ui/assets`, `ui/theme`, `ui/gallery` |
| Drop and paste upload in Chromium (TC-28 browser half) | Linux | hosted runner | ubuntu-latest, Google Chrome 158.0.8127.36 | `b75f2546` | passed | [run 46890841443](https://github.com/smartpcr/agent-plugin/actions/runs/46890841443), job 143494207383 |
| Drop and paste upload in Chromium (TC-28 browser half) | Windows | hosted runner | windows-latest, preinstalled Chrome | `b75f2546` | passed | [run 46890841443](https://github.com/smartpcr/agent-plugin/actions/runs/46890841443), job 143494207872 |
| Drop and paste upload in Chromium (TC-28 browser half) | Windows | dev workstation | Chrome 158.0.8127.37 | `b75f2546` | passed | local log, SHA-256 below |
| Drop and paste upload in Chromium (TC-28 browser half), after the origin/main `6e454bc3` merge | Linux | hosted runner | ubuntu-latest, Google Chrome 158.0.8127.36 | `cc93b283` | passed | [run 46896058858](https://github.com/smartpcr/agent-plugin/actions/runs/46896058858), job 143512651012 |
| Drop and paste upload in Chromium (TC-28 browser half), after the merge | Windows | hosted runner | windows-latest, preinstalled Chrome | `cc93b283` | passed | [run 46896058858](https://github.com/smartpcr/agent-plugin/actions/runs/46896058858), job 143512651719 |
| Drop and paste upload in Chromium (TC-28 browser half), after the merge | Windows | dev workstation | Chrome 158.0.8127.37 | `cc93b283` | passed | local `-count=1` run, 33.9 s |
| All checks | macOS | | | | not run (macos-return-stage) | |

## Owner defaults (M4-C-10)

| Default | Raised in | Text (impl.md sec. 9.1) | Confirmed | By | Commit |
| --- | --- | --- | --- | --- | --- |
| none for Stage 8.2 | | | | | |

## Manual checks register

Every manual check of the stage's steps; a manual check never closes a step (M3-C-7).

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 40.2 | Open a terminal route with a command-line WebSocket client, reload, record the restored screen | not yet done (Stage 8.1) | | | manual |
| 40.3 | List a directory of many thousand entries, record the bounded reply (U-K2-1) | not yet done (Stage 8.1) | | | manual |

## Evidence record (impl.md sec. 7.3)

### Source and build identity
Source: commit `b75f2546a0cb030d2001651f30ae3110cecb4d30`, the branch above merged with origin/main
`8313ecc9`. Toolchain: `go1.27.4` (windows/amd64 locally; the hosted jobs use the workflow's Go). The
following commit only adds a trailing newline to `src/harness/internal/ui/menu/registry.go` (gofmt), so
the binaries are those of `b75f2546`. The rehearsal on the WSL lane built `dsh-linux-amd64`
`67007d8987356e242cbb7d2c3a689e66537716d52fb1adb67d9867182ae808a9`
(`version=0.1.4-SNAPSHOT-b75f2546`, `vcs.modified=false`). The scenario test builds its own testhook
`dsh` at run time; the scenario reports name its build digest: local Windows
`cb4ca978cdd150b6c94a523e91d38f3d2cecc210287eb3c0c94db7c59afc1d5e`, hosted Linux
`20da7c6d6546dd579458ea872eaea683740abb7405cc9b84146d657c5318779c`, hosted Windows
`92f0424eb20b2ee94838f52b811dc692568fc1f97678706aedbc5d031c635c49`.

### Environment and fixture
Local: Windows 10.0.28000, PowerShell 7.6, Chrome 158.0.8127.37 as `DSH_BROWSER`. Hosted:
`harness-browser-lane.yml` on ubuntu-latest and windows-latest, the preinstalled Chrome exported as
`DSH_BROWSER`, `browser.Require` preflight. Fixture: a temp home per test; the lane layer inserts the
optional `storage.attachments`; the test pastes a canvas-drawn 6x4 PNG and drops a text file.

### Exact tests and commands
- `go -C src/harness test -race ./internal/util/textsearch/... ./internal/util/jsonscan/... ./internal/ui/transcript/live/... ./internal/ui/toolcard/... ./internal/ui/kit/... ./internal/ui/menu/... ./internal/ui/keys/... ./internal/ui/assets/... ./internal/ui/theme/... ./internal/ui/gallery/... ./internal/ui/shell/... ./internal/host/routes/sessions/... ./internal/host/routes/workspaces/...`
- `go -C src/harness test -tags scenario -run '^(TestContextMenuInABrowser|TestContextHostReplacedByANavigation|TestPanesInABrowser|TestPanesCloseGesturesAndCellForms|TestComposerUploadsPastedAndDroppedFiles|TestUploadRevisionReadThatAnswersLate|TestUploadRevisionReadThatFails|TestDeviceShortcutOverrides)$' ./internal/ui/menu/... ./internal/ui/kit/dock/... ./internal/ui/composer/...`
- `go -C src/harness test -count=1 -tags scenario -run '^TestLaneDropAndPasteUpload$' -v ./internal/testkit/web/` (`-count=1`: the test builds `dsh` at run time, which the test cache does not track)
- Hosted: `gh workflow run harness-browser-lane.yml --ref <branch>`; its Lane step runs `TestLane*` under `internal/testkit/web/...` and the step "DH-S-40 drop and paste upload" requires the `TestLaneDropAndPasteUpload` pass in `lane.json`.
- `DSH_REQUIRE_SCENARIOS`: unset.

### Run identifiers
- Hosted: run 46890841443 (head `b75f2546`), jobs 143494207383 (ubuntu-latest) and 143494207872
  (windows-latest); both jobs and both steps `success`.
- Hosted after the origin/main `6e454bc3` merge: run 46896058858 (head `cc93b283`), jobs
  143512651012 (ubuntu-latest, TestLaneDropAndPasteUpload passed in 1.05 s) and 143512651719
  (windows-latest, passed in 4.74 s); both jobs and both DH-S-40 steps `success`. The
  `--- FAIL: TestLaneDropAndPasteUpload` lines in that log come from the step "The control builds of
  TC-19s fail the lane", which runs deliberately broken builds and expects them to fail. That step succeeded.
- Local browser run log SHA-256: `8a8cda9f8d825c5758797fe168533d2b5eab6b4d0f6c15b1c38d697097c59984`.
- Gate lanes at `b75f2546`: `wsl-b75f254-20261202T1324Z` (sha256 `ffa91f8e7bdb2aadc0461f54d387202b558a819b3a345aa7e9c0077e3d1ecf2c`) and `win-b75f254-20261202T1328Z` (sha256 `f77412c3ab75c4fc7488de07ab585e4ce77b7ec06722b592cd4f8a0069b18b3d`); both exit 1 at gate 1 (gofmt, `ui/menu/registry.go`), fixed by the next commit. Rehearsal `wsl-b75f254-20261202T1324Z-rehearse`: exit 0.
- Credential kind: `none` (no model is called; the lane uses replay).

### Results
- Every package of the first command: `ok`.
- Every component browser test of the second command: PASS.
- `TestLaneDropAndPasteUpload`: PASS locally (52.7 s) and on both hosted jobs (1.45 s Linux,
  4.21 s Windows). The pasted PNG and the dropped file each show a pending chip; the home holds exactly
  two new objects with one named link each, an admitted 6x4 PNG and the verbatim text; each chip's
  `data-ref` is `file:<digest>` of its object; no tripwire fired.
- Gate lanes: fail at gofmt (above). Known failures on the base, outside this stage and assigned to the
  repair workstream: the archtest rules, the go.mod x/net reason comment, composer
  `TestNewerEditsSurviveAnOlderSend`, msg `TestEveryKeyHasBothLanguages`, transcript
  `TestPageAndStreamAgree` and `TestUserTextMarksChipsNotAvailableYet`.

### Manual checks
None for Stage 8.2. Stage 8.1's two checks are in the register above, not yet done.

### Cleanup evidence
The tests use `t.TempDir()` homes and browser profiles; the lane test's `dsh` process and build
directory are removed at cleanup. No file is left in the worktree (`git status` clean before the runs).

### Open items
- Stage 8.1's rows and its two manual checks (40.2, 40.3), recorded by its workstream.
- Entry stages DH-S-19, DH-S-20, DH-S-26 and DH-S-27 are not built (`harness-gate entry` above).
- The gate lanes on the commit after `b75f2546`, and the base failures above (repair workstream).
- The acceptance index maps no DH-E scenario to DH-S-40 (`DH-S-40: []`). impl.md says its scenarios
  are "authored here, run in DH-S-48", and DH-E-UICORE-4 is indexed under DH-S-48, so the empty
  mapping is correct.
- `stage-status` keeps `DH-S-40: open`, and this record reads open, until the items above close.
