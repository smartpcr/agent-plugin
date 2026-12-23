# DH-S-53 evidence

Closure status: open

Evidence record of [impl.md DH-S-53](../../../harness/impl.md#dh-s-53), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2: no step is built, no scenario has run, and nothing below is a record of a run. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 53.1 | DH-D-MEDIA-5 |  |  |
| 53.2 | DH-D-MEDIA-6 |  |  |
| 53.3 | DH-D-XCUA-1 |  |  |
| 53.4 | DH-D-XCUA-2 |  | in progress: provider, bundle, archtest rules, lane tests (`internal/testkit/web/lane_browser_cdp_test.go`) and both scenarios written; the signed-in site check is open and needs a person |
| 53.5 | DH-D-XCUA-3 |  |  |
| 53.6 | DH-D-XCUA-4 |  |  |
| 53.7 | DH-D-XCUA-5 |  |  |

## Scenarios

A `later` row is authored by this stage and runs at its DH-S-58 step; its result is recorded in [DH-S-58.md](DH-S-58.md).

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-MEDIA-4 | 58.9 | -- | later |  |  | pending |  |  |  |
| DH-E-XCUA-2 | 58.9 | -- | later |  |  | pending |  |  |  |
| DH-E-XCUA-3 | 58.9 | -- | later |  |  | pending |  |  |  |
| DH-E-MEDIA-5 | 58.10 | -- | later |  |  | pending |  |  |  |
| DH-E-XCUA-1 | 58.10 | -- | later |  |  | pending |  |  |  |
| DH-E-XCUA-4 | 58.11 | -- | later |  |  | pending |  |  |  |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 53.4 | Kill the host while its session's browser is open; see no browser process survive (DH-D-XCUA-2). | Built `dsh sdk` on a temp home, Windows, installed Chrome 159 headless, a scripted model whose `browser_navigate` opened a local page. The `dsh` process alone was killed, not its tree. All 11 Chrome processes exited by themselves within 10 s; the profile stayed. After a new `dsh` started on the same home, the profile and its run directory were gone and no Chrome process of it remained. | agent (Copilot), automated via `TestLaneBrowserCDPHostKill`; no person has looked yet | `af003c8f` + the iteration-2 worktree (committed with this row) | seen-by-agent |
| 53.4 | Drive a signed-in site once. | Not done: it needs a person to sign in to a real site. |  |  | open |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## ClosureRecord
