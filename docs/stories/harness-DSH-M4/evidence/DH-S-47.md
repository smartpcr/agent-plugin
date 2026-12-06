# DH-S-47 evidence

Closure status: open

Evidence record of impl.md DH-S-47 for story `harness:DSH-M4`. It covers implementation-plan Stage 9.3 (steps 47.1 to 47.8: tools, model providers, session store, session views, filesystem, execution, sandbox and SSH, script calling and workflows). Stages 9.4 (47.9 to 47.15, the D-7 rows) and 9.5 (47.16, the generated pages and the link check) add their rows to this record later.

**Kind.** Build, P1. Entry: DH-S-46 built; DH-S-32 and DH-S-39 closed. Neither holds yet (DH-S-46 is not built, both ClosureRecords are empty): Stage 9.3 writes the publication set, the product surfaces and their local tests, which need neither, and records each observation against a local build at the branch head, not a release candidate (none exists: Stage 9.2 has published nothing).

## Publication set (C160)

`go -C tools/harness-trace run . limits` (GOWORK=off) builds the set from the merged `docs/harness/trace/ledger.jsonl` and the platforms of `docs/harness/debt/carried-core.md` section 6, and exits 1 on any difference from the counts below. `TestPublicationSetEqualsLedger` holds it against `tools/harness-trace/testdata/limits/set.golden`.

- **DH-S-47 rows: 177** = 44 platform limits + 133 scope boundaries; 176 from `trace/fragments/K1.jsonl` and 1, `UP-DEBT-found.Q3.1`, from `trace/fragments/Q3.jsonl`. Plus the **2 D-7 rows** of 9.4 (`UP-DEBT-limit.packages.llm.llm-deepseek-account.4`, `UP-DEBT-marker.packages/account/deepseek-account/src/protocol.ts:245`; ledger stage DH-S-35, class unresolved), added by id: **179** rows.
- **Deltas from the brief and impl.md.** The brief's audit (178 = 45 + 133) predates DH-ADR-41, which resolved `UP-DEBT-limit.packages.account.deepseek-account.1` (a platform limit of 47.14): 177 = 44 + 133, as impl.md DH-S-47 and the amended implementation-plan Stage 9.3 now say. Per area the ledger, not impl.md's first-review counts, rules: views 5 not 4, execution 20 not 21, sandbox 14 not 12, mcp 19 not 17, interactions 15 not 16 (DH-ADR-41), host 2 not 3. Stage 9.4's "180" is 179 for the same reason.
- **Per step (47.1..47.8):** 6, 3, 5, 5, 8, 20, 14, 8. (47.9..47.15: 26, 13, 30, 19, 3, 15, 2.)
- **Platform column** (M4-C-21), from the register's "Platform or third party" column: Go runtime, protocols and third parties are `any`, as is every scope boundary; Windows consoles, restricted token, named pipes, access lists and PowerShell are `windows`; Linux kernel is `linux`; macOS is `macos`; "Inherited by scripts and remote commands" and tmux are `linux+windows`; "macOS and Windows" is `macos+windows` (a value beyond the brief's five: its Windows half is observed on the Windows host and its macOS half reads `not run (macos-return-stage)`). A register platform with no mapping, or a platform limit missing from section 6, is a builder problem.
- **Closure check.** `go -C tools/harness-trace run . limits -evidence <this record> -steps 47.1,...,47.8` reads the Exit table and the Observations below: every unit of the steps once, with the set's platform; `any`/`linux` rows cite a `linux` run, `windows` rows a `windows` run, `linux+windows` both, `macos` rows read exactly `not run (macos-return-stage)` and cite none (D-2). `TestExitTablePlatformMatchesRow` covers it.

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 47.1 | Tools (6) | not ticked | Surface: a detached body's result now reads "outcome unknown" (`src/harness/internal/tools/core/deadline.go`; `TestDetachedResultSaysOutcomeUnknown`). Page [tools.md](../../../harness/limits/tools.md). |
| 47.2 | Model providers (3) | not ticked | Page [llm.md](../../../harness/limits/llm.md). |
| 47.3 | Session store (5) | not ticked | Page [session-store.md](../../../harness/limits/session-store.md). |
| 47.4 | Session views (5) | not ticked | Page [session-views.md](../../../harness/limits/session-views.md). |
| 47.5 | Filesystem (8) | not ticked | Surface confirmed: `read` of a Latin-1 file fails "... is not UTF-8 text; the text tools read and edit UTF-8 only" (`src/harness/internal/world/fs/tools/text.go`; `TestLatin1ReadSaysUTF8Only`). Sent back: see Open items. Page [filesystem.md](../../../harness/limits/filesystem.md). |
| 47.6 | Execution (20) | not ticked | Surface: there is no `dsh job list` command; the model's `job_list` tool, which `dsh tool describe job_list` prints and `docs/reference/tools.md` lists, now says "Jobs and terminals end with the host: none survives a restart." (`src/harness/internal/delegate/jobs/tools/tools.go`; `TestJobListSaysJobsEndWithTheHost`; catalogue regenerated). Page [execution.md](../../../harness/limits/execution.md). |
| 47.7 | Sandbox and SSH (14) | not ticked | Surface: `dsh sandbox status` ends with an `exposures:` block, one line per missing or exposed effect, and the DH-ADR-SANDBOX-11 statement verbatim (`sandbox.Unaudited`); `--json` gains `statement` (`src/harness/internal/cli/sandbox.go`, `src/harness/internal/world/sandbox/unaudited.go`; `TestSandboxReportListsExposuresAndTheStatement`, `TestAdminTreeBuildsNoAgent`). The verdict head is unchanged, so `sandboxstatus.Parse` and the scenario readers, which stop at `backends:`, read it as before. Page [sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md). |
| 47.8 | Script calling and workflows (8) | not ticked | Page [ptc-workflow.md](../../../harness/limits/ptc-workflow.md). |

