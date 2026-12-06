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
| 47.1 | Tools (6) | not ticked | Surface: a detached body's result now reads "outcome unknown" (`src/harness/internal/tools/core/deadline.go`; `TestDetachedResultSaysOutcomeUnknown`). Page `docs/harness/limits/tools.md`: next iteration. |
| 47.2 | Model providers (3) | not ticked | Page: next iteration. |
| 47.3 | Session store (5) | not ticked | Page: next iteration. |
| 47.4 | Session views (5) | not ticked | Page: next iteration. |
| 47.5 | Filesystem (8) | not ticked | Surface confirmed: `read` of a Latin-1 file fails "... is not UTF-8 text; the text tools read and edit UTF-8 only" (`src/harness/internal/world/fs/tools/text.go`; `TestLatin1ReadSaysUTF8Only`). Sent back: see Open items. Page: next iteration. |
| 47.6 | Execution (20) | not ticked | Surface: there is no `dsh job list` command; the model's `job_list` tool, which `dsh tool describe job_list` prints and `docs/reference/tools.md` lists, now says "Jobs and terminals end with the host: none survives a restart." (`src/harness/internal/delegate/jobs/tools/tools.go`; `TestJobListSaysJobsEndWithTheHost`; catalogue regenerated). Page: next iteration. |
| 47.7 | Sandbox and SSH (14) | not ticked | Surface: `dsh sandbox status` ends with an `exposures:` block, one line per missing or exposed effect, and the DH-ADR-SANDBOX-11 statement verbatim (`sandbox.Unaudited`); `--json` gains `statement` (`src/harness/internal/cli/sandbox.go`, `src/harness/internal/world/sandbox/unaudited.go`; `TestSandboxReportListsExposuresAndTheStatement`, `TestAdminTreeBuildsNoAgent`). The verdict head is unchanged, so `sandboxstatus.Parse` and the scenario readers, which stop at `backends:`, read it as before. Page: next iteration. |
| 47.8 | Script calling and workflows (8) | not ticked | Page: next iteration. |

## Scenarios

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Publication set equals the ledger | Windows | local | required | dev workstation | 3781c9cb + working tree | passed | `TestPublicationSetEqualsLedger` (`tools/harness-trace`) |
| Builder reads the merged ledger, not one fragment | Windows | local | required | dev workstation | 3781c9cb + working tree | passed | `TestBuilderReadsMergedLedger` |
| Observation platform matches the row | Windows | local | required | dev workstation | 3781c9cb + working tree | passed | `TestExitTablePlatformMatchesRow` (`t.TempDir()` copies) |
| Product states the limit | Windows | local | required | dev workstation | 3781c9cb + working tree | passed | `TestDetachedResultSaysOutcomeUnknown`, `TestLatin1ReadSaysUTF8Only` |
| Sandbox status shows partial and the unaudited statement | Windows | local | required | dev workstation | 3781c9cb + working tree | passed | `s47-win-2` below |
| Sandbox status shows partial and the unaudited statement | Linux (WSL) | local | required | Ubuntu 24.04.5 LTS (WSL2), bwrap | 3781c9cb + working tree | fail (reports `Full` with bwrap and an existing home, `s47-wsl-1`; the statement is printed) | see Open items |

## Owner defaults (M4-C-10)

| Stage | Default | Status |
| --- | --- | --- |
| DH-S-47 | Remaining scope boundaries of the core areas are published as known limits | pending (pages 47.1..47.8 next iteration; 47.9..47.15 in Stage 9.4) |

## Manual checks register

| Check | Step | Status | Notes |
| --- | --- | --- | --- |
| Read the page beside the product on one machine and record one limit observed as written | 47.1..47.8 | pending | Needs the pages; the product half of 47.7 is observed below (`s47-win-2`, `s47-wsl-1`). |

## Observations

Each run below used a dsh built at the branch head plus the working tree of this iteration (`dsh (devel) (3781c9cbce5570ee6c82c1aba6c145666123bc69-modified; go1.27.4; <os>/amd64)`), a fresh temporary home, and was removed afterwards.

