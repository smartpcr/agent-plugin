# DH-S-52 evidence

Closure status: open

Run kind: rehearsal

Evidence record of [impl.md DH-S-52](../../../harness/impl.md#dh-s-52), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2. The only run recorded below is the 52.14 rehearsal of Stage 5.10, which never counts (D-M5-1, P-213). Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

Lane evidence base (P-112): S2 e9fe714df95277c8b64b72dcfdddd29198415044, S17 5e8b7354e390486cab8821e7af0d9a80dd174ba6, M e6e2c95d, (m) 785902c3, S16 fb5e0f72aedd1bee354b54969cb2853532d84eff, S18 ac95daf4c08144f5a341af67e2392cd14b2e9082.
## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 52.1 | DH-D-SUBAGENT-7 |  |  |
| 52.2 | DH-D-SUBAGENT-8 |  | Not ticked: built on the stage branch (1988313b, 03c4119f and iteration 3), ticked at closure. Providers `delegate/subagent/claudecode` and `delegate/subagent/codex` (catalogue `subagent.claude-code`, `subagent.codex`; withheld under `--safe`), Codex stand-in `testkit/codexstandin`; usage copied into `subagent/settled`; the five 58.7 scenarios authored in `testkit/scenarios/subagent_external_scenario_test.go`. Manual checks below; built, not closed (D-M5-1). |
| 52.3 | DH-D-SDK-7 |  |  |
| 52.4 | DH-D-PYSDK-5 |  |  |
| 52.5 | DH-D-CONNECT-4 |  |  |
| 52.6 | DH-D-CONNECT-9 |  |  |
| 52.7 | DH-D-CONNECT-5 |  |  |
| 52.8 | DH-D-EXT-7 |  |  |
| 52.9 | DH-D-EXT-8 |  |  |
| 52.10 | DH-D-PTC-6 |  | Job form of `workflow` (C196; DH-ADR-29, INV-M5-8). Unit: `TestStoppedBackgroundJobRefusesItsToken` (SQLite home, `workflow.runs` folded from the reopened store; P-22), `TestKilledHostSettlesTheBackgroundWorkflowJob` (real `dsh` on a temp home: host killed and restarted, job settled `failed` cause `host-exit`, run `interrupted`, old token refused `tools/token-rejected` at the new host; P-22), `TestSettledBackgroundJobRevokesItsToken`, `TestBackgroundNestedCallKeepsTheHostingCallAsParent` (P-21), `TestOnlyWorkflowDeclaresTheJobForm`, `TestOnlyWorkflowDeclaresTheJobFormInTheComposedCatalogue` (INV-M5-8), `TestBackgroundRunOutputsNarrationAndMemberLines` (DH-T-PTC-13). Scenarios for 58.5: `TestBackgroundWorkflowObservedThenStopped` (DH-E-PTC-6), `TestPersonStopsSubagentJobAndWorkflow` (DH-E-UIWORK-2). Jobs-list check run 2026-12-09 by the agent in headless Chrome, `TestLaneStopsABackgroundWorkflowFromTheJobsList` (`internal/testkit/web`, tag `scenario`); see the register. Two-lane proof of the integrated code: Stage 5.11 (P-59); its PR names the lane records. Lanes end (P-185): Stage 5.11 ran no qualifying lane; the two-lane proof of the integrated code is Stage 17.1's qualifying records. |
| 52.11 | DH-D-BOOT-10 |  |  |
| 52.12 | DH-D-BUNDLE-10 |  |  |
| 52.13 | DH-D-UISET-7, DH-D-UIWORK-6 |  | Not ticked: built by Stage 5.9, ticked at closure. Connections page `ui/connectionspage` (C199), mounted by `ui/settings/connections.go`: `TestConnectionsPage` (golden `testdata/connections.golden`; its web provider is a stub worded "no credential"), `TestAccountActionsByPhase`, `TestLinkAndUnlinkRoutes`, `TestFailedLinkShowsItsCodeOnly`, `TestPhasesUpdateOnTheStream`, `TestUnlinkAnswerOutlivesTheWait`, `TestConnectorsWithoutTheMCPFleet`, `TestConnectorActionsAsGiven`, `TestMountedPageListsTheConnectorsOfItsTree`, `TestSkillSetPhasesAndActions`, `TestWatchingReadsOnlyWhatItDraws`, `TestRowsBringTheirAnswerSlots` (also the first account or connector service mounted after the page was opened, and the last one withdrawn), `TestProviderChoiceKeepsAPendingLink` (`ui/settings`). Run node (C200): `TestRecordedBackgroundRunNode` (golden `testdata/run_node_job.golden` over a session recorded by the browser test, the user name in its paths replaced and its trailer resealed), `TestRunNodeWithoutASession`. Browser: `TestLaneConnectionsAndRunNode` (`internal/testkit/web`, tag `scenario`), run by the agent on Windows, headless Chrome, 2026-12-23: three failing runs while it was written (a missing catalogue item, a click racing a redraw, a sandbox launch timeout), then passes; it now also compares the run node's job id with the jobs list's row, and checks a hosted connector's row, a row that arrives on the stream with its answer slot, and an authorization link kept through the answer to a provider choice (a refusal there: the lane's layer cannot be saved over); not yet run on the hosted browser lane. H-16, H-17 and H-18 stay open until 52.14 is counted. |
| 52.14 | DH-D-BOOT-10 |  | Not ticked: rehearsed only, at 52abd6e6; see the Evidence record below. The counted run waits for DH-S-48 and the unbuilt stages of the entry line. |

