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
| 50.3 | Sender off, session menu "Upload" entry point. Built `dsh` (`go build ./cmd/dsh`, windows/amd64). Started `dsh web --port 0 --no-open` on a fresh private home whose user layer inserts `host.otlplog` and `session.upload` and points the `session-upload` kind at a local listener that counts every request (`http://127.0.0.1:18931/session-upload`). The kind was left off (boot audit: `session-upload=off`). Signed in with the launch link, created a workspace and a session, opened the session page, loaded the upload preview (`GET /sessions/{sid}/panel/upload`) and confirmed it (`POST /sessions/{sid}/panel/upload` with the preview's through, fingerprint, digest and destination). | The page shows the lazy upload link `a#sp-upload.sp-upload-open`. The preview shows `data-count=1`, the identity row and the cancel link. The confirmation answers `409 sharing/disabled`. The listener recorded 0 requests: nothing left the machine. | Forge Engineer agent (Copilot), Stage 3.2 iteration 7 | 940ced23 plus the iteration-7 worktree (`dsh version`: 940ced23…-modified) | manual |
| 50.8 | Sender off, feedback "attach session" entry point, on the same host and home. Opened the feedback form in `#header` (`#feedback-open`, `#feedback-text`, `#feedback-attach`, `#feedback-submit`). Submitted a remark with "attach session" (`POST /sessions/{sid}/feedback/report`, `attach=on`), exported (`GET …/feedback/export`) and confirmed the drawn preview (`POST …/feedback/upload`). | The report answers `#feedback-result[data-sent=false]` with the upload preview, whose form posts to `…/feedback/upload`. The export is the redacted records, one canonical line each (2 lines). The confirmation answers `409 sharing/disabled`. The listener recorded 0 requests: nothing left the machine. Control run with the kind turned on (`enabled: true`; audit `session-upload=on`): the panel confirmation answered 204 and the listener got one `POST /session-upload` (603 bytes). The feedback confirmation that immediately followed answered `409 upload/busy`, because that session's upload was still running. | Forge Engineer agent (Copilot), Stage 3.2 iteration 7 | 940ced23 plus the iteration-7 worktree | manual |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## ClosureRecord
