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
| 47.2 | Model providers (3) | not ticked | Surface mapped: the meter's text count is a character heuristic times the provider-reported ratio (`TestUsageFoldedFromSettlements`). Page [llm.md](../../../harness/limits/llm.md). |
| 47.3 | Session store (5) | not ticked | Surface mapped: on reopen an open call gets the closer result "tools/outcome-unknown" and is not appended again (`src/harness/internal/session/surface/brackets.go`; `TestBracketsAndClosers`, `TestCrashBetweenAppendAndFlushRecoversHonestly`). Page [session-store.md](../../../harness/limits/session-store.md). |
| 47.4 | Session views (5) | not ticked | Surface mapped: quotes need the marker on every line (`TestRecognizeQuotes`). Page [session-views.md](../../../harness/limits/session-views.md). |
| 47.5 | Filesystem (8) | not ticked | Surface confirmed: `read` of a Latin-1 file fails "... is not UTF-8 text; the text tools read and edit UTF-8 only" (`src/harness/internal/world/fs/tools/text.go`; `TestLatin1ReadSaysUTF8Only`). Sent back: see Open items. Page [filesystem.md](../../../harness/limits/filesystem.md). |
| 47.6 | Execution (20) | not ticked | Surface: there is no `dsh job list` command; the model's `job_list` tool, which `dsh tool describe job_list` prints and `docs/reference/tools.md` lists, now says "Jobs and terminals end with the host: none survives a restart." (`src/harness/internal/delegate/jobs/tools/tools.go`; `TestJobListSaysJobsEndWithTheHost`; catalogue regenerated). The persistent shell without an owning session fails "unavailable: a shell command needs a session" (`src/harness/internal/world/shellexec/tools/persistent.go`; new `TestPersistentWithoutASessionIsUnavailable`), for the bash tool and, through the same check, the pwsh tool (`shell.tool-pwsh-persistent.1`; the test runs pwsh on Windows). Page [execution.md](../../../harness/limits/execution.md). |
| 47.7 | Sandbox and SSH (14) | not ticked | Surface: `dsh sandbox status` ends with an `exposures:` block, one line per missing or exposed effect, and the DH-ADR-SANDBOX-11 statement verbatim (`sandbox.Unaudited`); `--json` gains `statement` (`src/harness/internal/cli/sandbox.go`, `src/harness/internal/world/sandbox/unaudited.go`; `TestSandboxReportListsExposuresAndTheStatement`, `TestAdminTreeBuildsNoAgent`). The verdict head is unchanged, so `sandboxstatus.Parse` and the scenario readers, which stop at `backends:`, read it as before. Page [sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md). |
| 47.8 | Script calling and workflows (8) | not ticked | Surface mapped: an open workflow run is closed interrupted on resume (`TestClosersEndOpenRunsInterrupted`). Page [ptc-workflow.md](../../../harness/limits/ptc-workflow.md). |

## Scenarios

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Publication set equals the ledger | Windows | local | required | dev workstation | f5a9af3b + working tree | passed | `TestPublicationSetEqualsLedger` (`tools/harness-trace`) |
| Builder reads the merged ledger, not one fragment | Windows | local | required | dev workstation | f5a9af3b + working tree | passed | `TestBuilderReadsMergedLedger` |
| Observation platform matches the row | Windows | local | required | dev workstation | f5a9af3b + working tree | passed | `TestExitTablePlatformMatchesRow` (`t.TempDir()` copies), `TestStepSelectionRejectsUnknownAndEmpty` |
| Product states the limit | Windows, Linux (WSL) | local | required | dev workstation; Ubuntu 24.04.5 LTS (WSL2) | 12b821bf + working tree | passed | commands C3 and C5: `s47-win-3`, `s47-wsl-3`, `s47-win-5`, `s47-wsl-5` |
| Sandbox status shows partial and the unaudited statement | Windows | local | required | dev workstation | f5a9af3b + working tree | passed | `s47-win-4` below; `TestSandboxReportListsExposuresAndTheStatement` (an unpromised exposure such as `home-read` is listed, never dropped) |
| Sandbox status shows partial and the unaudited statement | Linux (WSL) | local | required | Ubuntu 24.04.5 LTS (WSL2), bwrap | f5a9af3b + working tree | fail (reports `Full` with bwrap and an existing home, `s47-wsl-4`; the statement is printed) | see Open items |