| Run id | Platform | Command | Observed |
| --- | --- | --- | --- |
| `s47-win-1` | windows | `dsh --home <fresh temp> sandbox status` (host loaded by a concurrent `go test` run) | `state: Unconfined`, `backend: none`, `restricted-token: unavailable: ... the probe stage ended before ready: ... context deadline exceeded`; four `exposures:` lines (fs-write, network, harness-home, delegated-execution); then the statement. The 5 s default probe timeout expired; on an idle host the same build reports Partial (earlier run in this iteration). |
| `s47-win-2` | windows | `dsh --home <fresh temp> sandbox status`, user layer `- id: sandbox.local` / `merge: {probeTimeout: 60000000000}` | `state: Partial`, `backend: restricted-token`, `missing: network, harness-home, delegated-execution`, `restricted-token: available, canary refused, governs fs-write`; `exposures:` `network: a command can reach the network`, `harness-home: a command can write the harness home`, `delegated-execution: a command can ask a same-user service (a session bus, a task scheduler) to run a program outside the sandbox`; blank line; "The sandbox, approvals and permission controls reduce risk and are not a guarantee of isolation; this design has had no security review, as upstream had none." |
| `s47-wsl-1` | linux | Ubuntu 24.04.5 LTS (WSL2, kernel 6.18.58.1-microsoft-standard-WSL2), `/usr/bin/bwrap`; `h=$(mktemp -d); dsh --home $h sandbox status` | `state: Full`, `backend: bwrap`, `missing: none`, `exposed: none`, `bwrap: available, canary refused, governs fs-write, network, harness-home, delegated-execution`, `landlock: available, canary refused, governs fs-write, harness-home`; `exposures: none`; blank line; the same statement. |
| `s47-wsl-2` | linux | as `s47-wsl-1`, with a home that does not exist yet | `state: Partial`, `missing: harness-home`, one exposure line `harness-home: a command can write the harness home`, then the statement. |

The Exit table (one row per unit of 47.1..47.8, with its platform, page, surface, test and observation) is written with the pages in the next iteration; `harness-trace limits -evidence` reads it then.

## Evidence record (impl.md sec. 7.3)

### Source and build identity

Base commit `3781c9cbce5570ee6c82c1aba6c145666123bc69` plus this iteration's working tree; `go1.27.4`; Windows build `go -C src/harness build ./cmd/dsh`; Linux build the same with `CGO_ENABLED=0 GOOS=linux GOARCH=amd64`. No release candidate exists (Stage 9.2 unpublished), so no row is yet observed "with the release candidate" as M4-C-21 asks.

### Environment and fixture

Windows 11 developer host (restricted-token backend); WSL2 Ubuntu 24.04.5 LTS with bubblewrap. Fixtures are `t.TempDir()` files and fresh temporary homes. No macOS host (D-2).

### Exact tests and commands

- `$env:GOWORK='off'; go -C tools/harness-trace test ./...` and `go -C tools/harness-trace run . limits`
- `go -C src/harness test ./internal/tools/core/ ./internal/world/fs/tools/ ./internal/delegate/jobs/... ./internal/cli/ ./internal/world/sandbox/... ./tools/catalog/`
- the `dsh sandbox status` commands of the Observations

### Run identifiers

`s47-win-1`, `s47-win-2`, `s47-wsl-1`, `s47-wsl-2` (local runs; no lane run yet).

### Results

Publication set: 177 + 2 rows, counts as above, `ok`. Local tests: passed. Sandbox status: Windows Partial with three exposures and the statement; WSL with bwrap Full with no exposure and the statement.

### Manual checks

Pending (see register).

### Cleanup evidence

Temporary homes were removed after each run (`Remove-Item -Recurse`, `rm -rf`); test fixtures live in `t.TempDir()`.

### Open items

- **47.7 / Linux "partial" (sent back to the 47.7 step text and the scenario, not edited here).** With bubblewrap installed and the harness home present, Linux reports `Full`, not `partial`, so "reports `partial` on the running machine" does not hold on the WSL lane (`s47-wsl-1`). Partial appears there only when bwrap is missing or the home does not exist yet (`s47-wsl-2`). The statement prints on both platforms.
- **47.5 / UTF-16 (sent back to filesystem.md, DH-ADR-FS-11 (a), and `DH-T-FS-27`).** The record says text with a UTF-16 byte-order mark is decoded; the built product refuses it with the UTF-8-only message (`TestTextToolsAreUTF8Only` asserts the refusal). The page will state what the product does and cite this item.
- **47.6 / `dsh job list`.** No such command exists; the text is on the `job_list` tool's description (`dsh tool describe job_list`).
- **Windows probe timeout.** Under host load the restricted-token probe can exceed the 5 s default and the report falls to Unconfined (`s47-win-1`); the report still lists every exposure and the statement.
- Pages 47.1..47.8, the Exit table, the per-row observations (any/linux on the WSL lane, windows on the host, macos `not run (macos-return-stage)`) and the lane runs: next iteration.
