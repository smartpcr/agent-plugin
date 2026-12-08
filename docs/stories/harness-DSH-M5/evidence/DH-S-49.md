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
| 49.6 | DH-D-CONTEXT-10 | 945a611c (forge iter 2) | `context/compact/recall`: `history_read`, `history_search`; DH-T-CONTEXT-24; not yet registered at boot |
| 49.7 | DH-D-STORAGE-10 | forge iter 3 (uncommitted, on c769e62c) | `storage/attachments/quarantine`: `Resolve`, `Quarantine`, `Recover`, `attachment/quarantined` (rewrite to placeholder) and `attachment/recovered`; DH-T-STORAGE-22; `agent.AttemptFailed` listener not wired (no raiser of `llm/attachment-unreadable`) |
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
| 49.7 | Delete an attachment file under a scratch home; the session continues with a placeholder | Seen, Windows: scratch home `%TEMP%\dsh-s49-scratch-home`, session `scratch` holding a user message with image `screenshot.png` (`file:0e5bbbd0a095…`) and an assistant reply; the object file under `blobs\v1\file\0e\` was deleted by hand (`Remove-Item`); reopening the session and resolving the image appended one `attachment/quarantined` (seq 2) and history showed `[image unavailable: screenshot.png (file:0e5bbbd0a095), not-found; the stored image could not be read and was set aside]` in place of the image; a further user message appended at seq 3 and the session stayed open | engineer agent, driving `quarantine.Quarantiner.Resolve` on the real SQLite store and blob directory through a throwaway program (not the `dsh` binary, whose request path does not yet call quarantine; not a person at a terminal) | forge iter 3 (uncommitted, on c769e62c) | manual |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## ClosureRecord