## Scenarios

A `later` row is authored by this stage and runs at its DH-S-58 step; its result is recorded in [DH-S-58.md](DH-S-58.md).

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-BOOT-5 | 52.14 | Linux (WSL) | guarded | scratch homes and plugin dirs, pinned Chrome and the signed-in Claude Code route | 52abd6e | passed | [run record](runs/DH-S-52-guarded-wsl-52abd6e.txt) | Claude Code 2.1.346; Chromium 159.0.8154.59; Python 3.12.3 | signed-in-route |
| DH-E-EXT-3 | 52.14 | Linux (WSL) | guarded | scratch homes and plugin dirs, pinned Chrome and the signed-in Claude Code route | 52abd6e | passed | [run record](runs/DH-S-52-guarded-wsl-52abd6e.txt) | Claude Code 2.1.346; Chromium 159.0.8154.59; Python 3.12.3 | signed-in-route |
| DH-E-CONNECT-3 | 52.14 | Linux (WSL) | guarded | scratch homes and plugin dirs, pinned Chrome and the signed-in Claude Code route | 52abd6e | dropped (environment unavailable: hosted-oauth-mcp) | [preflight record](runs/DH-S-52-guarded-wsl-52abd6e.txt#preflight) |  | none |
| DH-E-UISET-5 | 52.14 | Linux (WSL) | guarded | scratch homes and plugin dirs, pinned Chrome and the signed-in Claude Code route | 52abd6e | dropped (environment unavailable: hosted-oauth-mcp) | [preflight record](runs/DH-S-52-guarded-wsl-52abd6e.txt#preflight) |  | none |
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
| 52.2 | One task ("Reply with the single word: ok") delegated to the installed Claude Code 2.1.346 (`claude.exe`, Windows 11) through `claudecode.Runner` as an owned child of a parent agent (host-launch confinement of the package tests) | Run settled `completed`, output `ok`, cleanup `ok`; `subagent/settled` carried usage input 2, cache read 23511, cache write 20291, output 4, total 43808; no child process left | Forge engineer agent (E9) | iteration 3 on 03c4119f | manual |
| 52.2 | The same task delegated to the installed Codex through `codex.Runner` | Blocked by preflight, not run: the npm `codex.cmd` shim is refused ("is a batch shim; configure the path of the codex executable itself"); the vendored `codex.exe` reports `codex-cli 0.153.0-alpha.6`, refused as `subagent/unavailable` (`llm/client-upgrade-required`, at least 0.153.4 required) before any task text was sent. Rerun on a Codex at or above 0.153.4. | Forge engineer agent (E9) | iteration 3 on 03c4119f | manual |

## Security review (P-37)

P-37 review of Stage 5.4's files (P-135): reviewer Forge's review crew on #820 (Stage 13.1), verdicts by Stage 13.1's agent in reviews/P-37.md at dae0334; reviewed commit dafe9616e49fc261f75c8a0e947e2fd72717fa33; files: src/harness/internal/connect/mcp/oauth/oauth.go, src/harness/internal/connect/mcp/oauth/link.go, src/harness/internal/connect/mcp/accounts.go, src/harness/internal/connect/mcp/connectors.go, src/harness/internal/connect/mcp/component.go, src/harness/internal/connect/mcp/bridge.go, src/harness/internal/connect/connector/connector.go, src/harness/internal/connect/connector/hosted/hosted.go, src/harness/internal/connect/connector/cliaccount/cliaccount.go, src/harness/internal/connect/connector/cliaccount/component.go, src/harness/internal/connect/connector/skillset/skillset.go, src/harness/internal/connect/connector/skillset/component.go, src/harness/internal/archtest/secrets.go; (1) pass; (2) pass; (3) pass; (4) pass; (5) pass.

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## Evidence record (impl.md sec. 7.3)

The 52.14 rehearsal of 2026-12-24, run by Stage 5.10's agent (P-213). All of it is in one runner
file, [runs/DH-S-52-guarded-wsl-52abd6e.txt](runs/DH-S-52-guarded-wsl-52abd6e.txt).

### Source and build identity

Commit `52abd6e69acdf51a4f11c5eeb3b782febc2c8a34` (pushed, clean tree); go1.27.5 linux/amd64; `dsh`
(tag `testhook`) SHA-256 `667713d7e4ef70a4e20b4601303322fd6ba666ac29906d930d29dfc2eb9af441`.
Stage 5.10 changed `src/harness` after this commit (the revocation at sign-out no longer ends with
the request, and P-219 (6)'s test file), so the rehearsal is owed again on its last head. This one
replaces an earlier rehearsal at `066b7d7e`.

### Environment and fixture

Ubuntu 24.04.5 on WSL2, kernel 6.18.64.2; scratch homes. `claude` in that distribution is a shim to
the owner's signed-in Windows `claude.exe` 2.1.346, so the model route ran in the owner's session on
the Windows side. No vendor key was used (D-M5-3).

### Exact tests and commands

```
harness-gate guarded --root ../.. --story harness:DSH-M5 --batch 52.14 --lane wsl --evidence <file>
```

Exit code 0; gates entry, require, inputs, build, preflight and scenarios passed.
`DSH_REQUIRE_SCENARIOS=DH-E-BOOT-5,DH-E-EXT-3`. Preflight `TestSignedInRoutePreflight/claude-code`
passed. Preflight of `service:hosted-oauth-mcp`: `DSH_HOSTED_OAUTH_MCP_URL` is unset, nobody
provided it, so its two scenarios started nothing; the `preflight:` line of the runner file is their
preflight record.

### Run identifiers

SHA-256 of the output, as the runner wrote it on the file's last line:
`2f03917631f3f1f935624d5dad41b37e9342e6be038ce75752721f6ce037457e`. Started 2026-12-24T08:52:05Z, ended
08:54:40Z.

### Results

- DH-E-BOOT-5 `TestAgentAttachesAPluginAfterConsent`: passed (42.50 s).
- DH-E-EXT-3 `TestAuthoredPluginNeedsApprovalToRun`: passed (91.11 s).
- DH-E-CONNECT-3, DH-E-UISET-5: dropped (environment unavailable: hosted-oauth-mcp).

### Cleanup evidence

| Scenario | Before | After |
| --- | --- | --- |
| DH-E-BOOT-5 | source `[dsh-plugin.json plugin.py]`; home `[]` | source unchanged; home `[attached]`, attached copies `[]` |
| DH-E-EXT-3 | home `[attached]`; authored `[]` | home `[attached]`, attached copies `[]`; authored `[dsh-plugin.json plugin.py]`, the agent's own work |

While DH-E-EXT-3 ran, the approved copy lay under `attached/<session>/`. Afterwards the `attached`
directory held no files. After the run the runner's scratch directory was gone and no process of it was
left (checked by hand). The runner's secret scan of the file passed.

### Open items

DH-E-CONNECT-3 and DH-E-UISET-5 need the owner's hosted OAuth MCP service (H-16, H-17 and H-18 stay
open). DH-D-BOOT-10 stays built, not done, until 52.14 is counted.

## ClosureRecord
