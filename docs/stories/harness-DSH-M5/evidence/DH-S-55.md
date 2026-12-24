# DH-S-55 evidence

Closure status: open

Evidence record of [impl.md DH-S-55](../../../harness/impl.md#dh-s-55), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2: no scenario has run and no step is recorded as built; the only run recorded below is the row of the manual checks register. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 55.1 | DH-D-XHOOKS-1 |  |  |
| 55.2 | DH-D-XHOOKS-2 |  |  |
| 55.3 | DH-D-XHOOKS-3 |  |  |
| 55.4 | DH-D-XHOOKS-4 |  |  |
| 55.5 | DH-D-XHOOKS-5 |  |  |
| 55.6 | DH-D-XHOOKS-6 |  |  |
| 55.7 | DH-D-XHOOKS-7 |  |  |
| 55.8 | DH-D-XHOOKS-8 |  |  |

## Scenarios

A `later` row is authored by this stage and runs at its DH-S-58 step; its result is recorded in [DH-S-58.md](DH-S-58.md).

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-OAR-1 | 58.8 | -- | later |  |  | pending |  |  |  |
| DH-E-XHOOKS-4 | 58.8 | -- | later |  |  | pending |  |  |  |
| DH-E-XHOOKS-1 | 58.12 | -- | later |  |  | pending |  |  |  |
| DH-E-XHOOKS-2 | 58.12 | -- | later |  |  | pending |  |  |  |
| DH-E-XHOOKS-3 | 58.13 | -- | later |  |  | pending |  |  |  |
| DH-E-XHOOKS-5 | 58.14 | -- | later |  |  | pending |  |  |  |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 55.2 | `confine: none` applies to its own source only. Two claude-code sources with the same `PreToolUse` hook, which writes a file outside the workspace; only the second says `confine: none`. Linux (WSL2), bubblewrap: `go test ./internal/x/hooks/ -run TestConfinedHookCannotWriteOutsideTheWorkspace -v` | `held.json`: `hook/invoked` `"confine":"session"`, then `hook/result` `"decision":"none","exitCode":0,"stderrSummary":"stub-hook: touch: open .../held: read-only file system"`; no file outside. `free.json`: `hook/invoked` `"confine":"none"`, then `hook/result` `"decision":"none","exitCode":0`; its file outside exists | coding agent (automated run on a clean export of the commit, 2026-12-24 10:21 PST); no person has confirmed it | cde482e4 | manual |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## ClosureRecord
