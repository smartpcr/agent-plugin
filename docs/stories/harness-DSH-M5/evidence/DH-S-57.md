# DH-S-57 evidence

Closure status: open

Evidence record of [impl.md DH-S-57](../../../harness/impl.md#dh-s-57), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2: no step is built, no scenario has run, and nothing below is a record of a run. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 57.1 | DH-D-XSHARE-1 | 70811a2eee8913fcd4bf7d425672c649feef0629 |  |
| 57.2 | DH-D-XSHARE-2 | 70811a2eee8913fcd4bf7d425672c649feef0629 |  |
| 57.3 | DH-D-XSHARE-3 | 70811a2eee8913fcd4bf7d425672c649feef0629 |  |
| 57.4 | DH-D-XMISC-1 | 518166710a0dd6366ba00b48c691f605e8a7e6e4 |  |
| 57.5 | DH-D-XMISC-2 | 518166710a0dd6366ba00b48c691f605e8a7e6e4 |  |
| 57.6 | DH-D-XMISC-3 | 518166710a0dd6366ba00b48c691f605e8a7e6e4 |  |
| 57.7 | DH-D-XMISC-4 | ff32d5681c59d198e3216e688a151554dc21d73a |  |
| 57.8 | DH-D-XMISC-5 | ff32d5681c59d198e3216e688a151554dc21d73a |  |
| 57.9 | DH-D-XMISC-6 | ff32d5681c59d198e3216e688a151554dc21d73a |  |
| 57.10 | DH-D-UICHAT-9 | c7ed00bc38894cdbe22d4bc94750c3c963cf611d | On the stage 10.4 branch, not merged: one gallery for user, assistant, tool-result and trajectory rows, a tool's own image parts (`read_image`, screenshots, office renders) included; modal lightbox, download, copy (host-made PNG) and drag-out over the A19 byte routes; a dragged image is staged by reference. Tests: `TestLaneImageOpensAndFileDragsOut`, `TestE2E_viewer_and_preview`, `TestComposerHoldsSendWhileAReferenceStages`, `TestToolResultImageIsDrawnAndServed`, `TestRowsDrawTheGallery`. |
| 57.11 | DH-D-UISET-10 | c7ed00bc38894cdbe22d4bc94750c3c963cf611d | On the stage 10.4 branch, not merged: restart preview and apply at the previewed revision, with the `subagent.manager` card offered (P-20). Apply takes only the edit its preview signed, and redraws the cards at the new revision. Tests: `TestPreviewApplyRevisionDecision` (M5-TC-45), `ui/settingspage/restart_test.go`, `TestApplyRefusesWhatWasNotPreviewed`, `TestRestartPreviewCancelClosesWithoutApplying`, `TestRestartCardEditsAgainWithoutReload`. |
| 57.12 | DH-D-UICORE-10 | c7ed00bc38894cdbe22d4bc94750c3c963cf611d | On the stage 10.4 branch, not merged: `Catalog.Register`, `Languages`, `Text` and `Match`, and the six added catalogues. Key snapshots: `ui/msg/catalogue_keys_test.go` (M5-TC-46). |

## Scenarios

A `later` row is authored by this stage and runs at its DH-S-58 step; its result is recorded in [DH-S-58.md](DH-S-58.md).

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-XSHARE-1 | 58.16 | -- | later |  |  | pending |  |  |  |
| DH-E-XSHARE-2 | 58.16 | -- | later |  |  | pending |  |  |  |
| DH-E-XMISC-1 | 58.17 | -- | later |  |  | pending |  |  |  |
| DH-E-XMISC-2 | 58.17 | -- | later |  |  | pending |  |  |  |
| DH-E-XMISC-3 | 58.17 | -- | later |  |  | pending |  |  |  |
| DH-E-XMISC-4 | 58.17 | -- | later |  |  | pending |  |  |  |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 57.1 | Each state-changing route refused to a share viewer (M5-TC-41): `go -C src/harness test -run "TestViewerAccessOverEveryRegisteredRoute\|TestViewerIsRefusedTheAdmittedRoutesAndChangesNothing\|TestShareOnARealHostAcrossARestart" ./internal/x/sessionshare/`. The first boots the shipped web profile with `x.session-share`, signs a viewer in through an invitation and sends every registered route as that viewer, on its shared session and on another session, each with the host's `Origin`, the viewer's form token and a valid form. The last sends the same requests to a real `dsh web` process | All 126 POST/PUT/PATCH/DELETE rows of the table answer 403 with the code `access/denied` (84 routes; a route that names a session has one row for each of the two sessions). They include `workspace.open-in` (`POST /workspaces/{wid}/open-in/{app}`), which #919 added; the two read routes it added, `openpath.apps` (`GET /open-in`) and `openin.items` (`GET /sessions/{sid}/open-in`, both sessions), answer 403 too. The 126 rows also include the five state-changing `Admitted()` routes of P-42 (2): `auth.sign-out`, `keys.rebind`, `nav.entries`, `side.entries`, `ui.appearance`. No row is marked `self-only`. After those requests the stored preferences, the configuration files and the shared session's SQLite session and event rows are the same, and the viewer still follows the session. The viewer operations answer 200, and so does every address the viewer's page holds in an attribute; an attachment the shared transcript references is 200, any other is 403. Table: `src/harness/internal/x/sessionshare/testdata/viewer_access.golden`. Checked at: `81875b1b`, which follows the merge `eb62f4b9` of `main` through #919 (`2d87bf85`) | implementation agent (Forge, Stage 10.1), 2026-12-23 | 81875b1b4d14c483a92aca9afacf92c55456675a | manual |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## Open items

- No person has made a manual check of this stage (impl.md sec. 1.3); a register row records what an agent saw. The checks owed are build blockers, listed under Story status (P-285) in README.md.

## ClosureRecord
