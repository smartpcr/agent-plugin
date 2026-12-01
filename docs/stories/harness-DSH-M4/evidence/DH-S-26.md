# DH-S-26 evidence

Closure status: open

Evidence record of impl.md DH-S-26 for story `harness:DSH-M4`. This file holds **part 2**
(implementation-plan Stage 3.2, the tool endpoint and the tool command line). Part 1 (Stage 3.1, jobs)
is recorded by its own workstream. DH-S-26 is **not** `built`: part 1 is absent, the gate lanes have not
run on a merge commit, and the TC-10 row below is still open.

**Kind.** Build, P0. Entry: impl.md DH-S-26 entry line (needs the M4 entry stage).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 26.4 | DH-D-TOOLS-4 (C109) `internal/tools/endpoint`, `internal/tools/scriptwire` | unmerged (branch `ws/harness-DSH-M4/phase-jobs-terminals-and-execution-worlds-stage-tool-endpoint-and-tool-command-line`) | AF_UNIX socket on every OS (Windows 10+), 32-byte per-call token, log-only nested events |
| 26.5 | DH-D-CLI-6 (C110) `internal/cli/toolcmd`, `dsh tool call\|list\|describe\|pick` | unmerged | RFC 6901 selector; statuses per app-cli.md |
| 26.6 | DH-D-PTC-1 (C111) `internal/program`, `program.mode` | unmerged | contract golden `internal/program/testdata/program/contract.golden`; shell tools host scripts, mask the token in captured output and revoke it at the first stop rung |

## Scenarios

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Script calls a tool through its own binary (TC-10) | Windows | local | required | dev workstation, pwsh 7 | unmerged | not run (the `dsh headless` turn is not driven; the same path from shell tool through real `dsh` to endpoint passes in `TestShellRunsDshToolThroughTheEndpoint`) | |
| Token dies with its hosting call | Windows | local | required | dev workstation | unmerged | passed (`TestShellRunsDshToolThroughTheEndpoint`: second `dsh` process exits 4) | |
| Token never persisted (ten calls, closed home) | Windows | local | required | dev workstation, modernc SQLite | unmerged | passed (`TestShellRunsDshToolThroughTheEndpoint`) | |
| Script-calling prompt contract stable | any | local | required | dev workstation | unmerged | passed (`internal/program` golden) | |
| All rows | Linux (WSL) | local lane | required | | | not run (lanes start on the evidence commit only) | |
| All rows | macOS | | required | | | not run (macos-return-stage) | |

## Owner defaults (M4-C-10)

| Default | Raised in | Text (impl.md sec. 9.1) | Confirmed | By | Commit |
| --- | --- | --- | --- | --- | --- |
| Jobs and terminals end with the host; no supervisor process | core sec. 6.3, host sec. 5.3 | as in impl.md sec. 9.1 | pending | | |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| | none | | | | manual |

## Evidence record (impl.md sec. 7.3)

### Source and build identity
Source: uncommitted work on the branch above, over base `34faa3cd`. Build: `go1.27.4 windows/amd64`;
`go -C src/harness build ./...` succeeds. No release binary hash yet (not built from a merge commit).

### Environment and fixture
Windows workstation, PowerShell 7 as the hosting shell, local sandbox backend under
`danger-full-access`, temp home with modernc SQLite (`t.TempDir()`), the `dsh` binary built by
`testkit/dshbin`.

### Exact tests and commands
- `go -C src/harness test -race ./internal/world/subprocess/... ./internal/world/shellexec/... ./internal/tools/... ./internal/program/... ./internal/cli/toolcmd/...`
- `go -C src/harness test ./internal/world/shellexec/tools/ -run TestShellRunsDshToolThroughTheEndpoint -v`
- `go -C src/harness test ./internal/archtest/...`
- `DSH_REQUIRE_SCENARIOS`: unset (no scenario gate run).

### Run identifiers
No CI run and no local run record yet. Credential kind: `none` (no model is called).

### Results
- Every package in the first command: `ok`.
- `TestShellRunsDshToolThroughTheEndpoint`: PASS (18.7 s). Ten hosting calls each log exactly one
  `tool/endpoint-call` with outcome `ok` and print the file's contents. `dsh tool list` exits 0. A second
  process with the first token exits 4. Eleven distinct tokens appear in no file of the closed home and
  no log line.
- `TestCollectorMasksValuesAcrossWrites`, `TestShellMasksTheTokenInCapturedOutput`,
  `TestShellStopRevokesTheTokenFirst`: PASS.
- archtest: `TestImportDirection`, `TestNoSpawnOutsideSubprocess`, `TestNoHTTPClientOutsideEgress` and
  `TestNoSetenvOutsideTheStarter` fail with the same messages as the branch base. These are not caused by
  this stage, and they are open.

### Manual checks
None.

### Cleanup evidence
The tests use `t.TempDir()` homes and the `dshbin` build directory, which `dshbin.Run` removes.

### Open items
- TC-10 through `dsh headless` with a replayed turn on a preset that mounts `program.mode`.
- The Linux (WSL) and Windows gate lanes on the evidence commit.
- Part 1 (jobs, Stage 3.1).
- The pre-existing archtest failures on the base.
- DH-S-26 stays `pending` in [enabling-table.md](enabling-table.md) until these are closed.