## Scenarios

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Publication set equals the ledger | Windows | local | required | dev workstation | f5a9af3b + working tree | passed | `TestPublicationSetEqualsLedger` (`tools/harness-trace`) |
| Builder reads the merged ledger, not one fragment | Windows | local | required | dev workstation | f5a9af3b + working tree | passed | `TestBuilderReadsMergedLedger` |
| Observation platform matches the row | Windows | local | required | dev workstation | f5a9af3b + working tree | passed | `TestExitTablePlatformMatchesRow` (`t.TempDir()` copies), `TestStepSelectionRejectsUnknownAndEmpty` |
| Product states the limit | Windows | local | required | dev workstation | f5a9af3b + working tree | passed | `TestDetachedResultSaysOutcomeUnknown`, `TestLatin1ReadSaysUTF8Only`; `s47-win-3`, `s47-wsl-3` |
| Sandbox status shows partial and the unaudited statement | Windows | local | required | dev workstation | f5a9af3b + working tree | passed | `s47-win-4` below; `TestSandboxReportListsExposuresAndTheStatement` (an unpromised exposure such as `home-read` is listed, never dropped) |
| Sandbox status shows partial and the unaudited statement | Linux (WSL) | local | required | Ubuntu 24.04.5 LTS (WSL2), bwrap | f5a9af3b + working tree | fail (reports `Full` with bwrap and an existing home, `s47-wsl-4`; the statement is printed) | see Open items |

## Owner defaults (M4-C-10)

| Stage | Default | Status |
| --- | --- | --- |
| DH-S-47 | Remaining scope boundaries of the core areas are published as known limits | pending owner answer; pages 47.1..47.8 written under `docs/harness/limits/` (47.9..47.15 in Stage 9.4) |

## Manual checks register

| Check | Step | Status | Notes |
| --- | --- | --- | --- |
| Read the page beside the product on one machine and record one limit observed as written | 47.1..47.8 | pending | The pages exist; a person has not yet read one beside the product. `s47-win-4` and `s47-wsl-4` show the 47.7 report as the sandbox page describes it. |

## Observations

Runs `-1` and `-2` used a dsh built at 3781c9cb plus that iteration's working tree; runs `-3` and `-4` the build of this iteration (`dsh (devel) (f5a9af3b7eaa4367b22307fab61ea6030f20ce82-modified; go1.27.4; <os>/amd64)`). Each `dsh` run used a fresh temporary home, removed afterwards. These are local builds, not the release candidate.

