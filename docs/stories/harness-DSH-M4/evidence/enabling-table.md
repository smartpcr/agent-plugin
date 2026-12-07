# harness:DSH-M4 enabling table

The release's enabling table (tech-spec sec. 4.4, M4-DOD-7, M4-O-17). The first signed public release
enables a feature **only on the platforms where its scenarios passed** (impl.md sec. 3.3 M4 row, sec. 1.4
rule 7). A feature is enabled on a platform only by a recorded `passed` row of its proving scenarios in
this directory's `DH-S-<n>.md` records; a failed or unrun proving row leaves it disabled with the row id as
its reason, and keeps its stage open (M4-DIS-8, M4-DOD-3). An acceptance-candidate boot never changes this
table. Record format: [README.md](README.md).

"Disabled" means no reachable control in the CLI, the API or the UI, and the configuration key, if any,
refuses to enable it with a message that names the reason (INV-14).

The three `acp` and `sdk-minimal` rows are regenerated from the DH-E-BUNDLE-5 rows of
[DH-S-39.md](DH-S-39.md) (`closure.S39ProfileStates`, `closure.RegenerateProfiles`; step 39.14): a
platform is enabled only by one `pass` row carrying its commit, the `owner-runtime-key` credential and
its run record, and `TestS39CommittedProfileRows` fails when this table and that record disagree. The boot reads the same
decision from `profile.Recorded()`, which `TestRecordedFollowsEnablingTable` holds equal to these rows.