## Owner defaults (M4-C-10)

| Stage | Default | Status |
| --- | --- | --- |
| DH-S-47 | Remaining scope boundaries of the core areas are published as known limits | pending owner answer; pages 47.1..47.8 written under `docs/harness/limits/` (47.9..47.15 in Stage 9.4) |

## Manual checks register

| Check | Step | Status | Notes |
| --- | --- | --- | --- |
| Page beside the product: `todo.tool-todo.2` ([tools.md](../../../harness/limits/tools.md)) | 47.1 | observed as written (local, development build) | Page: "a todo item is content plus one of three states, with no id, priority or active-form field". Product: the `todo_write` description reads "Each item has content and a status (pending, in_progress or completed)". A call with `"priority":"high"` and a call with status `started` are refused, and neither appends anything (`s47-win-5`, `s47-wsl-5`). |
| Page beside the product: `llm.token-meter.1` ([llm.md](../../../harness/limits/llm.md)) | 47.2 | observed as written (local, development build) | Page: "token counts for text are a calibrated estimate, not an exact count". Product: `meter.EstimateText` counts 8 characters as 2 tokens and 9 as 3, a character heuristic with no tokenizer; `meter.Calibration(150, 100)` is 1.5, the provider's reported prompt tokens over that estimate (`s47-win-5`, `s47-wsl-5`). |
| Page beside the product: `session.session-checkpoint-policy.3` ([session-store.md](../../../harness/limits/session-store.md)) | 47.3 | observed as written (local, development build) | Page: "a tool call with no result is recorded as outcome unknown and is never retried automatically". Product: a child crashes after appending a tool call. On reopen the store holds tool/result `tools/outcome-unknown`, step/end, turn/end interrupted and end-seed, with no second tool/call (`TestCrashBetweenAppendAndFlushRecoversHonestly`, `s47-win-5`, `s47-wsl-5`). |
| Page beside the product: `session.message-quotes.1` ([session-views.md](../../../harness/limits/session-views.md)) | 47.4 | observed as written (local, development build) | Page: "only explicitly marked lines are quotes; Markdown lazy continuation is not implemented". Product: `> quoted` / `not quoted` / `> again` gives a quote, a plain paragraph and a quote (`TestRecognizeQuotes`, case "no lazy continuation"; `s47-win-5`, `s47-wsl-5`). |
| Page beside the product: `fs.tool-fs.3` ([filesystem.md](../../../harness/limits/filesystem.md)) | 47.5 | observed as written for unmarked encodings (local, development build) | Page: "other unmarked encodings ... are not read as text". Product: `read` of a Latin-1 file fails with "is not UTF-8 text; the text tools read and edit UTF-8 only" (`s47-win-3`, `s47-wsl-3`). The UTF-16 half of the same row differs, and the page says so (Open items, 47.5). |
| Page beside the product: `shell.tool-bash-persistent.1` ([execution.md](../../../harness/limits/execution.md)) | 47.6 | observed as written for the owner half (local, development build) | Page: "needs an owning agent ...; without them it reports unavailable". Product: a call with no owning session fails "unavailable: a shell command needs a session", and no shell opens (`TestPersistentWithoutASessionIsUnavailable`, `s47-win-5`, `s47-wsl-5`). The pseudo-terminal half was not exercised: both hosts have one. |
| Page beside the product: `sandbox.sandbox-windows-acl.8` and `UP-DEBT-found.Q3.1` ([sandbox-ssh.md](../../../harness/limits/sandbox-ssh.md)) | 47.7 | observed as written (local, development build) | Page: "the Windows token restricts writes only; reads are unconfined and sockets cannot be restricted", and the unaudited statement. Product: `dsh sandbox status` from `dsh (devel) (12b821bf...-modified)` reports `Partial`, `restricted-token: ... governs fs-write`, and the exposure `network: a command can reach the network`, then the statement verbatim (`s47-win-6`). |
| Page beside the product: `workflow.workflow.2` ([ptc-workflow.md](../../../harness/limits/ptc-workflow.md)) | 47.8 | observed as written (local, development build) | Page: "a workflow run cannot be continued after a process restart; an open run is closed as interrupted". Product: on resume, the closers of a run a dead host left open end it with stop `interrupted`, its running member `unknown` and cleanup `incomplete`. A closed run gets no closer (`TestClosersEndOpenRunsInterrupted`, `s47-win-5`, `s47-wsl-5`). |

