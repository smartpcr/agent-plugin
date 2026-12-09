# DH-S-52 evidence

Closure status: open

Evidence record of [impl.md DH-S-52](../../../harness/impl.md#dh-s-52), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2: no step is built, no scenario has run, and nothing below is a record of a run. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 52.1 | DH-D-SUBAGENT-7 |  |  |
| 52.2 | DH-D-SUBAGENT-8 |  |  |
| 52.3 | DH-D-SDK-7 |  |  |
| 52.4 | DH-D-PYSDK-5 |  |  |
| 52.5 | DH-D-CONNECT-4 |  |  |
| 52.6 | DH-D-CONNECT-9 |  |  |
| 52.7 | DH-D-CONNECT-5 |  |  |
| 52.8 | DH-D-EXT-7 |  |  |
| 52.9 | DH-D-EXT-8 |  |  |
| 52.10 | DH-D-PTC-6 |  | Job form of `workflow` (C196; DH-ADR-29, INV-M5-8). Unit: `TestStoppedBackgroundJobRefusesItsToken` (SQLite home, `workflow.runs` folded from the reopened store; P-22), `TestKilledHostSettlesTheBackgroundWorkflowJob` (real `dsh` on a temp home: host killed and restarted, job settled `failed` cause `host-exit`, run `interrupted`, old token refused `tools/token-rejected` at the new host; P-22), `TestSettledBackgroundJobRevokesItsToken`, `TestBackgroundNestedCallKeepsTheHostingCallAsParent` (P-21), `TestOnlyWorkflowDeclaresTheJobForm`, `TestOnlyWorkflowDeclaresTheJobFormInTheComposedCatalogue` (INV-M5-8), `TestBackgroundRunOutputsNarrationAndMemberLines` (DH-T-PTC-13). Scenarios for 58.5: `TestBackgroundWorkflowObservedThenStopped` (DH-E-PTC-6), `TestPersonStopsSubagentJobAndWorkflow` (DH-E-UIWORK-2). Manual check owed at 58.5, not yet run: stop a background workflow from the jobs list; a later call with its token is refused `tools/token-rejected` (row goes to the register when seen). |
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

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## ClosureRecord
