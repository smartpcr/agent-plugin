# DH-S-57 evidence

Closure status: open

Evidence record of [impl.md DH-S-57](../../../harness/impl.md#dh-s-57), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2: no step is built, no scenario has run, and nothing below is a record of a run. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 57.1 | DH-D-XSHARE-1 |  |  |
| 57.2 | DH-D-XSHARE-2 |  |  |
| 57.3 | DH-D-XSHARE-3 |  |  |
| 57.4 | DH-D-XMISC-1 |  |  |
| 57.5 | DH-D-XMISC-2 |  |  |
| 57.6 | DH-D-XMISC-3 |  |  |
| 57.7 | DH-D-XMISC-4 |  |  |
| 57.8 | DH-D-XMISC-5 |  |  |
| 57.9 | DH-D-XMISC-6 |  |  |
| 57.10 | DH-D-UICHAT-9 |  | On the stage 10.4 branch, not merged: one gallery for user, assistant, tool-result and trajectory rows; modal lightbox, download, copy (host-made PNG) and drag-out over the A19 byte routes; a dragged image is staged by reference. Tests: `TestLaneImageOpensAndFileDragsOut`, `TestE2E_viewer_and_preview`, `TestComposerHoldsSendWhileAReferenceStages`. |
| 57.11 | DH-D-UISET-10 |  | On the stage 10.4 branch, not merged: restart preview and apply at the previewed revision, with the `subagent.manager` card offered (P-20). Apply takes only the edit its preview signed, and redraws the cards at the new revision. Tests: `TestPreviewApplyRevisionDecision` (M5-TC-45), `ui/settingspage/restart_test.go`, `TestApplyRefusesWhatWasNotPreviewed`, `TestRestartPreviewCancelClosesWithoutApplying`, `TestRestartCardEditsAgainWithoutReload`. |
| 57.12 | DH-D-UICORE-10 |  | On the stage 10.4 branch, not merged: `Catalog.Register`, `Languages`, `Text` and `Match`, and the six added catalogues. Key snapshots: `ui/msg/catalogue_keys_test.go` (M5-TC-46). |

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

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## ClosureRecord
