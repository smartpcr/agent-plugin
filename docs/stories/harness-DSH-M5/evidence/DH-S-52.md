# DH-S-52 evidence

Closure status: open

Evidence record of [impl.md DH-S-52](../../../harness/impl.md#dh-s-52), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2: no step is built, no scenario has run, and nothing below is a record of a run. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 52.1 | DH-D-SUBAGENT-7 |  |  |
| 52.2 | DH-D-SUBAGENT-8 |  | Not ticked: built on the stage branch (1988313b, 03c4119f and iteration 3), ticked at closure. Providers `delegate/subagent/claudecode` and `delegate/subagent/codex` (catalogue `subagent.claude-code`, `subagent.codex`; withheld under `--safe`), Codex stand-in `testkit/codexstandin`; usage copied into `subagent/settled`; the five 58.7 scenarios authored in `testkit/scenarios/subagent_external_scenario_test.go`. Manual checks under "Stage 5.2 manual checks" below; built, not closed (D-M5-1). |
| 52.3 | DH-D-SDK-7 |  |  |
| 52.4 | DH-D-PYSDK-5 |  |  |
| 52.5 | DH-D-CONNECT-4 |  |  |
| 52.6 | DH-D-CONNECT-9 |  |  |
| 52.7 | DH-D-CONNECT-5 |  |  |
| 52.8 | DH-D-EXT-7 |  |  |
| 52.9 | DH-D-EXT-8 |  |  |
| 52.10 | DH-D-PTC-6 |  | Job form of `workflow` (C196; DH-ADR-29, INV-M5-8). Unit: `TestStoppedBackgroundJobRefusesItsToken` (SQLite home, `workflow.runs` folded from the reopened store; P-22), `TestKilledHostSettlesTheBackgroundWorkflowJob` (real `dsh` on a temp home: host killed and restarted, job settled `failed` cause `host-exit`, run `interrupted`, old token refused `tools/token-rejected` at the new host; P-22), `TestSettledBackgroundJobRevokesItsToken`, `TestBackgroundNestedCallKeepsTheHostingCallAsParent` (P-21), `TestOnlyWorkflowDeclaresTheJobForm`, `TestOnlyWorkflowDeclaresTheJobFormInTheComposedCatalogue` (INV-M5-8), `TestBackgroundRunOutputsNarrationAndMemberLines` (DH-T-PTC-13). Scenarios for 58.5: `TestBackgroundWorkflowObservedThenStopped` (DH-E-PTC-6), `TestPersonStopsSubagentJobAndWorkflow` (DH-E-UIWORK-2). Jobs-list check run 2026-12-09 by the agent in headless Chrome, `TestLaneStopsABackgroundWorkflowFromTheJobsList` (`internal/testkit/web`, tag `scenario`); see the register. |
| 52.11 | DH-D-BOOT-10 |  |  |
| 52.12 | DH-D-BUNDLE-10 |  |  |
| 52.13 | DH-D-UISET-7, DH-D-UIWORK-6 |  |  |
| 52.14 | DH-D-BOOT-10 |  |  |

## Scenarios

A `later` row is authored by this stage and runs at its DH-S-58 step; its result is recorded in [DH-S-58.md](DH-S-58.md).

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-BOOT-5 | 52.14 | -- | guarded |  |  | pending |  |  |  |
| DH-E-EXT-3 | 52.14 | -- | guarded |  |  | pending |  |  |  |
| DH-E-CONNECT-3 | 52.14 | -- | guarded |  |  | pending |  |  |  |
| DH-E-UISET-5 | 52.14 | -- | guarded |  |  | pending |  |  |  |
| DH-E-CONNECT-2 | 58.4 | -- | later |  |  | pending |  |  |  |
| DH-E-CONNECT-4 | 58.4 | -- | later |  |  | pending |  |  |  |
| DH-E-PTC-6 | 58.5 | -- | later |  |  | pending |  |  |  |
| DH-E-UIWORK-2 | 58.5 | -- | later |  |  | pending |  |  |  |
| DH-E-PYSDK-4 | 58.6 | -- | later |  |  | pending |  |  |  |
| DH-E-SUBAGENT-4 | 58.7 | -- | later |  |  | pending |  |  |  |
| DH-E-SUBAGENT-5 | 58.7 | -- | later |  |  | pending |  |  |  |
| DH-E-ACPSDK-2 | 58.7 | -- | later |  |  | pending |  |  |  |
| DH-E-CLAUDEAGENTSDK-1 | 58.7 | -- | later |  |  | pending |  |  |  |
| DH-E-CODEX-1 | 58.7 | -- | later |  |  | pending |  |  |  |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 52.10 | Stop a background workflow from the jobs list; a later call with its token is refused (DH-D-PTC-6, P-22). | Real `dsh web` (testhook build) on a temp home, Windows, Chrome headless: the model's `workflow` call with `run_in_background` started job `workflow-f734ebb6f1e02d0b`; its row in the session panel's Background jobs showed `running` with its narration; clicking the row's Stop turned it `killed`, reason "cancelled by the user", on the live stream with no reload; then `dsh tool call read` with the job's token at the still-running host printed `dsh tool call: tools/token-rejected: the call token is unknown or was revoked` and exited non-zero. No tripwire fired. Script ran with `defaultMode: danger-full-access` (pwsh cannot start under the restricted token, DH-E-SANDBOX-4). | agent (Copilot), automated via `TestLaneStopsABackgroundWorkflowFromTheJobsList`; no person has looked yet | `8c1117dc` + that test (committed with this row) | seen-by-agent |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## Stage 5.2 manual checks (staged for the register)

The two 52.2 manual checks below belong to the manual checks register above. They wait here, outside the register, so that the stage branch merges `main` without a conflict: `main` added its 52.10 row at the same insertion point (P-38 (3)). The stage moves them into the register, below `main`'s rows, after Forge's integration merge of `main`.

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 52.2 | One task ("Reply with the single word: ok") delegated to the installed Claude Code 2.1.346 (`claude.exe`, Windows 11) through `claudecode.Runner` as an owned child of a parent agent (host-launch confinement of the package tests) | Run settled `completed`, output `ok`, cleanup `ok`; `subagent/settled` carried usage input 2, cache read 23511, cache write 20291, output 4, total 43808; no child process left | Forge engineer agent (E9) | iteration 3 on 03c4119f | manual |
| 52.2 | The same task delegated to the installed Codex through `codex.Runner` | Blocked by preflight, not run: the npm `codex.cmd` shim is refused ("is a batch shim; configure the path of the codex executable itself"); the vendored `codex.exe` reports `codex-cli 0.153.0-alpha.6`, refused as `subagent/unavailable` (`llm/client-upgrade-required`, at least 0.153.4 required) before any task text was sent. Rerun on a Codex at or above 0.153.4. | Forge engineer agent (E9) | iteration 3 on 03c4119f | manual |

## ClosureRecord