The DH-S-40..DH-S-46 rows (the UI and release features) are regenerated from the ClosureRecord of
[DH-S-48.md](DH-S-48.md) (`closure.S48Features`, `closure.RegenerateS48Features`; Stage 10.5,
M4-I-10): every DH-S-48 scenario proves exactly one of these features, and a feature is enabled on
Linux or Windows only when each of its proving rows there reads `pass` from a real run with its run id
and commit (the closure's own row rule, M4-C-20). A failed or unrun proving row leaves it disabled,
naming the row; macOS stays disabled (D-2). `TestS48CommittedFeatureRows` fails when this table and
that record disagree.

## Disabled at M4 regardless of platform (tech-spec sec. 4.4)

| ID | Disabled at M4 | Because | Lifted by (M5 tech-spec sec. 2.3) |
|---|---|---|---|
| M4-DIS-1 | Withdrawn by [DH-ADR-41](../../../harness/design.md#dh-adr-41): there is no vendor-account sign-in to enable | -- | none |
| M4-DIS-2 | The host-status page's update path (DH-D-WEBAPP-5) | `DH-E-WEBAPP-3` runs at 50.9 | M5-L-2 |
| M4-DIS-3 | Held-open P1 parts: DH-D-HUMAN-10 (H-15), DH-D-UISET-7 (H-16, H-17), DH-D-UIWORK-6 (H-18), DH-D-UISIDE-9 (H-20) | Their P2 halves are M5 | M5-L-3 |
| M4-DIS-4 | P1 parts proven only together with P2 work: DH-D-HOST-4..6, DH-D-UISET-3, DH-D-HUMAN-10, DH-D-UIWORK-4, -6, -7 | `DH-E-HOST-3`, `DH-E-UISET-2`, `DH-E-HUMAN-5`, `DH-E-UIWORK-2` run in DH-S-58 | M5-L-4 |
| M4-DIS-5 | P2 features: model-attached plugin, `isolation: worktree` (DH-D-SUBAGENT-10, proven by `DH-E-SUBAGENT-7` at 54.7; ordinary delegation, DH-D-SUBAGENT-6, is not affected -- M4-I-6), `dsh update` | Not part of M4 | M5-L-5 |
| M4-DIS-6 | Retired (iteration 2): DH-D-SUBAGENT-6 is **not** disabled at M4; see M4-I-6 | -- | -- |
| M4-DIS-7 | Every feature on macOS, and Safari-specific behaviour | Owner decision D-2: macOS and Safari rows are `not run (macos-return-stage)` (M4-C-3); no macOS asset is published (D-4) | A later owner decision returning macOS |
| M4-DIS-8 | Not a disabling entry: failed or unrun M4 scenarios | A failed or unrun M4 scenario is **not** handled by disabling: it keeps its stage open (M4-DOD-3), and M4 is not reached | -- |

## Per feature and platform

One row per feature and platform. `pending` until the stage that proves the feature records its rows; it
then reads `enabled (<scenario ids>, DH-S-<n> record)` or `disabled (<row id>: <result>)`. macOS is fixed to
`disabled (D-2)` (M4-DIS-7, M4-C-3). DH-S-47's known-limit pages are published rows, not features, and are
not listed.

| Feature | Built in | Proving rows (tech-spec sec. 2) | Platform | State | Reason |
|---|---|---|---|---|---|
| Providers, sessions and views at parity | DH-S-23 | DH-E-LLM-2, DH-E-LLM-4, DH-E-VIEW-3 (S32); DH-E-STORAGE-2 (23.14) | Linux | disabled (DH-E-LLM-2, DH-E-LLM-4, DH-E-VIEW-3: not run (entry refused)) | DH-S-32 ClosureRecord: 0 of 17 rows `pass`; DH-S-32 open (M4-DOD-3) |
| Providers, sessions and views at parity | DH-S-23 | DH-E-LLM-2, DH-E-LLM-4, DH-E-VIEW-3 (S32); DH-E-STORAGE-2 (23.14) | Windows | pending |  |
| Providers, sessions and views at parity | DH-S-23 | DH-E-LLM-2, DH-E-LLM-4, DH-E-VIEW-3 (S32); DH-E-STORAGE-2 (23.14) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| File features, task list and loop reminders | DH-S-24 | S32/S39 scenarios that use them | Linux | pending |  |
| File features, task list and loop reminders | DH-S-24 | S32/S39 scenarios that use them | Windows | pending |  |
| File features, task list and loop reminders | DH-S-24 | S32/S39 scenarios that use them | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| Context under pressure, and skills | DH-S-25 | DH-E-CONTEXT-1/3/4/5, DH-E-UTIL-4 (S32) | Linux | disabled (DH-E-CONTEXT-1, DH-E-CONTEXT-3, DH-E-CONTEXT-4, DH-E-CONTEXT-5: not run (entry refused)) | DH-S-32 ClosureRecord: 0 of 17 rows `pass`; DH-S-32 open (M4-DOD-3) |
| Context under pressure, and skills | DH-S-25 | DH-E-CONTEXT-1/3/4/5, DH-E-UTIL-4 (S32) | Windows | disabled (DH-E-UTIL-4 [Windows]: not run (entry refused)) | DH-S-32 ClosureRecord: 0 of 17 rows `pass`; DH-S-32 open (M4-DOD-3) |
| Context under pressure, and skills | DH-S-25 | DH-E-CONTEXT-1/3/4/5, DH-E-UTIL-4 (S32) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| Jobs registry and the tool command line | DH-S-26 | DH-E-JOBS-2 (30.8), DH-E-JOBS-3/4 (S32), DH-E-PTC-* | Linux | disabled (DH-E-JOBS-3, DH-E-JOBS-4, DH-E-PTC-1, DH-E-PTC-5, DH-E-JOBS-1, DH-E-PTC-2, DH-E-PTC-3, DH-E-PTC-4: not run (entry refused)) | DH-S-32 ClosureRecord: 0 of 17 rows `pass`; DH-S-32 open (M4-DOD-3); DH-S-39 ClosureRecord: 0 of 70 required rows `pass`; DH-S-39 open (M4-DOD-3) |
| Jobs registry and the tool command line | DH-S-26 | DH-E-JOBS-2 (30.8), DH-E-JOBS-3/4 (S32), DH-E-PTC-* | Windows | disabled (DH-E-JOBS-1, DH-E-PTC-2, DH-E-PTC-3, DH-E-PTC-4: not run (entry refused)) | DH-S-39 ClosureRecord: 0 of 70 required rows `pass`; DH-S-39 open (M4-DOD-3) |
| Jobs registry and the tool command line | DH-S-26 | DH-E-JOBS-2 (30.8), DH-E-JOBS-3/4 (S32), DH-E-PTC-* | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| Terminals, persistent shells and the sandboxes | DH-S-27 | 27.8, 27.9 guarded; DH-E-SANDBOX-2/3/5, DH-E-EXEC-* (S39) | Linux | disabled (DH-E-SANDBOX-2, DH-E-SANDBOX-5, DH-E-EXEC-4, DH-E-EXEC-8: not run (entry refused)) | DH-S-39 ClosureRecord: 0 of 70 required rows `pass`; DH-S-39 open (M4-DOD-3) |
| Terminals, persistent shells and the sandboxes | DH-S-27 | 27.8, 27.9 guarded; DH-E-SANDBOX-2/3/5, DH-E-EXEC-* (S39) | Windows | disabled (DH-E-SANDBOX-5, DH-E-EXEC-3, DH-E-EXEC-6, DH-E-EXEC-7, DH-E-EXEC-8: not run (entry refused)) | DH-S-39 ClosureRecord: 0 of 70 required rows `pass`; DH-S-39 open (M4-DOD-3) |
| Terminals, persistent shells and the sandboxes | DH-S-27 | 27.8, 27.9 guarded; DH-E-SANDBOX-2/3/5, DH-E-EXEC-* (S39) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| The remote world over SSH | DH-S-28 | 28.3 guarded | Linux | pending |  |
| The remote world over SSH | DH-S-28 | 28.3 guarded | Windows | pending |  |
| The remote world over SSH | DH-S-28 | 28.3 guarded | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| Subagents and teams | DH-S-29 | DH-E-SUBAGENT-1/3/6 (S32) | Linux | disabled (DH-E-SUBAGENT-1, DH-E-SUBAGENT-2, DH-E-SUBAGENT-3, DH-E-SUBAGENT-6: not run (entry refused)) | DH-S-32 ClosureRecord: 0 of 17 rows `pass`; DH-S-32 open (M4-DOD-3) |
| Subagents and teams | DH-S-29 | DH-E-SUBAGENT-1/3/6 (S32) | Windows | pending |  |
| Subagents and teams | DH-S-29 | DH-E-SUBAGENT-1/3/6 (S32) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| Schedules, goals and plan mode | DH-S-30 | 30.8 guarded | Linux | pending |  |
| Schedules, goals and plan mode | DH-S-30 | 30.8 guarded | Windows | pending |  |
| Schedules, goals and plan mode | DH-S-30 | 30.8 guarded | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| Workflows | DH-S-31 | DH-E-PTC-1/5 (S32) | Linux | disabled (DH-E-PTC-1, DH-E-PTC-5: not run (entry refused)) | DH-S-32 ClosureRecord: 0 of 17 rows `pass`; DH-S-32 open (M4-DOD-3) |
| Workflows | DH-S-31 | DH-E-PTC-1/5 (S32) | Windows | pending |  |
| Workflows | DH-S-31 | DH-E-PTC-1/5 (S32) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| MCP servers and web access | DH-S-33 | DH-E-CONNECT-*, DH-E-EXT-* (S39) | Linux | disabled (DH-E-CONNECT-1, DH-E-CONNECT-5, DH-E-CONNECT-6, DH-E-CONNECT-7, DH-E-EXT-1, DH-E-EXT-2, DH-E-EXT-4: not run (entry refused)) | DH-S-39 ClosureRecord: 0 of 70 required rows `pass`; DH-S-39 open (M4-DOD-3) |
| MCP servers and web access | DH-S-33 | DH-E-CONNECT-*, DH-E-EXT-* (S39) | Windows | disabled (DH-E-CONNECT-1, DH-E-CONNECT-5, DH-E-CONNECT-6, DH-E-CONNECT-7, DH-E-EXT-1, DH-E-EXT-2, DH-E-EXT-4: not run (entry refused)) | DH-S-39 ClosureRecord: 0 of 70 required rows `pass`; DH-S-39 open (M4-DOD-3) |
| MCP servers and web access | DH-S-33 | DH-E-CONNECT-*, DH-E-EXT-* (S39) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| Plugin processes | DH-S-34 | 34.9 guarded; DH-E-EXT-* (S39) | Linux | disabled (DH-E-EXT-1, DH-E-EXT-2, DH-E-EXT-4: not run (entry refused)) | DH-S-39 ClosureRecord: 0 of 70 required rows `pass`; DH-S-39 open (M4-DOD-3) |
| Plugin processes | DH-S-34 | 34.9 guarded; DH-E-EXT-* (S39) | Windows | disabled (DH-E-EXT-1, DH-E-EXT-2, DH-E-EXT-4: not run (entry refused)) | DH-S-39 ClosureRecord: 0 of 70 required rows `pass`; DH-S-39 open (M4-DOD-3) |
| Plugin processes | DH-S-34 | 34.9 guarded; DH-E-EXT-* (S39) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| Keychain and vendor services | DH-S-35 | 35.7 guarded; DH-E-CONNECT-* (S39) | Linux | disabled (DH-E-CONNECT-1, DH-E-CONNECT-5, DH-E-CONNECT-6, DH-E-CONNECT-7: not run (entry refused)) | DH-S-39 ClosureRecord: 0 of 70 required rows `pass`; DH-S-39 open (M4-DOD-3) |
| Keychain and vendor services | DH-S-35 | 35.7 guarded; DH-E-CONNECT-* (S39) | Windows | disabled (DH-E-CONNECT-1, DH-E-CONNECT-5, DH-E-CONNECT-6, DH-E-CONNECT-7: not run (entry refused)) | DH-S-39 ClosureRecord: 0 of 70 required rows `pass`; DH-S-39 open (M4-DOD-3) |
| Keychain and vendor services | DH-S-35 | 35.7 guarded; DH-E-CONNECT-* (S39) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| Office documents | DH-S-36 | DH-E-MEDIA-1..3 (S39) | Linux | disabled (DH-E-MEDIA-1, DH-E-MEDIA-3: not run (entry refused)) | DH-S-39 ClosureRecord: 0 of 70 required rows `pass`; DH-S-39 open (M4-DOD-3) |
| Office documents | DH-S-36 | DH-E-MEDIA-1..3 (S39) | Windows | disabled (DH-E-MEDIA-2, DH-E-MEDIA-3: not run (entry refused)) | DH-S-39 ClosureRecord: 0 of 70 required rows `pass`; DH-S-39 open (M4-DOD-3) |
| Office documents | DH-S-36 | DH-E-MEDIA-1..3 (S39) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| Protocol clients: ACP, the Python SDK and the protocol reference | DH-S-37 | DH-E-ACPSDK-1, DH-E-PYSDK-1..3, DH-E-SDK-2/3 (S39) | Linux | disabled (DH-E-ACPSDK-1, DH-E-PYSDK-1, DH-E-PYSDK-2, DH-E-PYSDK-3, DH-E-SDK-2, DH-E-SDK-3: not run (entry refused)) | DH-S-39 ClosureRecord: 0 of 70 required rows `pass`; DH-S-39 open (M4-DOD-3) |
| Protocol clients: ACP, the Python SDK and the protocol reference | DH-S-37 | DH-E-ACPSDK-1, DH-E-PYSDK-1..3, DH-E-SDK-2/3 (S39) | Windows | disabled (DH-E-ACPSDK-1, DH-E-PYSDK-1, DH-E-PYSDK-2, DH-E-PYSDK-3, DH-E-SDK-2, DH-E-SDK-3: not run (entry refused)) | DH-S-39 ClosureRecord: 0 of 70 required rows `pass`; DH-S-39 open (M4-DOD-3) |
| Protocol clients: ACP, the Python SDK and the protocol reference | DH-S-37 | DH-E-ACPSDK-1, DH-E-PYSDK-1..3, DH-E-SDK-2/3 (S39) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| Profiles `acp` and `sdk-minimal` | DH-S-39 | DH-E-BUNDLE-5 (39.14) | Linux | disabled (DH-E-BUNDLE-5: not run (entry refused)) | DH-S-39 record: no `pass` of DH-E-BUNDLE-5 on Linux; DH-S-39 open (M4-DOD-3) |
| Profiles `acp` and `sdk-minimal` | DH-S-39 | DH-E-BUNDLE-5 (39.14) | Windows | disabled (DH-E-BUNDLE-5: not run (entry refused)) | DH-S-39 record: no `pass` of DH-E-BUNDLE-5 on Windows; DH-S-39 open (M4-DOD-3) |
| Profiles `acp` and `sdk-minimal` | DH-S-39 | DH-E-BUNDLE-5 (39.14) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| Operations: admin commands and the cleanup watchdog | DH-S-38 | 38.4 guarded; DH-E-CLI-3 (S39) | Linux | disabled (DH-E-CLI-3: not run (entry refused)) | DH-S-39 ClosureRecord: 0 of 70 required rows `pass`; DH-S-39 open (M4-DOD-3) |
| Operations: admin commands and the cleanup watchdog | DH-S-38 | 38.4 guarded; DH-E-CLI-3 (S39) | Windows | disabled (DH-E-CLI-3: not run (entry refused)) | DH-S-39 ClosureRecord: 0 of 70 required rows `pass`; DH-S-39 open (M4-DOD-3) |
| Operations: admin commands and the cleanup watchdog | DH-S-38 | 38.4 guarded; DH-E-CLI-3 (S39) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| UI services: jobs, settings, terminals, files and widgets | DH-S-40 | DH-E-API-3, DH-E-API-4, DH-E-API-5, DH-E-UICORE-4, DH-E-UIKIT-3, DH-E-GOUISTACK-3, DH-E-GOUISTACK-4 (DH-S-48 ClosureRecord) | Linux | disabled (DH-E-API-3, DH-E-API-4, DH-E-API-5, DH-E-UICORE-4, DH-E-UIKIT-3, DH-E-GOUISTACK-3, DH-E-GOUISTACK-4: not run (entry refused)) | DH-S-48 ClosureRecord: 0 of 74 required rows `pass`; DH-S-48 open (M4-DOD-3) |
| UI services: jobs, settings, terminals, files and widgets | DH-S-40 | DH-E-API-3, DH-E-API-4, DH-E-API-5, DH-E-UICORE-4, DH-E-UIKIT-3, DH-E-GOUISTACK-3, DH-E-GOUISTACK-4 (DH-S-48 ClosureRecord) | Windows | disabled (DH-E-API-3, DH-E-API-4, DH-E-API-5, DH-E-UICORE-4, DH-E-UIKIT-3, DH-E-GOUISTACK-3, DH-E-GOUISTACK-4: not run (entry refused)) | DH-S-48 ClosureRecord: 0 of 74 required rows `pass`; DH-S-48 open (M4-DOD-3) |
| UI services: jobs, settings, terminals, files and widgets | DH-S-40 | DH-E-API-3, DH-E-API-4, DH-E-API-5, DH-E-UICORE-4, DH-E-UIKIT-3, DH-E-GOUISTACK-3, DH-E-GOUISTACK-4 (DH-S-48 ClosureRecord) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| Chat and conversation | DH-S-41 | DH-E-UICHAT-1, DH-E-UICHAT-2, DH-E-UICHAT-3, DH-E-UICHAT-4, DH-E-LEXICAL-1, DH-E-UICONV-2, DH-E-UICONV-3, DH-E-UICONV-6, DH-E-JOBS-5, DH-E-LLM-5, DH-E-BUNDLE-1, DH-E-BUNDLE-2 (DH-S-48 ClosureRecord) | Linux | disabled (DH-E-UICHAT-1, DH-E-UICHAT-2, DH-E-UICHAT-3, DH-E-UICHAT-4, DH-E-LEXICAL-1, DH-E-UICONV-2, DH-E-UICONV-3, DH-E-UICONV-6, DH-E-JOBS-5, DH-E-LLM-5, DH-E-BUNDLE-1, DH-E-BUNDLE-2: not run (entry refused)) | DH-S-48 ClosureRecord: 0 of 74 required rows `pass`; DH-S-48 open (M4-DOD-3) |
| Chat and conversation | DH-S-41 | DH-E-UICHAT-1, DH-E-UICHAT-2, DH-E-UICHAT-3, DH-E-UICHAT-4, DH-E-LEXICAL-1, DH-E-UICONV-2, DH-E-UICONV-3, DH-E-UICONV-6, DH-E-JOBS-5, DH-E-LLM-5, DH-E-BUNDLE-1, DH-E-BUNDLE-2 (DH-S-48 ClosureRecord) | Windows | disabled (DH-E-UICHAT-1, DH-E-UICHAT-2, DH-E-UICHAT-3, DH-E-UICHAT-4, DH-E-LEXICAL-1, DH-E-UICONV-2, DH-E-UICONV-3, DH-E-UICONV-6, DH-E-JOBS-5, DH-E-LLM-5, DH-E-BUNDLE-1, DH-E-BUNDLE-2: not run (entry refused)) | DH-S-48 ClosureRecord: 0 of 74 required rows `pass`; DH-S-48 open (M4-DOD-3) |
| Chat and conversation | DH-S-41 | DH-E-UICHAT-1, DH-E-UICHAT-2, DH-E-UICHAT-3, DH-E-UICHAT-4, DH-E-LEXICAL-1, DH-E-UICONV-2, DH-E-UICONV-3, DH-E-UICONV-6, DH-E-JOBS-5, DH-E-LLM-5, DH-E-BUNDLE-1, DH-E-BUNDLE-2 (DH-S-48 ClosureRecord) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| Sidebar, side panel, files, previews and terminals | DH-S-42 | 42.8 guarded; DH-E-UISIDE-2, DH-E-UISIDE-3, DH-E-UISIDE-5, DH-E-EXEC-9 (DH-S-48 ClosureRecord) | Linux | disabled (DH-E-UISIDE-2, DH-E-UISIDE-3, DH-E-UISIDE-5, DH-E-EXEC-9: not run (entry refused)) | DH-S-48 ClosureRecord: 0 of 74 required rows `pass`; DH-S-48 open (M4-DOD-3) |
| Sidebar, side panel, files, previews and terminals | DH-S-42 | 42.8 guarded; DH-E-UISIDE-2, DH-E-UISIDE-3, DH-E-UISIDE-5, DH-E-EXEC-9 (DH-S-48 ClosureRecord) | Windows | disabled (DH-E-UISIDE-2, DH-E-UISIDE-3, DH-E-UISIDE-5, DH-E-EXEC-9: not run (entry refused)) | DH-S-48 ClosureRecord: 0 of 74 required rows `pass`; DH-S-48 open (M4-DOD-3) |
| Sidebar, side panel, files, previews and terminals | DH-S-42 | 42.8 guarded; DH-E-UISIDE-2, DH-E-UISIDE-3, DH-E-UISIDE-5, DH-E-EXEC-9 (DH-S-48 ClosureRecord) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| Settings, providers, plugins, permissions and skills pages | DH-S-43 | 43.9 guarded; DH-E-UISET-6, DH-E-HOST-6 (DH-S-48 ClosureRecord) | Linux | disabled (DH-E-UISET-6, DH-E-HOST-6: not run (entry refused)) | DH-S-48 ClosureRecord: 0 of 74 required rows `pass`; DH-S-48 open (M4-DOD-3) |
| Settings, providers, plugins, permissions and skills pages | DH-S-43 | 43.9 guarded; DH-E-UISET-6, DH-E-HOST-6 (DH-S-48 ClosureRecord) | Windows | disabled (DH-E-UISET-6, DH-E-HOST-6: not run (entry refused)) | DH-S-48 ClosureRecord: 0 of 74 required rows `pass`; DH-S-48 open (M4-DOD-3) |
| Settings, providers, plugins, permissions and skills pages | DH-S-43 | 43.9 guarded; DH-E-UISET-6, DH-E-HOST-6 (DH-S-48 ClosureRecord) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| Work views | DH-S-44 | DH-E-UIWORK-1, DH-E-UIWORK-3, DH-E-UIWORK-4, DH-E-UIWORK-5, DH-E-FS-6, DH-E-VIEW-6 (DH-S-48 ClosureRecord) | Linux | disabled (DH-E-UIWORK-1, DH-E-UIWORK-3, DH-E-UIWORK-4, DH-E-UIWORK-5, DH-E-FS-6, DH-E-VIEW-6: not run (entry refused)) | DH-S-48 ClosureRecord: 0 of 74 required rows `pass`; DH-S-48 open (M4-DOD-3) |
| Work views | DH-S-44 | DH-E-UIWORK-1, DH-E-UIWORK-3, DH-E-UIWORK-4, DH-E-UIWORK-5, DH-E-FS-6, DH-E-VIEW-6 (DH-S-48 ClosureRecord) | Windows | disabled (DH-E-UIWORK-1, DH-E-UIWORK-3, DH-E-UIWORK-4, DH-E-UIWORK-5, DH-E-FS-6, DH-E-VIEW-6: not run (entry refused)) | DH-S-48 ClosureRecord: 0 of 74 required rows `pass`; DH-S-48 open (M4-DOD-3) |
| Work views | DH-S-44 | DH-E-UIWORK-1, DH-E-UIWORK-3, DH-E-UIWORK-4, DH-E-UIWORK-5, DH-E-FS-6, DH-E-VIEW-6 (DH-S-48 ClosureRecord) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| The web product (first run, installable window) | DH-S-45 | DH-E-WEBAPP-1, DH-E-WEBAPP-2, DH-E-WEBAPP-4, DH-E-WEBAPP-6, DH-E-UICONV-7 (DH-S-48 ClosureRecord) | Linux | disabled (DH-E-WEBAPP-1, DH-E-WEBAPP-2, DH-E-WEBAPP-4: not run (entry refused)) | DH-S-48 ClosureRecord: 0 of 74 required rows `pass`; DH-S-48 open (M4-DOD-3) |
| The web product (first run, installable window) | DH-S-45 | DH-E-WEBAPP-1, DH-E-WEBAPP-2, DH-E-WEBAPP-4, DH-E-WEBAPP-6, DH-E-UICONV-7 (DH-S-48 ClosureRecord) | Windows | disabled (DH-E-WEBAPP-1, DH-E-WEBAPP-2, DH-E-WEBAPP-4, DH-E-WEBAPP-6, DH-E-UICONV-7: not run (entry refused)) | DH-S-48 ClosureRecord: 0 of 74 required rows `pass`; DH-S-48 open (M4-DOD-3) |
| The web product (first run, installable window) | DH-S-45 | DH-E-WEBAPP-1, DH-E-WEBAPP-2, DH-E-WEBAPP-4, DH-E-WEBAPP-6, DH-E-UICONV-7 (DH-S-48 ClosureRecord) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
| Signed release, documentation website and operator lifecycle | DH-S-46 | 46.7 guarded; DH-E-ELECTRONBUILDER-1, DH-E-BUNDLE-4, DH-E-UTIL-3, DH-E-JOBS-6 (DH-S-48 ClosureRecord) | Linux | disabled (DH-E-BUNDLE-4: not run (entry refused)) | DH-S-48 ClosureRecord: 0 of 74 required rows `pass`; DH-S-48 open (M4-DOD-3) |
| Signed release, documentation website and operator lifecycle | DH-S-46 | 46.7 guarded; DH-E-ELECTRONBUILDER-1, DH-E-BUNDLE-4, DH-E-UTIL-3, DH-E-JOBS-6 (DH-S-48 ClosureRecord) | Windows | disabled (DH-E-BUNDLE-4, DH-E-UTIL-3, DH-E-JOBS-6: not run (entry refused)) | DH-S-48 ClosureRecord: 0 of 74 required rows `pass`; DH-S-48 open (M4-DOD-3) |
| Signed release, documentation website and operator lifecycle | DH-S-46 | 46.7 guarded; DH-E-ELECTRONBUILDER-1, DH-E-BUNDLE-4, DH-E-UTIL-3, DH-E-JOBS-6 (DH-S-48 ClosureRecord) | macOS | disabled (D-2) | M4-DIS-7: macOS rows are `not run (macos-return-stage)` |