These are local checks on a development build. They do not stand in for the release-candidate observations of M4-C-21 (Open items).

## Observations

Runs `-1` and `-2` used a dsh built at 3781c9cb plus that iteration's working tree; runs `-4` the build of iteration 2 (`dsh (devel) (f5a9af3b7eaa4367b22307fab61ea6030f20ce82-modified; go1.27.4; <os>/amd64)`); runs `-3` (repeated) and `-5` the tests at `12b821bf` plus this iteration's working tree (the test `TestPersistentWithoutASessionIsUnavailable`). Each `dsh` run used a fresh temporary home, removed afterwards. These are local builds, not the release candidate. A table cell cannot hold `|`, so the `-3` and `-5` cells name their command, and the literal invocations follow the table.

| Run id | Platform | Command | Observed |
| --- | --- | --- | --- |
| `s47-win-1` | windows | `dsh --home <fresh temp> sandbox status` (host loaded by a concurrent `go test` run) | `state: Unconfined`, `backend: none`, `restricted-token: unavailable: ... the probe stage ended before ready: ... context deadline exceeded`; four `exposures:` lines (fs-write, network, harness-home, delegated-execution); then the statement. The 5 s default probe timeout expired; on an idle host the same build reports Partial (earlier run in this iteration). |
| `s47-win-2` | windows | `dsh --home <fresh temp> sandbox status`, user layer `- id: sandbox.local` / `merge: {probeTimeout: 60000000000}` | `state: Partial`, `backend: restricted-token`, `missing: network, harness-home, delegated-execution`, `restricted-token: available, canary refused, governs fs-write`; `exposures:` `network: a command can reach the network`, `harness-home: a command can write the harness home`, `delegated-execution: a command can ask a same-user service (a session bus, a task scheduler) to run a program outside the sandbox`; blank line; "The sandbox, approvals and permission controls reduce risk and are not a guarantee of isolation; this design has had no security review, as upstream had none." |
| `s47-wsl-1` | linux | Ubuntu 24.04.5 LTS (WSL2, kernel 6.18.58.1-microsoft-standard-WSL2), `/usr/bin/bwrap`; `h=$(mktemp -d); dsh --home $h sandbox status` | `state: Full`, `backend: bwrap`, `missing: none`, `exposed: none`, `bwrap: available, canary refused, governs fs-write, network, harness-home, delegated-execution`, `landlock: available, canary refused, governs fs-write, harness-home`; `exposures: none`; blank line; the same statement. |
| `s47-wsl-2` | linux | as `s47-wsl-1`, with a home that does not exist yet | `state: Partial`, `missing: harness-home`, one exposure line `harness-home: a command can write the harness home`, then the statement. |
| `s47-win-3` | windows | command C3 (Windows), go1.27.4 windows/amd64 | `--- PASS` for `TestDetachedResultSaysOutcomeUnknown`, `TestLatin1ReadSaysUTF8Only`, `TestJobListSaysJobsEndWithTheHost`; `ok` for the three packages: the detached result reads "outcome unknown", a Latin-1 `read_file` fails with "is not UTF-8 text; the text tools read and edit UTF-8 only", and the `job_list` description holds "Jobs and terminals end with the host: none survives a restart." |
| `s47-wsl-3` | linux | command C3 (WSL), Ubuntu 24.04.5 LTS (WSL2, `Linux 6.18.58.1-microsoft-standard-WSL2`), go1.27.4 linux/amd64 | `--- PASS` for the same three tests, `ok` for the three packages, with the same texts. |
| `s47-win-4` | windows | `dsh --home <fresh temp> sandbox status`, user layer `- id: sandbox.local` / `merge: {probeTimeout: 60000000000}` | as `s47-win-2`: `state: Partial`, `backend: restricted-token`, `missing: network, harness-home, delegated-execution`, `restricted-token: available, canary refused, governs fs-write`; three `exposures:` lines; blank line; the statement. Exit 0. |
| `s47-wsl-4` | linux | `h=$(mktemp -d); /tmp/dsh-s47 --home $h sandbox status` (bwrap at `/usr/bin/bwrap`) | as `s47-wsl-1`: `state: Full`, `bwrap: ... governs fs-write, network, harness-home, delegated-execution`, `landlock: ... governs fs-write, harness-home`; `exposures: none`; blank line; the statement. Exit 0. |
| `s47-win-5` | windows | command C5 (Windows), go1.27.4 windows/amd64 | `--- PASS` for `TestTodoListFoldsRefusesAndSurvivesReopen`, `TestUsageFoldedFromSettlements`, `TestBracketsAndClosers`, `TestCrashBetweenAppendAndFlushRecoversHonestly`, `TestRecognizeQuotes`, `TestPersistentWithoutASessionIsUnavailable`, `TestClosersEndOpenRunsInterrupted`; `ok` for the seven packages. On Windows the persistent-shell test runs the pwsh backend: its helper fails the test when pwsh is missing ("pwsh is required on the Windows lane"). |
| `s47-wsl-5` | linux | command C5 (WSL), the WSL host of `s47-wsl-3` | `--- PASS` for the same seven tests, `ok` for the seven packages. The persistent-shell test runs the bash backend there. |
| `s47-win-6` | windows | `go -C src/harness build -o <temp>\dsh.exe ./cmd/dsh`; `dsh --home <fresh temp> sandbox status`, user layer `- id: sandbox.local` / `merge: {probeTimeout: 60000000000}` | `dsh (devel) (12b821bf63634d5916d79b9b0ed5e56ba5c64663-modified; go1.27.4; windows/amd64)`: `state: Partial`, `backend: restricted-token`, `missing: network, harness-home, delegated-execution`, `restricted-token: available, canary refused, governs fs-write`; three `exposures:` lines; blank line; the statement. Exit 0. |