| Run id | Platform | Command | Observed |
| --- | --- | --- | --- |
| `s47-win-1` | windows | `dsh --home <fresh temp> sandbox status` (host loaded by a concurrent `go test` run) | `state: Unconfined`, `backend: none`, `restricted-token: unavailable: ... the probe stage ended before ready: ... context deadline exceeded`; four `exposures:` lines (fs-write, network, harness-home, delegated-execution); then the statement. The 5 s default probe timeout expired; on an idle host the same build reports Partial (earlier run in this iteration). |
| `s47-win-2` | windows | `dsh --home <fresh temp> sandbox status`, user layer `- id: sandbox.local` / `merge: {probeTimeout: 60000000000}` | `state: Partial`, `backend: restricted-token`, `missing: network, harness-home, delegated-execution`, `restricted-token: available, canary refused, governs fs-write`; `exposures:` `network: a command can reach the network`, `harness-home: a command can write the harness home`, `delegated-execution: a command can ask a same-user service (a session bus, a task scheduler) to run a program outside the sandbox`; blank line; "The sandbox, approvals and permission controls reduce risk and are not a guarantee of isolation; this design has had no security review, as upstream had none." |
| `s47-wsl-1` | linux | Ubuntu 24.04.5 LTS (WSL2, kernel 6.18.58.1-microsoft-standard-WSL2), `/usr/bin/bwrap`; `h=$(mktemp -d); dsh --home $h sandbox status` | `state: Full`, `backend: bwrap`, `missing: none`, `exposed: none`, `bwrap: available, canary refused, governs fs-write, network, harness-home, delegated-execution`, `landlock: available, canary refused, governs fs-write, harness-home`; `exposures: none`; blank line; the same statement. |
| `s47-wsl-2` | linux | as `s47-wsl-1`, with a home that does not exist yet | `state: Partial`, `missing: harness-home`, one exposure line `harness-home: a command can write the harness home`, then the statement. |
| `s47-win-3` | windows | `go -C src/harness test ./internal/tools/core/ ./internal/world/fs/tools/ ./internal/delegate/jobs/tools/ -run <regexp of the three tests> -v`, the tests `TestDetachedResultSaysOutcomeUnknown`, `TestLatin1ReadSaysUTF8Only`, `TestJobListSaysJobsEndWithTheHost` | `--- PASS` for all three: the detached result reads "outcome unknown", a Latin-1 `read_file` fails with "is not UTF-8 text; the text tools read and edit UTF-8 only", and the `job_list` description holds "Jobs and terminals end with the host: none survives a restart." |
| `s47-wsl-3` | linux | the same command on Ubuntu 24.04.5 LTS (WSL2, `Linux 6.18.58.1-microsoft-standard-WSL2`, go1.27.4 linux/amd64), `TMPDIR=/tmp` | `--- PASS` for all three, with the same texts. |
| `s47-win-4` | windows | `dsh --home <fresh temp> sandbox status`, user layer `- id: sandbox.local` / `merge: {probeTimeout: 60000000000}` | as `s47-win-2`: `state: Partial`, `backend: restricted-token`, `missing: network, harness-home, delegated-execution`, `restricted-token: available, canary refused, governs fs-write`; three `exposures:` lines; blank line; the statement. Exit 0. |
| `s47-wsl-4` | linux | `h=$(mktemp -d); /tmp/dsh-s47 --home $h sandbox status` (bwrap at `/usr/bin/bwrap`) | as `s47-wsl-1`: `state: Full`, `bwrap: ... governs fs-write, network, harness-home, delegated-execution`, `landlock: ... governs fs-write, harness-home`; `exposures: none`; blank line; the statement. Exit 0. |
## Exit table

One row per unit of 47.1..47.8 (69), as `harness-trace limits` lists them, with the platform of the publication set, the page that states it, the product surface that shows it, the local test that asserts that surface, and the observation. A cited run is a local observation of the surface at this build (above). M4-C-21 asks for every row on the release candidate on its own platform. No release candidate exists (Stage 9.2), so every row without a local surface run reads `pending (release candidate, M4-C-21)`, and the closure check fails on those rows. A `macos` row reads `not run (macos-return-stage)` (D-2).

