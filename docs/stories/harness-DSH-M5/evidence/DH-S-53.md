# DH-S-53 evidence

Closure status: open

Evidence record of [impl.md DH-S-53](../../../harness/impl.md#dh-s-53), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2: no step is built, no scenario has run, and nothing below is a record of a run. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 53.1 | DH-D-MEDIA-5 |  |  |
| 53.2 | DH-D-MEDIA-6 |  |  |
| 53.3 | DH-D-XCUA-1 |  |  |
| 53.4 | DH-D-XCUA-2 |  | in progress: provider, bundle, archtest rules, lane tests (`internal/testkit/web/lane_browser_cdp_test.go`) and both scenarios written; both manual checks seen by the agent. Seen on the way: Edge 159.0.4402.55 on Windows ends when started with `--remote-debugging-pipe` (`browser/unavailable`, EOF on the pipe), so Edge stays out of the discovery list; DH-E-XCUA-2 records its result |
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
| 53.4 | Kill the host while its session's browser is open; see no browser process survive (DH-D-XCUA-2). | Built `dsh sdk` on a temp home, Windows, installed Chrome 159 headless, a scripted model whose `browser_navigate` opened a local page. The `dsh` process alone was killed, not its tree. All 11 Chrome processes exited by themselves within 10 s; the profile stayed. After a new `dsh` started on the same home, the profile and its run directory were gone and no Chrome process of it remained. Seen again on Linux (WSL2, Chrome for Testing 159.0.8154.59 headless, started through a wrapper that adds `--no-sandbox`), on the iteration-5 worktree: the same result, 11 processes. | agent (Copilot), automated via `TestLaneBrowserCDPHostKill`; no person has looked yet | `af003c8f` + the iteration-2 worktree (committed with this row) | seen-by-agent |
| 53.4 | Drive a signed-in site once; record the approval and the website grant (DH-D-XCUA-2, DH-D-MEDIA-5). | Built `dsh web` on a temp home, Windows, installed Chrome 159.0.8154.113 headless, a scripted model, and the fixture's login site on 127.0.0.1 (not a public site), whose sign-in answers with a session cookie. After the login page showed its password field, the page load that signs in asked "act on http://127.0.0.1:<port>, where you are signed in" and was allowed once. The click on the signed-in page asked again: denied, the card read `approval/rejected` and the server saw no request. The next click asked and was allowed for the session; two more clicks ran `allowed-by-grant` with no new approval, and the server saw three clicks, each with the cookie. No process of the host or its browser remained. | agent (Copilot), automated via `TestCDPSignedInSite` with [DH-S-53-cdp-layer.yml](DH-S-53-cdp-layer.yml); no person has looked yet | `9fc26a35` + the iteration-3 worktree (committed with this row) | seen-by-agent |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## ClosureRecord
