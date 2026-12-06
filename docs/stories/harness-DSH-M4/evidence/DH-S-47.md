# DH-S-47 evidence

Closure status: open

Evidence record of impl.md DH-S-47 for story `harness:DSH-M4`. Implementation-plan Stage 9.4 opens it: the known-limit rows of 47.9 to 47.15 and the D-7 inclusion (M4-C-24). Stage 9.3 (47.1 to 47.8) and Stage 9.5 (47.16, the link check and the exit table) add their rows to this record later.

**Kind.** Release, P0. Entry: DH-S-46 built, DH-S-32 and DH-S-39 closed (`closure` entry table). Neither holds yet. The Stage 9.4 work needs neither: it reads the merged ledger and tests product surfaces in process. DH-S-47 is **not** `built`.

## Publication set

The S47 publication set (C160) is built once, by `harness-trace limits` (`tools/harness-trace/limits.go`, `buildLimits`). It holds every row of the merged `docs/harness/trace/ledger.jsonl` with `stage: DH-S-47`, plus the fixed `d7Units` list, published under "Vendor contract gaps (D-7)". The builder reads merged rows, not `K1.jsonl`: `UP-DEBT-found.Q3.1` comes from `Q3.jsonl`. It fails on a duplicate id, on a row whose spec is not a known-limits area, on a D-7 id missing from the ledger, and on a platform limit with no row in register section 6. The listing is `tools/harness-trace/testdata/limits/set.golden`, one line per id: group, id, class, platform and ledger stage.