| Unit | Step | Platform | Page | Surface | Test | Observation |
|---|---|---|---|---|---|---|
| `UP-DEBT-limit.packages.core.tool-executor-native.1` | 47.1 | `any` | [tools.md](../../../harness/limits/tools.md) | tool result of a detached body: "outcome unknown" | `TestDetachedResultSaysOutcomeUnknown` | `s47-wsl-3`, `s47-win-3` |
| `UP-DEBT-limit.packages.core.tools.2` | 47.1 | `any` | [tools.md](../../../harness/limits/tools.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.guard.repeat-tool-reminder.4` | 47.1 | `any` | [tools.md](../../../harness/limits/tools.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.todo.tool-todo.1` | 47.1 | `any` | [tools.md](../../../harness/limits/tools.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.todo.tool-todo.2` | 47.1 | `any` | [tools.md](../../../harness/limits/tools.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.todo.tool-todo.3` | 47.1 | `any` | [tools.md](../../../harness/limits/tools.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.llm.llm-deepseek-account.3` | 47.2 | `any` | [llm.md](../../../harness/limits/llm.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.llm.llm-deepseek.5` | 47.2 | `any` | [llm.md](../../../harness/limits/llm.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.llm.token-meter.1` | 47.2 | `any` | [llm.md](../../../harness/limits/llm.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.session.session-checkpoint-policy.1` | 47.3 | `any` | [session-store.md](../../../harness/limits/session-store.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.session.session-checkpoint-policy.2` | 47.3 | `any` | [session-store.md](../../../harness/limits/session-store.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.session.session-checkpoint-policy.3` | 47.3 | `any` | [session-store.md](../../../harness/limits/session-store.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.session.session-log-deepseek.1` | 47.3 | `any` | [session-store.md](../../../harness/limits/session-store.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.session.session-persistence.6` | 47.3 | `any` | [session-store.md](../../../harness/limits/session-store.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.session-query.session-log-export.3` | 47.4 | `any` | [session-views.md](../../../harness/limits/session-views.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.session-query.session-log-export.6` | 47.4 | `any` | [session-views.md](../../../harness/limits/session-views.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.session.message-quotes.1` | 47.4 | `any` | [session-views.md](../../../harness/limits/session-views.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.session.session-title-first-prompt-llm.1` | 47.4 | `any` | [session-views.md](../../../harness/limits/session-views.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.session.working-directory.2` | 47.4 | `any` | [session-views.md](../../../harness/limits/session-views.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.deliverables.workspace-changes.7` | 47.5 | `any` | [filesystem.md](../../../harness/limits/filesystem.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.fs.fs.1` | 47.5 | `any` | [filesystem.md](../../../harness/limits/filesystem.md) | text tool error: "is not UTF-8 text; the text tools read and edit UTF-8 only" | `TestLatin1ReadSaysUTF8Only` | `s47-wsl-3`, `s47-win-3` (UTF-8 half; the UTF-16 half is sent back) |
| `UP-DEBT-limit.packages.fs.fs.2` | 47.5 | `any` | [filesystem.md](../../../harness/limits/filesystem.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.fs.fs.3` | 47.5 | `any` | [filesystem.md](../../../harness/limits/filesystem.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.fs.tool-fs.1` | 47.5 | `any` | [filesystem.md](../../../harness/limits/filesystem.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.fs.tool-fs.3` | 47.5 | `any` | [filesystem.md](../../../harness/limits/filesystem.md) | text tool error: "is not UTF-8 text; the text tools read and edit UTF-8 only" | `TestLatin1ReadSaysUTF8Only` | `s47-wsl-3`, `s47-win-3` (UTF-8 half; the UTF-16 half is sent back) |
| `UP-DEBT-limit.packages.fs.tool-str-replace-editor.1` | 47.5 | `any` | [filesystem.md](../../../harness/limits/filesystem.md) | text tool error: "is not UTF-8 text; the text tools read and edit UTF-8 only" | `TestLatin1ReadSaysUTF8Only` | `s47-wsl-3`, `s47-win-3` (UTF-8 half; the UTF-16 half is sent back) |
| `UP-DEBT-limit.packages.fs.tool-str-replace-editor.2` | 47.5 | `any` | [filesystem.md](../../../harness/limits/filesystem.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.shell.bash-sandbox.1` | 47.6 | `any` | [execution.md](../../../harness/limits/execution.md) | `dsh sandbox status`: each backend governs only fs-write, network, harness-home and delegated-execution | `TestAdminTreeBuildsNoAgent` | `s47-wsl-4` |
| `UP-DEBT-limit.packages.shell.pwsh-local.3` | 47.6 | `windows` | [execution.md](../../../harness/limits/execution.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.shell.pwsh-sandbox.1` | 47.6 | `windows` | [execution.md](../../../harness/limits/execution.md) | `dsh sandbox status` on Windows: `Partial`, restricted-token governs fs-write only, one `exposures:` line per other effect | `TestAdminTreeBuildsNoAgent` | `s47-win-4` |
| `UP-DEBT-limit.packages.shell.pwsh-sandbox.3` | 47.6 | `windows` | [execution.md](../../../harness/limits/execution.md) | `dsh sandbox status` on Windows: `Partial`, restricted-token governs fs-write only, one `exposures:` line per other effect | `TestAdminTreeBuildsNoAgent` | `s47-win-4` |
| `UP-DEBT-limit.packages.shell.tool-bash-persistent.1` | 47.6 | `any` | [execution.md](../../../harness/limits/execution.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.shell.tool-bash-persistent.2` | 47.6 | `macos+windows` | [execution.md](../../../harness/limits/execution.md) | page text only | - | pending (release candidate, M4-C-21) (Windows half); not run (macos-return-stage) |
| `UP-DEBT-limit.packages.shell.tool-pwsh-persistent.1` | 47.6 | `any` | [execution.md](../../../harness/limits/execution.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.shell.tool-pwsh-persistent.6` | 47.6 | `windows` | [execution.md](../../../harness/limits/execution.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.shell.tool-pwsh-persistent.8` | 47.6 | `any` | [execution.md](../../../harness/limits/execution.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.shell.tool-pwsh.1` | 47.6 | `windows` | [execution.md](../../../harness/limits/execution.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.shell.tool-pwsh.3` | 47.6 | `any` | [execution.md](../../../harness/limits/execution.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.subprocess.subprocess-local.2` | 47.6 | `macos` | [execution.md](../../../harness/limits/execution.md) | page text only | - | not run (macos-return-stage) |
| `UP-DEBT-limit.packages.subprocess.subprocess-local.5` | 47.6 | `windows` | [execution.md](../../../harness/limits/execution.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.subprocess.subprocess-local.7` | 47.6 | `macos` | [execution.md](../../../harness/limits/execution.md) | page text only | - | not run (macos-return-stage) |
| `UP-DEBT-limit.packages.subprocess.subprocess-local.9` | 47.6 | `any` | [execution.md](../../../harness/limits/execution.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.terminal.terminal-bash.2` | 47.6 | `macos+windows` | [execution.md](../../../harness/limits/execution.md) | page text only | - | pending (release candidate, M4-C-21) (Windows half); not run (macos-return-stage) |
| `UP-DEBT-limit.packages.terminal.terminal-bash.5` | 47.6 | `any` | [execution.md](../../../harness/limits/execution.md) | `job_list` description: "Jobs and terminals end with the host: none survives a restart." | `TestJobListSaysJobsEndWithTheHost` | `s47-wsl-3`, `s47-win-3` (the stated text) |
| `UP-DEBT-limit.packages.terminal.terminal.1` | 47.6 | `any` | [execution.md](../../../harness/limits/execution.md) | `job_list` description: "Jobs and terminals end with the host: none survives a restart." | `TestJobListSaysJobsEndWithTheHost` | `s47-wsl-3`, `s47-win-3` (the stated text) |
| `UP-DEBT-limit.packages.terminal.terminal.2` | 47.6 | `any` | [execution.md](../../../harness/limits/execution.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.terminal.terminal.3` | 47.6 | `any` | [execution.md](../../../harness/limits/execution.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-found.Q3.1` | 47.7 | `any` | [sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md) | `dsh sandbox status`: the DH-ADR-SANDBOX-11 statement, last line | `TestSandboxReportListsExposuresAndTheStatement`, `TestAdminTreeBuildsNoAgent` | `s47-wsl-4` |
| `UP-DEBT-limit.packages.sandbox.sandbox-local.2` | 47.7 | `windows` | [sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md) | `dsh sandbox status` on Windows: `Partial`, restricted-token governs fs-write only, one `exposures:` line per other effect | `TestAdminTreeBuildsNoAgent` | `s47-win-4` |
| `UP-DEBT-limit.packages.sandbox.sandbox-local.3` | 47.7 | `linux` | [sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.sandbox.sandbox-local.4` | 47.7 | `macos` | [sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md) | page text only | - | not run (macos-return-stage) |
| `UP-DEBT-limit.packages.sandbox.sandbox-policy.2` | 47.7 | `any` | [sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md) | `dsh sandbox status`: each backend governs only fs-write, network, harness-home and delegated-execution | `TestAdminTreeBuildsNoAgent` | `s47-wsl-4` |
| `UP-DEBT-limit.packages.sandbox.sandbox-windows-acl.6` | 47.7 | `windows` | [sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.sandbox.sandbox-windows-acl.7` | 47.7 | `windows` | [sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.sandbox.sandbox-windows-acl.8` | 47.7 | `windows` | [sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md) | `dsh sandbox status` on Windows: `Partial`, restricted-token governs fs-write only, one `exposures:` line per other effect | `TestAdminTreeBuildsNoAgent` | `s47-win-4` |
| `UP-DEBT-limit.packages.sandbox.sandbox-windows-acl.9` | 47.7 | `windows` | [sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.sandbox.sandbox.1` | 47.7 | `any` | [sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md) | `dsh sandbox status`: each backend governs only fs-write, network, harness-home and delegated-execution | `TestAdminTreeBuildsNoAgent` | `s47-wsl-4` |
| `UP-DEBT-limit.packages.ssh.sandbox-ssh.1` | 47.7 | `linux+windows` | [sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.ssh.sandbox-ssh.2` | 47.7 | `any` | [sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.ssh.ssh-helper-runtime.1` | 47.7 | `any` | [sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.ssh.ssh.1` | 47.7 | `any` | [sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.ptc-runtime.ptc-runtime-node.14` | 47.8 | `any` | [ptc-workflow.md](../../../harness/limits/ptc-workflow.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.ptc-runtime.ptc-runtime-node.2` | 47.8 | `linux+windows` | [ptc-workflow.md](../../../harness/limits/ptc-workflow.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.ptc-runtime.ptc-runtime-node.3` | 47.8 | `macos` | [ptc-workflow.md](../../../harness/limits/ptc-workflow.md) | page text only | - | not run (macos-return-stage) |
| `UP-DEBT-limit.packages.ptc-runtime.ptc-runtime-node.4` | 47.8 | `macos` | [ptc-workflow.md](../../../harness/limits/ptc-workflow.md) | page text only | - | not run (macos-return-stage) |
| `UP-DEBT-limit.packages.workflow.tool-workflow.3` | 47.8 | `any` | [ptc-workflow.md](../../../harness/limits/ptc-workflow.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.workflow.workflow-ptc.1` | 47.8 | `linux+windows` | [ptc-workflow.md](../../../harness/limits/ptc-workflow.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.workflow.workflow.2` | 47.8 | `any` | [ptc-workflow.md](../../../harness/limits/ptc-workflow.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.workflow.workflow.3` | 47.8 | `any` | [ptc-workflow.md](../../../harness/limits/ptc-workflow.md) | page text only | - | pending (release candidate, M4-C-21) |

## Evidence record (impl.md sec. 7.3)

### Source and build identity

Base commit `f5a9af3b7eaa4367b22307fab61ea6030f20ce82` (iteration 1 `ae5c5fef` merged with origin/main `f8e2b90c`) plus this iteration's working tree; runs `-1`/`-2` were on `3781c9cb` plus iteration 1's tree; `go1.27.4`; Windows build `go -C src/harness build ./cmd/dsh`; Linux build the same with `CGO_ENABLED=0 GOOS=linux GOARCH=amd64`. No release candidate exists (Stage 9.2 unpublished), so no row is yet observed "with the release candidate" as M4-C-21 asks.

### Environment and fixture

Windows 11 developer host (restricted-token backend); WSL2 Ubuntu 24.04.5 LTS with bubblewrap. Fixtures are `t.TempDir()` files and fresh temporary homes. No macOS host (D-2).

### Exact tests and commands

- `$env:GOWORK='off'; go -C tools/harness-trace test ./...` and `go -C tools/harness-trace run . limits`
- `go -C src/harness test ./internal/tools/core/ ./internal/world/fs/tools/ ./internal/delegate/jobs/... ./internal/cli/ ./internal/world/sandbox/... ./tools/catalog/`
- the commands of the Observations (`s47-*-3` the surface tests, `s47-*-4` `dsh sandbox status`)
- the closure check: `go -C tools/harness-trace run . limits -evidence ../../docs/stories/harness-DSH-M4/evidence/DH-S-47.md -steps 47.1,47.2,47.3,47.4,47.5,47.6,47.7,47.8`

### Run identifiers

`s47-win-1` to `s47-win-4`, `s47-wsl-1` to `s47-wsl-4` (local runs). No gate lane run: both lanes refuse a tree that is not clean and record the commit they run on, so they run on the evidence commit Forge makes from this iteration (see Open items).

### Results

Publication set: 177 + 2 rows, counts as above, `ok`. Closure check over 47.1..47.8: exit 1, **50 problems**, each "no observation run id" on a row that reads `pending (release candidate, M4-C-21)`. No row is missing, misplaced on a platform, or cites an unknown run. 14 rows carry a local surface observation and 5 `macos` rows read `not run (macos-return-stage)`. The step stays open until the release-candidate observations exist. Local tests: passed. Sandbox status: Windows Partial with three exposures and the statement; WSL with bwrap Full with no exposure and the statement.

### Manual checks

Pending (see register).

### Cleanup evidence

Temporary homes were removed after each run (`Remove-Item -Recurse`, `rm -rf`); test fixtures live in `t.TempDir()`.

### Open items

- **47.7 / Linux "partial" (sent back to the 47.7 step text and the scenario, not edited here).** With bubblewrap installed and the harness home present, Linux reports `Full`, not `partial`, so "reports `partial` on the running machine" does not hold on the WSL lane (`s47-wsl-1`). Partial appears there only when bwrap is missing or the home does not exist yet (`s47-wsl-2`). The statement prints on both platforms.
- **47.5 / UTF-16 (sent back to filesystem.md, DH-ADR-FS-11 (a), and `DH-T-FS-27`).** The record says text with a UTF-16 byte-order mark is decoded; the built product refuses it with the UTF-8-only message (`TestTextToolsAreUTF8Only` asserts the refusal). [filesystem.md](../../../harness/limits/filesystem.md) states what the product does and cites this item.
- **47.6 / `dsh job list`.** No such command exists; the text is on the `job_list` tool's description, which the model sees, [docs/reference/tools.md](../../../reference/tools.md) lists, and `dsh tool describe job_list` prints inside a script turn (outside one it refuses: no tool endpoint).
- **Windows probe timeout.** Under host load the restricted-token probe can exceed the 5 s default and the report falls to Unconfined (`s47-win-1`); the report still lists every exposure and the statement.
- **Release-candidate observations (M4-C-21).** 50 rows of the Exit table are `pending (release candidate, M4-C-21)`: they need the signed release candidate of Stage 9.2 on the WSL lane and the Windows host, or a DH-S-32/DH-S-39 Windows run id, and neither exists yet.
- **Gate lanes.** `tools/harness-gate/lanes/win.ps1` and `wsl.sh` stop on a dirty tree (preflight 5) and name the commit in the record, so they run on the evidence commit of this iteration, not the working tree.
