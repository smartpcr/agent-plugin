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
| 57.10 | DH-D-UICHAT-9 |  |  |
| 57.11 | DH-D-UISET-10 |  |  |
| 57.12 | DH-D-UICORE-10 |  |  |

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
| 57.1 | Each state-changing route refused to a share viewer: `go -C src/harness test -run "TestViewerAccessOverEveryRegisteredRoute|TestSelfOnlyRoutesChangeNothingOfTheOwners" ./internal/x/sessionshare/` (M5-TC-42) boots the shipped web profile with `x.session-share`, signs a viewer in through an invitation and sends every registered route as that viewer, on its shared session and on another session. Self-only routes get a valid form and are compared with a second owner browser's answer; `auth.sign-out` runs last, so every other request is made by a signed-in viewer | 120 of the 125 POST/PUT/PATCH/DELETE rows of the table answer 403 (78 routes; a route that names a session has one row for each of the two sessions). The other 5 are state-changing routes of P-42 (2)'s closed self-only list (`auth.sign-out`, `keys.rebind`, `nav.entries`, `side.entries`, `ui.appearance`). `TestSelfOnlyRoutesChangeNothingOfTheOwners` calls all five as the viewer: the owner's pages, the configuration files and the shared session's SQLite session and event rows are the same before and after. The viewer operations answer 200, an unreferenced attachment 404 and a referenced one 200. Table: `src/harness/internal/x/sessionshare/testdata/viewer_access.golden` | implementation agent (Forge, Stage 10.1), 2026-12-23 | The commit that last changed this row: `6f2253f5` (which holds `main` at `bce30934`) plus the Stage 10.1 iteration 8 diff | manual |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## ClosureRecord