The commands, run from the repository root. On Windows (PowerShell) with `$env:GOWORK='off'`. On WSL through `wsl -e bash -lc "export PATH=/usr/local/go/bin:$PATH TMPDIR=/tmp GOFLAGS=-buildvcs=false GOWORK=off; cd <the checkout as /mnt/e/...> && <command>"`, from the same working tree.

- C3:

  ```
  go -C src/harness test ./internal/tools/core/ ./internal/world/fs/tools/ ./internal/delegate/jobs/tools/ -run 'TestDetachedResultSaysOutcomeUnknown|TestLatin1ReadSaysUTF8Only|TestJobListSaysJobsEndWithTheHost' -v
  ```

- C5:

  ```
  go -C src/harness test ./internal/tools/items/todo/ ./internal/llm/meter/ ./internal/session/surface/ ./internal/session/store/sqlite/ ./internal/session/transcript/ ./internal/world/shellexec/tools/ ./internal/delegate/workflow/ -run 'TestTodoListFoldsRefusesAndSurvivesReopen|TestUsageFoldedFromSettlements|TestBracketsAndClosers|TestCrashBetweenAppendAndFlushRecoversHonestly|TestRecognizeQuotes|TestPersistentWithoutASessionIsUnavailable|TestClosersEndOpenRunsInterrupted' -v
  ```

## Exit table

One row per unit of 47.1..47.8 (69), as `harness-trace limits` lists them, with the platform of the publication set, the page that states it, the product surface that shows it, the local test that asserts that surface, and the observation. A cited run is a local observation of the surface at this build (above). M4-C-21 asks for every row on the release candidate on its own platform. No release candidate exists (Stage 9.2), so every row without a local surface run reads `pending (release candidate, M4-C-21)`, and the closure check fails on those rows. A `macos` row reads `not run (macos-return-stage)` (D-2).

