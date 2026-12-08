# DH-S-49 evidence

Closure status: open

Evidence record of [impl.md DH-S-49](../../../harness/impl.md#dh-s-49), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2: no step is built, no scenario has run, and nothing below is a record of a run. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 49.1 | DH-D-CORDIS-6 |  |  |
| 49.2 | DH-D-CORDIS-11 |  |  |
| 49.3 | DH-D-LOADER-9 |  |  |
| 49.4 | DH-D-LOADER-14 |  |  |
| 49.5 | DH-D-FS-8 | 9529203c (forge iter 1), viewDir fix 945a611c | `str_replace_editor`, default off; DH-T-FS editor tests in `world/fs/tools/editor_test.go` |
| 49.6 | DH-D-CONTEXT-10 | 945a611c (forge iter 2); boot item and fixes forge iter 4 | `context/compact/recall`: `history_read`, `history_search`; DH-T-CONTEXT-24; mounted by the `compact.recall` preset child (optional.yml row), exercised through a release `dsh` in `TestReleaseRecallToolsMountInThePreset` |
| 49.7 | DH-D-STORAGE-10 | 357c4dfc (forge iter 3); request path forge iter 4; read-back retry forge iter 5 | `storage/attachments/quarantine`: `Resolve`, `Quarantine`, `Recover`, `Sweep`, `attachment/quarantined` (rewrite to placeholder) and `attachment/recovered`; DH-T-STORAGE-22; `storage.attachments` raises `llm/attachment-unreadable` when a request image cannot be copied and its `agent.AttemptFailed` listener quarantines and retries once per step, also when the reread succeeds and nothing is quarantined (`TestReleaseDeletedAttachmentIsQuarantined`, `TestAttachmentRepairRetriesAReadThatRecovers`) |
| 49.8 | DH-D-SANDBOX-10 |  |  |
| 49.9 | DH-D-CONTEXT-11 |  |  |
| 49.10 | DH-D-CONTEXT-12 | 945a611c (forge iter 2) | `sessionref.BodyMatches` feeding `@` completions below title matches; DH-T-CONTEXT-26 |
| 49.11 | DH-D-CONNECT-10 |  |  |
| 49.12 | DH-D-CONNECT-11 |  |  |
| 49.13 | DH-D-MEDIA-7 |  |  |
| 49.14 | DH-D-SDK-11 |  |  |
| 49.15 | DH-D-EXT-9 |  |  |

## Scenarios

A `later` row is authored by this stage and runs at its DH-S-58 step; its result is recorded in [DH-S-58.md](DH-S-58.md).

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-CONTEXT-6 | 58.19 | -- | later |  |  | pending |  |  |  |
| DH-E-CONNECT-8 | 58.19 | -- | later |  |  | pending |  |  |  |
| DH-E-MEDIA-6 | 58.19 | -- | later |  |  | pending |  |  |  |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 49.7 | Delete an attachment file under a scratch home; the session continues with a placeholder | Seen, Windows: `dsh.exe` built from the tree with `go build ./cmd/dsh`, scratch home `%TEMP%\dsh-quarantine-manual\home`, keyless `llm.replay` layer adding `storage.attachments`. Run 1: `dsh --home ... --layer r1\layer.yml headless --json --attach photo.png "describe the photo"` exited 0, session `ses_6bc2226dd136d8d51d30359062b9d20e`. The one object `blobs\v1\file\6b\6b7fa434f92a…` was then deleted by hand (`Remove-Item`). Run 2: `dsh ... headless --json --session ses_6bc2… "what was in it?"` exited 0 with `run/result` `completed`; its log shows `assistant/attempt` failed `llm/attachment-unreadable` (seq 19), then one `attachment/quarantined` (seq 20, class `not-found`, name `photo.png`); the one request the model saw (`r2\requests\000.json`) carried `[image unavailable: photo.png (file:6b7fa434f92a), not-found; the stored image could not be read and was set aside]` in the image's place | engineer agent at a PowerShell prompt running the `dsh` binary (not a person at a terminal) | forge iter 4 commit (built from 357c4dfc plus this iteration's changes) | manual |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## ClosureRecord