**Publication total: 177 + 2 = 179.** The plan states 178 + 2 = 180. Its 178 is the audit of 2026-11-30. On 2026-12-03, [DH-ADR-41](../../../harness/design.md#dh-adr-41) resolved `UP-DEBT-limit.packages.account.deepseek-account.1` (47.14), and the ledger now holds 177 DH-S-47 rows: 44 platform limits and 133 scope boundaries. Stage 9.3 records this change itself. The D-7 rows are not added to the ledger and keep `stage: DH-S-35`, `class: unresolved`. The set has 179 unique ids. Raised with the operator (`s47-publication-total`).

| Group | Page | Plan count | Ledger count | Platform limits | Scope boundaries | Delta |
| --- | --- | --- | --- | --- | --- | --- |
| 47.9 subagents and teams | [subagent-team](../../../harness/limits/subagent-team.md) | 26 | 26 | 0 | 26 | |
| 47.10 jobs, schedules, goals and plan mode | [jobs-schedule-goal-plan](../../../harness/limits/jobs-schedule-goal-plan.md) | 13 | 13 | 0 | 13 | |
| 47.11 context, compaction and skills | [context-compaction-skill](../../../harness/limits/context-compaction-skill.md) | 30 | 30 | 4 | 26 | |
| 47.12 mcp, language servers, web and connectors | [mcp-lsp-web-connector](../../../harness/limits/mcp-lsp-web-connector.md) | 19 | 19 | 7 | 12 | |
| 47.13 documents | [document-browser-computer](../../../harness/limits/document-browser-computer.md) | 3 | 3 | 1 | 2 | |
| 47.14 interactions and credentials | [interaction-credentials](../../../harness/limits/interaction-credentials.md) | 16 | 15 | 3 | 12 | -1: deepseek-account.1 resolved by DH-ADR-41 |
| 47.15 host and telemetry | [host-telemetry](../../../harness/limits/host-telemetry.md) | 2 | 2 | 0 | 2 | |
| D-7 vendor contract gaps | [vendor-contract-gaps](../../../harness/limits/vendor-contract-gaps.md) | 2 | 2 | (unresolved) | | |

The pages are generated (`go -C tools/harness-trace run . limits -groups 47.9,47.10,47.11,47.12,47.13,47.14,47.15,D-7`, with `GOWORK=off`). Each row has an anchor equal to its id, its class, its platform, the ledger reason as the page text, and a link to its area specification. `TestLimitPagesMatchTheSet` fails when a committed page differs from the set.

**Platforms (M4-C-21).** A platform is taken from the "Platform or third party" column of [register section 6](../../../harness/debt/carried-core.md#6-platform-limits) (`limitPlatforms`). Go-runtime limits, third parties and every scope boundary are `any`. In 47.9 to 47.15, one row is not `any`: `UP-DEBT-limit.packages.context.tmux-context.5`, which is `windows` ("the contributor does nothing on Windows"). Both D-7 rows are `any`. Section 6 also has the label "macOS and Windows" (47.6, Stage 9.3). The builder maps it to `macos+windows`, a value the 9.3 platform list does not have; Stage 9.3 decides it.

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 47.9, 47.10 | Page text | Stage 9.4 iterations 1 to 3 (working tree) | 26 and 13 rows, all scope boundaries. In 47.9, 16 rows describe the external subagent providers (ACP, Claude Code, Codex, SDK child), which the area specification places at P2 and this release does not ship. The tool component starts only `local.Spawn` and `local.Fork`. The page marks those rows "Planned (P2), not in this release" (`limitPlanned` in the builder). |
| 47.11 | Page text | Stage 9.4 iteration 1 (working tree) | 30 rows. Platform limits: shells, model providers, tmux (`windows`), LibreOffice. |
| 47.12 to 47.15 | Page text and surfaces | Stage 9.4 iterations 1 to 3 (working tree) | 19, 3, 15 and 2 rows. The 7 platform limits of 47.12 are Linear, language servers, the Go MCP SDK, text encodings and vendor model-backed search (3 rows). Ten rows describe features the area specifications place at P2, whose packages are absent, and the pages mark them "Planned (P2), not in this release" with a link to the deliverable: in 47.12, the connector rows `cli-account.6` and `linear.7` ([DH-D-CONNECT-9](../../../harness/areas/mcp-lsp-web-connector.md#dh-d-connect-9), `connect/connector`), `tool-lsp.2` ([DH-D-CONNECT-5](../../../harness/areas/mcp-lsp-web-connector.md#dh-d-connect-5), `connect/lsp`) and `web-search-deepseek.1`, `.5`, `.6` ([DH-D-CONNECT-11](../../../harness/areas/mcp-lsp-web-connector.md#dh-d-connect-11), `connect/web/deepseeksearch`); in 47.13, `browser-use.2` and `computer-use.2` ([DH-D-MEDIA-5, -6](../../../harness/areas/document-browser-computer.md#dh-d-media-5), `media/browser`, `media/computer`); in 47.15, `open-in-app.3` ([DH-D-HOST-9](../../../harness/areas/host-telemetry.md#dh-d-host-9), `host/openpath`) and `product-telemetry-otel.2` ([DH-D-HOST-6](../../../harness/areas/host-telemetry.md#dh-d-host-6), `host/telemetry/report`; the shipped OTLP log exporter is not this feature). Each document tool reports `unavailable` and names `soffice` (`TestDocumentToolsNameTheMissingProgram`). The permissions page names the design.md section 6 gaps that the sandbox reports on this machine, in the card `permissions-exposed` (`TestPermissionsNameTheGapsOnThisMachine`, and through the mounted component, `TestSettingsComponentShowsTheSandboxGapsOfItsTree`). |
| D-7 (M4-C-24) | Inclusion of 2 DH-S-35 rows | Stage 9.4 iteration 1 (working tree) | `d7Units` in `tools/harness-trace/limits.go`. `TestLimitsD7RowsArePublishedOnce` checks each id appears once, its group, its ledger stage DH-S-35 and its page description. The model picker draws no effort selector for the vendor route (`TestPicker`, DH-T-UICHAT-15). A business code reaches the turn as `llm/server` with the code in its message (`TestDeepSeekBusinessCodeIsGenericProviderError`). Before this stage, a 200 JSON reply reached the stream decoder and ended as `llm/stream-closed`, without the code. |

## Scenarios

The results are in two tables. Table 1 lists what ran and passed on the working tree. Table 2 lists the required scenarios that have not run, with the reason. A check in table 1 does not close a scenario in table 2. In particular, the count checks pass against the committed ledger (15 rows for 47.14, 179 ids). That is not the plan's scenario at 16 and 180.

### 1. Ran and passed

| Scenario or check | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Local check: per-area counts on the committed ledger (26, 13, 30, 19, 3, **15**, 2) | Windows | local | local check, not the required scenario | dev workstation | Stage 9.4 iteration 2 (working tree) | passed | `TestLimitsAreaCounts` (`GOWORK=off go -C tools/harness-trace test .`) |
| Local check: D-7 ids are in the set exactly once, under D-7, at ledger stage DH-S-35; the set has **179** ids | Windows | local | local check, not the required scenario | dev workstation | Stage 9.4 iteration 2 (working tree) | passed | `TestLimitsD7RowsArePublishedOnce`, `TestLimitsSetEqualsGolden` against `tools/harness-trace/testdata/limits/set.golden` |
| Builder reads the merged ledger; refuses a broken set | Windows | local | required | dev workstation | Stage 9.4 iteration 2 (working tree) | passed | `TestLimitsReadTheMergedLedger`, `TestLimitsRefuseABrokenSet` |
| Rows of P2 features are marked planned, and those features do not ship | Windows | local | local check | dev workstation | Stage 9.4 iteration 3 (working tree) | passed | `TestPlannedFeaturesAreNotShipped`: 26 rows carry "Planned (P2), not in this release" with a link to their deliverable: 16 in 47.9 (ACP, Claude Code, Codex, SDK child; [DH-D-SUBAGENT-7, -8](../../../harness/areas/subagent-team.md#dh-d-subagent-7)), 6 in 47.12 (DH-D-CONNECT-5, -9, -11), 2 in 47.13 (DH-D-MEDIA-5, -6) and 2 in 47.15 (DH-D-HOST-6, -9). For each mark, the package is absent from `src/harness/internal`, the linked deliverable says `**Priority.** P2` and names that package, and the mark matches at least one row. Every other row of every group is unmarked |
| Vendor business code surfaces as the generic error | Windows | local | required | dev workstation | Stage 9.4 iteration 2 (working tree) | passed | `TestDeepSeekBusinessCodeIsGenericProviderError` (`go -C src/harness test ./internal/llm/`): an `httptest.Server` returns HTTP 200 with code `40001` in the error envelope and in the `biz_code` envelope |
| Missing program named | Windows | local | required | dev workstation | Stage 9.4 iteration 2 (working tree) | passed | `TestDocumentToolsNameTheMissingProgram` (`go -C src/harness test ./internal/media/office/tools/`): `PATH` is an empty directory, and render, convert and recalculate each return `office/unavailable` with "searched soffice on PATH" |
| Permissions page names the gaps | Windows | local | required | dev workstation | Stage 9.4 iteration 2 (working tree) | passed | `TestSettingsComponentShowsTheSandboxGapsOfItsTree` mounts `ui.settings` over host.web, host.stream, the permission service and a sandbox service, then loads `/settings?section=permissions`. With the sandbox's gaps the page names them; with no gap it says "none"; with no sandbox service it draws no card. The test fails if the component stops wiring `Deps.Exposed`. `TestPermissionsNameTheGapsOnThisMachine` covers the card itself (`go -C src/harness test ./internal/ui/settings/`). |

### 2. Required scenarios not run

| Scenario | Threshold as the plan states it | Result | Reason |
| --- | --- | --- | --- |
| Per-area counts from the ledger | 26, 13, 30, 19, 3, 16, 2 | not run: awaiting operator decision `s47-publication-total` | The committed ledger holds 15 rows for 47.14, because DH-ADR-41 resolved `deepseek-account.1`. The threshold is stale, not the ledger. The resolved row is not restored to meet it. |
| D-7 rows are members of the publication set exactly once | 180 unique ids | not run: awaiting operator decision `s47-publication-total` | The D-7 half (each id once) passes in table 1. The total of 180 does not hold on the committed ledger (179). |
| Rows observed on their platform (47.9 to 47.15, D-7), M4-C-21 | each row observed on its platform: WSL for `any`, Windows for `tmux-context.5` | not run: awaiting a signed release candidate | DH-S-46 signing and release are parked for the operator. The lanes run on that candidate's final commit and record the run id, platform, command and observed text for each row. Windows package tests do not substitute for them. |