| Unit | Step | Platform | Page | Surface | Test | Observation |
|---|---|---|---|---|---|---|
| `UP-DEBT-limit.packages.core.tool-executor-native.1` | 47.1 | `any` | [tools.md](../../../harness/limits/tools.md) | tool result of a detached body: "outcome unknown" | `TestDetachedResultSaysOutcomeUnknown` | `s47-wsl-3`, `s47-win-3` |
| `UP-DEBT-limit.packages.core.tools.2` | 47.1 | `any` | [tools.md](../../../harness/limits/tools.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.guard.repeat-tool-reminder.4` | 47.1 | `any` | [tools.md](../../../harness/limits/tools.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.todo.tool-todo.1` | 47.1 | `any` | [tools.md](../../../harness/limits/tools.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.todo.tool-todo.2` | 47.1 | `any` | [tools.md](../../../harness/limits/tools.md) | todo_write refuses a priority field and a fourth state | `TestTodoListFoldsRefusesAndSurvivesReopen` | `s47-wsl-5`, `s47-win-5` |
| `UP-DEBT-limit.packages.todo.tool-todo.3` | 47.1 | `any` | [tools.md](../../../harness/limits/tools.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.llm.llm-deepseek-account.3` | 47.2 | `any` | [llm.md](../../../harness/limits/llm.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.llm.llm-deepseek.5` | 47.2 | `any` | [llm.md](../../../harness/limits/llm.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.llm.token-meter.1` | 47.2 | `any` | [llm.md](../../../harness/limits/llm.md) | meter text count: character heuristic times the provider-reported ratio | `TestUsageFoldedFromSettlements` | `s47-wsl-5`, `s47-win-5` |
| `UP-DEBT-limit.packages.session.session-checkpoint-policy.1` | 47.3 | `any` | [session-store.md](../../../harness/limits/session-store.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.session.session-checkpoint-policy.2` | 47.3 | `any` | [session-store.md](../../../harness/limits/session-store.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.session.session-checkpoint-policy.3` | 47.3 | `any` | [session-store.md](../../../harness/limits/session-store.md) | closer result "tools/outcome-unknown" on reopen; no call appended again | `TestBracketsAndClosers`, `TestCrashBetweenAppendAndFlushRecoversHonestly` | `s47-wsl-5`, `s47-win-5` |
| `UP-DEBT-limit.packages.session.session-log-deepseek.1` | 47.3 | `any` | [session-store.md](../../../harness/limits/session-store.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.session.session-persistence.6` | 47.3 | `any` | [session-store.md](../../../harness/limits/session-store.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.session-query.session-log-export.3` | 47.4 | `any` | [session-views.md](../../../harness/limits/session-views.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.session-query.session-log-export.6` | 47.4 | `any` | [session-views.md](../../../harness/limits/session-views.md) | page text only | - | pending (release candidate, M4-C-21) |
| `UP-DEBT-limit.packages.session.message-quotes.1` | 47.4 | `any` | [session-views.md](../../../harness/limits/session-views.md) | an unmarked line after a quote is plain text | `TestRecognizeQuotes` | `s47-wsl-5`, `s47-win-5` |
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
| `UP-DEBT-limit.packages.shell.tool-bash-persistent.1` | 47.6 | `any` | [execution.md](../../../harness/limits/execution.md) | "unavailable: a shell command needs a session", no shell opened | `TestPersistentWithoutASessionIsUnavailable` | `s47-wsl-5`, `s47-win-5` |
| `UP-DEBT-limit.packages.shell.tool-bash-persistent.2` | 47.6 | `macos+windows` | [execution.md](../../../harness/limits/execution.md) | page text only | - | pending (release candidate, M4-C-21) (Windows half); not run (macos-return-stage) |
| `UP-DEBT-limit.packages.shell.tool-pwsh-persistent.1` | 47.6 | `any` | [execution.md](../../../harness/limits/execution.md) | "unavailable: a shell command needs a session", no shell opened; the owner check of `persistent.go` is shared by the bash and pwsh tools and runs before any shell starts. On Windows the test runs it on pwsh; on Linux the run shows the same check through bash. The missing pseudo-terminal backend or pwsh dialect is not tested. | `TestPersistentWithoutASessionIsUnavailable` | `s47-win-5`, `s47-wsl-5` |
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
| `UP-DEBT-limit.packages.workflow.workflow.2` | 47.8 | `any` | [ptc-workflow.md](../../../harness/limits/ptc-workflow.md) | open run closed on resume: stop interrupted, member unknown | `TestClosersEndOpenRunsInterrupted` | `s47-wsl-5`, `s47-win-5` |
| `UP-DEBT-limit.packages.workflow.workflow.3` | 47.8 | `any` | [ptc-workflow.md](../../../harness/limits/ptc-workflow.md) | page text only | - | pending (release candidate, M4-C-21) |

## Evidence record (impl.md sec. 7.3)

### Source and build identity

Gate lanes: commit `12b821bf63634d5916d79b9b0ed5e56ba5c64663` (Forge's commit of iteration 2), a clean tree, and then `f64afd2dd97280c76fcdb908e5e1d0219eb02250` (iteration 3), a clean clone. Local runs `-3` (repeated), `-5` and `-6`: `12b821bf` plus iteration 3's working tree, which Forge committed as `f64afd2d`. That tree adds one test (`TestPersistentWithoutASessionIsUnavailable`) and documentation; it changes no product code. Run `-4` was on `f5a9af3b7eaa4367b22307fab61ea6030f20ce82` plus iteration 2's tree, and runs `-1`/`-2` on `3781c9cb` plus iteration 1's tree. `go1.27.4`; Windows build `go -C src/harness build ./cmd/dsh`; Linux build the same with `CGO_ENABLED=0 GOOS=linux GOARCH=amd64`. No release candidate exists (Stage 9.2 unpublished), so no row is yet observed "with the release candidate" as M4-C-21 asks.

### Environment and fixture

Windows 11 developer host (restricted-token backend); WSL2 Ubuntu 24.04.5 LTS with bubblewrap. Fixtures are `t.TempDir()` files and fresh temporary homes. No macOS host (D-2).

### Exact tests and commands

- `$env:GOWORK='off'; go -C tools/harness-trace test ./...` and `go -C tools/harness-trace run . limits`
- `go -C src/harness test ./internal/tools/core/ ./internal/world/fs/tools/ ./internal/delegate/jobs/... ./internal/cli/ ./internal/world/sandbox/... ./tools/catalog/`
- the commands of the Observations (`s47-*-3` and `s47-*-5` the surface tests, commands C3 and C5; `s47-*-4` and `s47-win-6` `dsh sandbox status`)
- the closure check: `go -C tools/harness-trace run . limits -evidence ../../docs/stories/harness-DSH-M4/evidence/DH-S-47.md -steps 47.1,47.2,47.3,47.4,47.5,47.6,47.7,47.8`
- the gate lanes, on a clean checkout of `12b821bf`:
  - Windows, from this checkout: `pwsh -NoProfile -File tools/harness-gate/lanes/win.ps1`.
  - WSL, from a WSL-native clone on ext4: `git clone /mnt/e/work/github/ai/agent-plugin ~/src/dhs47-12b821b && git -C ~/src/dhs47-12b821b checkout 12b821bf && bash ~/src/dhs47-12b821b/tools/harness-gate/lanes/wsl.sh`. The second and third runs set `DSH_PYTHON=$HOME/opt/cpython-3.12.16/bin/python3`; the third clones into `~/src/dhs47-12b821b-3`.
- the gate lanes on `f64afd2d`, one after the other: `git clone -c core.autocrlf=false E:\work\github\ai\agent-plugin E:\work\s47-lanes\f64afd2`, `git -C E:\work\s47-lanes\f64afd2 checkout f64afd2dd97280c76fcdb908e5e1d0219eb02250`, then `pwsh -NoProfile -File tools/harness-gate/lanes/win.ps1` in that clone. When it ends, the same WSL steps run with the clone `~/src/dhs47-f64afd2` and `DSH_PYTHON` set.

### Run identifiers

`s47-win-1` to `s47-win-6`, `s47-wsl-1` to `s47-wsl-5` (local runs). Gate lanes on `12b821bf`, with records in `docs/stories/harness-DSH-M1/evidence/runs/`:

- `wsl-12b821b-20261206T1234Z` (and `-rehearse`): rehearsal passed (exit 0); the gate stopped at gate 5/14 `test`, exit 1. Gates 1 to 4 passed.
  - Five tests failed their preflight because the distro's `python3` has no pip: `TestPythonClientSuite`, `TestPythonWireSuite`, `TestPythonLauncherSuite`, `TestPythonRoundTripsGoSamples` (`src/sdk/python`) and `TestWheelInstallsAndRunsOnLanePython` (`internal/release/pywheel`). The tests ask for CPython 3.10+ with pip or `DSH_PYTHON`.
  - Two tests failed once under load: `TestStalledRejectionClosesTheTransport` (`internal/wire/sdkserver`) and `TestNextConnectionReportsTheLostInstance` (`internal/world/ssh`). Run again on the same clone with `-race -count=3`, both pass.
  - None of the seven is in a package this branch changes. With `DSH_PYTHON` set to python-build-standalone CPython 3.12.16, installed in the user's home and checked against the release's `SHA256SUMS`, the Python suites pass on the same clone.
- `wsl-12b821b-20261206T1244Z` (and `-rehearse`), the second run with `DSH_PYTHON` set: rehearsal passed (exit 0); gates 1 to 4 passed; gate 5/14 `test` failed on one test, exit 1. The Python suites and the three tests that failed in the first run all passed.
  - `TestScreenFailsDuringASend` (`internal/world/terminal`, `terminal_test.go:445`: "the attachment stopped at seq 0 after the failure at 399") failed once under the lane's load. On the same clone, `go -C src/harness test -race -shuffle=on -count=10 -run '^TestScreenFailsDuringASend$' ./internal/world/terminal/` passes, and so does the whole package with `-race -shuffle=on -count=2`. This branch does not change `internal/world/terminal` (`git diff origin/main...HEAD -- src/harness/internal/world/terminal` is empty).
- `wsl-12b821b-20261206T1251Z` (and `-rehearse`), the third run (wrapper `~/src/dhs47-12b821b-3.sh`: a fresh clone `~/src/dhs47-12b821b-3` at `12b821bf`, `DSH_PYTHON` set, then `wsl.sh`): rehearsal passed (exit 0); gates 1 to 4 passed; gate 5/14 `test` failed on one test, exit 1, ended 12:58:08Z. The tests that failed in runs 1 and 2 passed.
  - `TestFailedRejectionWriteClosesTheTransport` (`internal/wire/sdkserver`, `answer_test.go:534`: "settled {Outcome:unavailable Text: Detail:unbound}, want denied naming the failed write") failed once. On the same clone, `go -C src/harness test -race -shuffle=on -count=10 -run '^TestFailedRejectionWriteClosesTheTransport$' ./internal/wire/sdkserver/` passes.
- `win-12b821b-20261206T1232Z`: gates 1 to 4 passed; gate 5/14 `test` failed (18m31s), exit 1, ended 13:08:42Z (the record's last lines). `src/go` and `src/sdk` passed. In `src/harness` these failed: `TestPreflightVersionFloorAndStartTimeout` (`internal/testkit/browser`), `TestOpenBrowserFailsAndNeverSkipsWithoutAUsableChromium/too_old` (`internal/testkit/scenario`, the stub browser "did not start headless"), `TestStubTreeAndHomeGoAfterAFailedRun/startup_timeout` (`internal/testkit/web`), `TestStageFailureBeforeReadyReprobesOnce/unconfined_stage_dies` (`internal/world/sandbox/local`) and `TestDescendantHoldingStdout` (`internal/world/shellexec/bash`, "sandbox/launch-failed: wait for the stage: context deadline exceeded"). The `internal/cli` package hit its 10-minute timeout while `TestAdminCommandBesideALiveHeadlessRun`, 6 s in, was still building its binary in `testkit/launcher.Build`.
  - Rerun on this host after the lane (HEAD `f64afd2d`, which adds only a test and documentation to `12b821bf`):
    - `go -C src/harness test -race -count=1 ./internal/testkit/browser/ ./internal/testkit/scenario/ ./internal/testkit/web/ ./internal/world/shellexec/bash/ ./internal/world/sandbox/local/ -run 'TestPreflightVersionFloorAndStartTimeout|TestOpenBrowserFailsAndNeverSkipsWithoutAUsableChromium|TestStubTreeAndHomeGoAfterAFailedRun|TestStageFailureBeforeReadyReprobesOnce|TestDescendantHoldingStdout'`: four packages `ok`; `scenario` failed again on `too_old`.
    - The `scenario` test alone then passed with `-count=1 -v` (all four subtests) and with `-race -count=3`.
    - `go -C src/harness test -race -count=1 ./internal/cli/ -run '^(TestAdminCommandBesideALiveHeadlessRun|TestAdminTreeBuildsNoAgent|TestSandboxReportListsExposuresAndTheStatement)$' -v`: all three PASS, `TestAdminCommandBesideALiveHeadlessRun` in 11.23 s.
  - Of these packages, this branch changes only `internal/cli` (`sandbox.go`, `admin_test.go`). The timeout stack is in the unchanged launcher build, not in `sandbox status`.
- Lanes on `f64afd2d`, run one after the other, not at the same time, so they do not load the host together: a driver (`%TEMP%\s47-lanes-f64afd2.ps1`, log `%TEMP%\s47-lanes-f64afd2.log`) clones a clean `E:\work\s47-lanes\f64afd2` (core.autocrlf false), runs `win.ps1` there, then `wsl -e bash ~/src/dhs47-f64afd2.sh` (a fresh clone `~/src/dhs47-f64afd2`, `DSH_PYTHON` set, then `wsl.sh`). The Windows preflight passed. Both were running when this record was written; their records land in those clones as `win-f64afd2-<stamp>.txt` and `wsl-f64afd2-<stamp>.txt`.

### Results

Publication set: 177 + 2 rows, counts as above, `ok`. Closure check over 47.1..47.8: exit 1, **43 problems**, each "no observation run id" on a row that reads `pending (release candidate, M4-C-21)`. No row is missing, misplaced on a platform, or cites an unknown run. 21 rows carry a local surface observation, and 5 `macos` rows read `not run (macos-return-stage)`. The step stays open until the release-candidate observations exist. Local tests passed. Sandbox status: Windows Partial with three exposures and the statement; WSL with bwrap Full with no exposure and the statement.

### Manual checks

One local development-build check per step, 47.1 to 47.8, each observed as written (see register). The 47.5 and 47.6 checks name the half of the row that was observed.

### Cleanup evidence

Temporary homes were removed after each run (`Remove-Item -Recurse`, `rm -rf`); test fixtures live in `t.TempDir()`.

### Open items

- **47.7 / Linux "partial" (sent back to the 47.7 step text and the scenario, not edited here).** With bubblewrap installed and the harness home present, Linux reports `Full`, not `partial`, so "reports `partial` on the running machine" does not hold on the WSL lane (`s47-wsl-1`). Partial appears there only when bwrap is missing or the home does not exist yet (`s47-wsl-2`). The statement prints on both platforms.
- **47.5 / UTF-16 (sent back to filesystem.md, DH-ADR-FS-11 (a), and `DH-T-FS-27`).** The record says text with a UTF-16 byte-order mark is decoded; the built product refuses it with the UTF-8-only message (`TestTextToolsAreUTF8Only` asserts the refusal). [filesystem.md](../../../harness/limits/filesystem.md) states what the product does and cites this item.
- **47.6 / `dsh job list`.** No such command exists; the text is on the `job_list` tool's description, which the model sees, [docs/reference/tools.md](../../../reference/tools.md) lists, and `dsh tool describe job_list` prints inside a script turn (outside one it refuses: no tool endpoint).
- **Windows probe timeout.** Under host load the restricted-token probe can exceed the 5 s default and the report falls to Unconfined (`s47-win-1`); the report still lists every exposure and the statement.
- **Release-candidate observations (M4-C-21).** 43 rows of the Exit table are `pending (release candidate, M4-C-21)`: they need the signed release candidate of Stage 9.2 on the WSL lane and the Windows host, or a DH-S-32/DH-S-39 Windows run id, and neither exists yet.
- **Gate lanes: blocked, not passed.** Every lane on `12b821bf` stopped at gate 5/14 `test`, exit 1: three WSL runs and one Windows run (Run identifiers). Gates 1 to 4 passed on every run, and both rehearsals passed. Each run failed on different tests, and every one has since passed on rerun: WSL `TestStalledRejectionClosesTheTransport`, `TestNextConnectionReportsTheLostInstance`, `TestScreenFailsDuringASend` and `TestFailedRejectionWriteClosesTheTransport`; Windows the browser, scenario, web, sandbox/local and bash tests, and the `cli` timeout. None of the failing tests is in code this branch changes, except that the `cli` timeout hit a test in the `cli` package during the unchanged launcher build. No coverage result exists, because gate 5 stopped every run, so the 85%-per-package requirement of implementation-plan.md is not yet shown. The required check stays open until both lanes pass. Lanes on `f64afd2d`, run one at a time, were running when this record was written.
- **47.4 / `session.working-directory.2`.** It stays page text only. When the directory is gone, the product refuses each tool call with `workdir/unavailable` and the turn goes on with one notice (`TestWorkdirReachesRequestsToolsAndInbox`). That is not "every model turn is rejected", so the row is not cited as observed as written. Sent back to the owner of the working-directory record (the session views area) to reconcile the text with the product.
- **Windows `sandbox/local` `TestStageFailureBeforeReadyReprobesOnce`.** In isolation it fails about 1 run in 5 on this host: the stage's log is missing, or it reads "0 stages started", within the 500 ms launch limit. The package is not in this branch's diff.
