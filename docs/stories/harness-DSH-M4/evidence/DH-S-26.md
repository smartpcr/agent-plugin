# DH-S-26 evidence

Closure status: open

Evidence record of impl.md DH-S-26 for story `harness:DSH-M4`. This file holds **part 2**
(implementation-plan Stage 3.2, the tool endpoint and the tool command line). Part 1 (Stage 3.1, jobs)
is recorded by its own workstream. DH-S-26 is **not** `built`: part 1 is absent and the gate lanes have
not run on the evidence commit.

**Kind.** Build, P0. Entry: impl.md DH-S-26 entry line (needs the M4 entry stage).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 26.4 | DH-D-TOOLS-4 (C109) `internal/tools/endpoint`, `internal/tools/scriptwire` | `c3b828a8` (branch `ws/harness-DSH-M4/phase-jobs-terminals-and-execution-worlds-stage-tool-endpoint-and-tool-command-line`, not merged) | AF_UNIX socket on every OS (Windows 10+), 32-byte per-call token, log-only nested events |
| 26.5 | DH-D-CLI-6 (C110) `internal/cli/toolcmd`, `dsh tool call\|list\|describe\|pick` | `c3b828a8` | RFC 6901 selector; statuses per app-cli.md |
| 26.6 | DH-D-PTC-1 (C111) `internal/program`, `program.mode` | `c3b828a8` | contract golden `internal/program/testdata/program/contract.golden`; shell tools host scripts, mask the token in captured output and revoke it at the first stop rung |

## Scenarios

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Script calls a tool through its own binary (TC-10) | Windows | local | required | dev workstation, pwsh 7, `dsh` built with `-tags testhook` | `c3b828a8` + test-only diff | passed (`boot/builtin` `TestReleaseProgramModeRunsDshTool`: `dsh --layer program-mode.yml headless --replay`; see note 1) | |
| Token dies with its hosting call | Windows | local | required | dev workstation | `c3b828a8` | passed (`TestShellRunsDshToolThroughTheEndpoint`: second `dsh` process exits 4) | |
| Token never persisted (ten calls, closed home) | Windows | local | required | dev workstation, modernc SQLite | `c3b828a8` + test-only diff | passed (`TestShellRunsDshToolThroughTheEndpoint`: every column of every row of every table, read back through SQLite after close, plus every home file and log line; see note 2) | |
| Script-calling prompt contract stable | any | local | required | dev workstation | `c3b828a8` | passed (`internal/program` golden) | |
| All rows | Linux (WSL) | local lane | required | | | not run (lanes start on the evidence commit only) | |

Note 1 (TC-10). The plan's wording names `read_file --arg path=a.txt`; the release tool is `read` with
argument `file_path`, so the script runs `dsh tool call read --arg file_path=note.txt --text` and then
`dsh tool list`. No release profile mounts a shell yet (DSH-M2-GAPS R-10: `shellexec.tools` and the shell
executors are built only with `-tags testhook`), so the run uses the testhook build. Its layer inserts
`sandbox.local`, `shellexec.testkit-shells` and `shellexec.tools`, opens `sandbox.policy` to
`danger-full-access`, and merges `fs.tools`, `shellexec.tools` and `program.mode` into `preset.standard`.
The same binary is put on `PATH` as `dsh`. The replay is authored at test time with placeholder
digests, because the shell tool's name differs per OS. The test asserts: exit 0; the program section is in
the step's system message; the shell result is not an error and holds the note and the tool list;
exactly one `tool/endpoint-call` (`read`); and no exported event holds `DSH_TOOL_TOKEN=`. With
`program.mode: {}` removed from the layer, all three content assertions fail (checked once).

Note 2 (row scan). The scan reopens the closed home with `sqlite.OpenHome` and, in one `ReadTx`,
runs `SELECT *` on every table in `sqlite_master`. Each TEXT or BLOB value is checked as SQLite
returns it, so a value split across overflow pages is seen whole. The scan must also find the workspace
file's name in some row, or it fails as vacuous. Injecting that name into the token set makes it report
`table events column data holds a token` (checked once). The raw file scan stays for the journal and
spill files.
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
Source: commit `c3b828a8fde3de048d19e0ae1053ac254c30546c` on the branch above (not merged). The
iteration-5 diff over it is test and doc only: `git diff --stat c3b828a8 -- src ':(exclude)*_test.go'
is empty, so the binaries below are those of `c3b828a8`. Toolchain: `go1.27.4 windows/amd64`.

| Binary | Command (from `src/harness`) | SHA-256 |
| --- | --- | --- |
| release `dsh.exe` | `go build -buildvcs=false -trimpath -o dsh.exe ./cmd/dsh` | `73207d7242c20f0066a7692111d7785730535291531530a7995b1f15efde5f28` |
| testhook `dsh.exe` (TC-10) | `go build -buildvcs=false -trimpath -tags testhook -o dsh.exe ./cmd/dsh` | `34cc6ab5bed4cc8984f4113be42037911431a4d21b7641303a62f8e6486421e0` |

`-buildvcs=false -trimpath` keeps the digest independent of the checkout's path and of uncommitted
files. A second build gave the same digest. The tests themselves run the `dshbin` build, which is not
hashed.

### Environment and fixture
Windows workstation, PowerShell 7 as the hosting shell, local sandbox backend under
`danger-full-access`, temp home with modernc SQLite (`t.TempDir()`), the `dsh` binary built by
`testkit/dshbin`.

### Exact tests and commands
- `go -C src/harness test -race ./internal/world/subprocess/... ./internal/world/shellexec/... ./internal/tools/... ./internal/program/... ./internal/cli/toolcmd/...`
- `go -C src/harness test ./internal/world/shellexec/tools/ -run TestShellRunsDshToolThroughTheEndpoint -v`
- `go -C src/harness test -race ./internal/boot/builtin/ -run 'TestReleaseProgramModeRunsDshTool|TestReleaseReplay|TestSetsBuild' -v`
- `go -C src/harness test ./internal/archtest/...`
- `DSH_REQUIRE_SCENARIOS`: unset (no scenario gate run).

### Run identifiers
No CI run and no local run record yet. Credential kind: `none` (no model is called).

### Results
- Every package in the first command: `ok`.
- `TestShellRunsDshToolThroughTheEndpoint`: PASS (18.7 s). Ten hosting calls each log exactly one
  `tool/endpoint-call` with outcome `ok` and print the file's contents. `dsh tool list` exits 0. A second
  process with the first token exits 4. Eleven distinct tokens appear in no column value of any row of
  the closed home's database, in no file of the home and in no log line.
- `TestReleaseProgramModeRunsDshTool`: PASS (about 6 s).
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
- TC-10 on a release (untagged) build, once a release profile mounts a shell (R-10).
- The Linux (WSL) and Windows gate lanes on the evidence commit.
- Part 1 (jobs, Stage 3.1).
- The pre-existing archtest failures on the base.
- DH-S-26 stays `pending` in [enabling-table.md](enabling-table.md) until these are closed.
