# DH-S-39 evidence

Closure status: open

Evidence record of impl.md DH-S-39 for story `harness:DSH-M4` (implementation-plan Stage 7.1, platform
acceptance preflight and environment inventory). DH-S-39 is an acceptance stage: its 44 scenarios
(e2e-scenarios.md Phase 11; `acceptance.S39Scenarios`) run on the E1..E7 machines only after its entry
holds. 40 scenarios have a Linux or Windows half; 4 are macOS-only and, with the macOS half of
`DH-E-MEDIA-2`, are recorded `not run (macos-return-stage)` and never executed (D-2, M4-C-3). No row has run.

**Kind.** Acceptance. Entry (M4-C-1, D-1; `closure/entry.go` "DH-S-39"): DH-S-27, DH-S-28 and
DH-S-33..DH-S-38 built, with their guarded batches 27.8, 27.9, 28.3, 34.9, 35.7 and 38.4 passed, and
DH-S-22 and DH-S-32 **closed**, each cited by its closure commit.

## Entry confirmation

Checked with `harness-gate entry --story harness:DSH-M4 --stage DH-S-39 --scored` at `63a23b5b`. It exits
1 before reading any state: `docs/stories/harness-DSH-M4/evidence/DH-S-36.md:23: row has 5 cells, its
table 4 columns` (a parse error in DH-S-36's record, outside this stage). Read by hand from the records on
this branch:

| Prerequisite | Needed | State on this branch | Closure commit |
| --- | --- | --- | --- |
| DH-S-22 | closed (D-1) | no record (`docs/stories/harness-DSH-M3/evidence/DH-S-22.md` does not exist); open through step 22.12 | none |
| DH-S-32 | closed | open: its ClosureRecord has 0 of 17 rows `pass` (`evidence/DH-S-32.md`) | none |
| 27.8 | passed | not run (`evidence/DH-S-27.md`: "runner support in Stage 3.5; not run") | n/a |
| 27.9 | passed | not run (`evidence/DH-S-27.md`) | n/a |
| 28.3 | passed | not run (`evidence/DH-S-28.md`: "runner support in Stage 3.6; not run") | n/a |
| 34.9 | passed | no record (`evidence/DH-S-34.md` does not exist) | n/a |
| 35.7 | passed | open, not run (`evidence/DH-S-35.md`) | n/a |
| 38.4 | passed | no record (`evidence/DH-S-38.md` does not exist) | n/a |
| DH-S-27, DH-S-28, DH-S-33..DH-S-38 | built | open records; DH-S-34 and DH-S-38 have none | n/a |

The entry refuses the run: no DH-S-39 scenario may start, and this record stays open.

## Preflights

`harness-gate acceptance --stage DH-S-39` checks each service once per run before any scenario
(`acceptance.PreflightRows` over `acceptance.HostS39Probe`). A failed preflight records the row
`fail (preflight: <service>)`, never a skip, and the stage stays open. The per-row table is
`tools/harness-gate/acceptance/testdata/dhs39_preflight.golden` (`TestS39PreflightTableGolden`).

| Service | Rows | Check |
| --- | --- | --- |
| `linux-wsl` / `windows-host` | every Linux / Windows half | the lane host (`hostServiceProbe`) |
| route (`model-route-claude-code` or `-copilot`) | `claude-session` rows | one tiny completion on the selected route |
| `owner-runtime-key` | `owner-runtime-key` rows | D-3: read from the tester's shell only |
| `ssh-scratch-account` | EXEC-8, TOOLS-2, PTC-2 | `ssh -o BatchMode=yes $DSH_SSH_HOST_ALIAS true` exits 0 |
| `libreoffice` | MEDIA-1, MEDIA-2, MEDIA-3 | `soffice --version` (`DSH_SOFFICE` or PATH) prints LibreOffice |
| `mcp-servers` | CONNECT-1, CONNECT-7 | each `DSH_MCP_SERVERS` command line: initialize, its response, `notifications/initialized`, `tools/list` with at least one tool, then exit 0 once its input closes (ordered, bounded, reaped) |
| `os-keychain` | CONNECT-6 | write, read back and delete a probe item (`cmdkey` on Windows, `secret-tool` on Linux) |
| `acp-client` | SDK-3, ACPSDK-1 | the `DSH_ACP_CLIENT` command line, with the probe agent (`harness-gate acp-probe-agent`) in place of `{agent}`, sends initialize to the agent, which answers; the client must exit 0 |
| `python-runtime` | PYSDK-1..3 | `python -m pip --version` (`DSH_PYTHON`, else python3 or python) |
| `clean-vm` | PYSDK-1..3 | over SSH to the VM named by `DSH_CLEAN_VM`: `python3` (else `python`) `-m pip --version` answers and the VM's shell finds no go executable (`where.exe go` exits 1 on Windows; `command -v go` exits 1 or 127 printing nothing on POSIX; a go that is installed but whose `go version` fails still fails, and a search that cannot run fails); the controller keeps its own go |
| `chromium` | UICONV-4 (39.11), CONNECT-7 | `DSH_BROWSER` (pinned Chrome for Testing) set, and two concurrent headless starts, each major >= 150 |
| `tls-proxy` | BUNDLE-5, UTIL-1, CONNECT-5, CONNECT-6 | a fetch through `DSH_TLS_PROXY_URL` whose chain ends at `DSH_EXTRA_CA_CERTS` (an intercepting proxy) |
| `otlp-collector` | HOST-11 | `DSH_OTLP_COLLECTOR_URL` accepts an empty OTLP/HTTP logs batch |

Command lines use `acceptance.SplitCommandLines`: `;` separates commands, double quotes keep a path with
spaces whole (`"C:\Program Files\Server\server.exe" --stdio`).

## Environment inventory (E1..E7)

Values marked "verified" were read on the development host on 2026-12-03. The lab machines and accounts
are operator-owned: what they run is not visible from this branch and reads "not provided (operator)"
until the operator fills it in before the first scored run.

| Env | Provides (impl.md sec. 7.1) | Machine | OS build | Program versions | Owner | Stages |
| --- | --- | --- | --- | --- | --- | --- |
| E1 | real model API (signed-in route; owner key D-3) | not provided (operator) | not provided (operator) | `claude` / `copilot` CLI: not provided (operator) | operator (owner key: owner) | 39 (and 17, 19, 21, 22, 27, 32, 35, 38, 43, 48, ...) |
| E2 | Windows host | XD003 (development host, verified) | Windows NT 10.0.28000, 26H1 (verified) | Go 1.27.4, git 2.56.0, OpenSSH 9.5p2, Python 3.14.5, `cmdkey` (verified); no `soffice`, no Chrome on PATH | developer; lab Windows runners (`win11`, `ws2022`): not provided (operator) | 39 |
| E2 | Linux (WSL) host | XD003 WSL 2, Ubuntu-24.04 (verified) | Ubuntu 24.04.5 LTS, kernel 6.18.58.1-microsoft-standard-WSL2 (verified) | Python 3.12.3, bubblewrap 0.9.0, OpenSSH (verified); no `soffice`, no `secret-tool` | developer; lab `bwrap` / `landlock-only` / `no-sandbox` runners: not provided (operator) | 39 |
| E3 | SSH scratch account (M4-I-3) | not provided (operator) | not provided (operator) | sshd: not provided (operator); alias in `DSH_SSH_HOST_ALIAS` | operator | 28 (batch 28.3), 38, 39 (EXEC-8, TOOLS-2, PTC-2) |
| E4 | LibreOffice, MCP servers | not provided (operator) | not provided (operator) | LibreOffice: not installed on the development host (verified); lab version not provided (operator) | operator | 39 |
| E5 | pinned Chrome for Testing, MCP servers | not provided (operator) | not provided (operator) | Chrome for Testing (`DSH_BROWSER`, major >= 150): not provided (operator) | operator | 39 |
| E6 | OS keychain, OTLP collector, TLS-intercepting proxy | not provided (operator) | not provided (operator) | collector, proxy and per-run CA: not provided (operator) | operator | 39 |
| E7 | ACP client, CPython with pip, clean VM per platform | not provided (operator) | not provided (operator) | ACP client, CPython: not provided (operator) | operator | 39 |

macOS: no machine (D-2); every macOS row reads `not run (macos-return-stage)`.

## Runner and workflow

`harness-gate acceptance --story harness:DSH-M4 --stage DH-S-39 --lane wsl|win --route claude-code|copilot
[--scenario IDs] [--log FILE]... --evidence FILE|--run ID` runs gates entry, preflight and scenarios,
then the secret scan (`TestS39RunnerRecordsPreflightFailure`, `TestS39AcceptanceCommandSelectsRows`). A
macOS-only ID, or an ID with no half on the chosen lane, is refused before anything starts
(`TestSelectS39MixedLanes`). The clean VM is a separate target reached over SSH, so the controller keeps
the go toolchain harness-gate needs (`TestS39CleanVMTargetBesideControllerGo`).

The `s39` job of `.github/workflows/harness-scenarios.yml` (dispatch of DH-S-39 only; the hosted preflight
job skips it) has one matrix row per Linux or Windows half, 70 in all, each with its step, lane and
credential column, on its lane's lab runner; owner-runtime-key rows start nothing and fail, so they stay
open for the owner's interactive run (D-3). The TEC-3 endpoints come from the `dsh-m4-acceptance`
environment's variables (`DSH_SSH_HOST_ALIAS` .. `DSH_CLEAN_VM`); no secret is read
(`TestS39WorkflowRows`).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 7.1a | Entry confirmation (this record) | | entry refused |
| 7.1b | TEC-3 preflights (`acceptance/dhs39.go`, `dhs39probe.go`, `dhs39stdio.go`; runner `s32run.go`) | | package tests pass |
| 7.1c | E1..E7 inventory (this record) | | operator-owned values pending |
| 7.1d | 44 runners in `harness-scenarios.yml` with credential column | | `s39` job, 70 halves; `TestS39WorkflowRows` passes |
| 7.3a | 39.7 TOOLS-2/3/4, CLI-3; 39.8 STORAGE-3 on Linux and Windows | | attempted at `3285f66` on both lanes: entry refused |
| 7.3b | 39.9 JOBS-1; 39.10 PTC-2/3/4 | | attempted at `3285f66` on both lanes: entry refused |
| 7.3c | 39.11 UICONV-4; 39.12 SDK-2; 39.13 BOOT-4 | | attempted at `3285f66` on both lanes: entry refused |
| 7.3d | 39.14 BUNDLE-5 and its enabling-table rows (`closure/dhs39enable.go`); 39.15 UTIL-1 | | rows regenerated: disabled (no pass); package tests pass |

## Stage 7.3: tools, jobs, workflows, clients and proxy (39.7 .. 39.15)

Both lanes ran `harness-gate acceptance --stage DH-S-39 --lane wsl|win --scenario <the 14 IDs below>` at
`3285f66` on the development host (Windows lane: XD003; WSL lane: a clean clone in XD003's Ubuntu-24.04).
Each stopped at gate 1, entry, exit 1, before any preflight or scenario:
`docs/stories/harness-DSH-M4/evidence/DH-S-36.md:23: row has 5 cells, its table 4 columns`. The run
records are [runs/DH-S-39-s39-73-win-3285f66.txt](runs/DH-S-39-s39-73-win-3285f66.txt) (sha256
`1674c550...011c`) and [runs/DH-S-39-s39-73-wsl-3285f66.txt](runs/DH-S-39-s39-73-wsl-3285f66.txt) (sha256
`5416ad29...ea5`); each passed its secret scan. Past that parse error the entry still refuses: DH-S-22 and
DH-S-32 are not closed (see "Entry confirmation"). The 28 Linux and Windows rows stay
`not run (entry refused)`; DH-S-39 stays open.

| Step | Scenario | Scenario test (`//dsh:scenario`) | Credential | Extra preflights |
| --- | --- | --- | --- | --- |
| 39.7 | DH-E-TOOLS-2 | `testkit/scenarios/tools_nested_scenario_test.go` | none | ssh-scratch-account |
| 39.7 | DH-E-TOOLS-3 | `testkit/scenarios/tools_deadline_scenario_test.go` | none | - |
| 39.7 | DH-E-TOOLS-4 | `testkit/scenarios/tools_nested_scenario_test.go` | none | - |
| 39.7 | DH-E-CLI-3 | `testkit/scenarios/cli_tool_status_scenario_test.go` | claude-session | - |
| 39.8 | DH-E-STORAGE-3 | `testkit/scenarios/storage_spill_scenario_test.go` | owner-runtime-key | - |
| 39.9 | DH-E-JOBS-1 | `testkit/scenarios/jobs_host_kill_scenario_test.go` | none | - |
| 39.10 | DH-E-PTC-2, -3, -4 | `testkit/scenarios/workflow_backend_scenario_test.go` | none | ssh-scratch-account (PTC-2) |
| 39.11 | DH-E-UICONV-4 | `testkit/scenarios/uiconv_approval_scenario_test.go` | none | chromium (two instances) |
| 39.12 | DH-E-SDK-2 | `testkit/scenarios/sdk_client_loss_scenario_test.go` | none | - |
| 39.13 | DH-E-BOOT-4 | `testkit/scenarios/boot_watchdog_scenario_test.go` | none | - |
| 39.14 | DH-E-BUNDLE-5 | `testkit/scenarios/bundle_profiles_scenario_test.go` | owner-runtime-key | tls-proxy |
| 39.15 | DH-E-UTIL-1 | `testkit/scenarios/egress_proxy_scenario_test.go` | owner-runtime-key | tls-proxy |

**39.14 and the enabling table.** `acp` and `sdk-minimal` are gated on DH-E-BUNDLE-5 (`profile.Gate`);
the scenario runs them through the Stage 6.8 acceptance-candidate path. `harness-gate acceptance --stage
DH-S-39` opens the candidate run itself (`tools/harness-gate/candidate`, `withCandidate` in `s32run.go`):
before the scenarios start it appends `{run, stage, home}` to `<user cache dir>/dsh/acceptance/runs.jsonl`
with a fresh scratch home and sets `DSH_ACCEPTANCE_RUN` (the `--run` id, else the evidence file's name) in
the scenarios' environment; after them it removes its own line and the home, keeping every other line. Each
read-check-write of the ledger holds `runs.jsonl.lock` exclusively (flock / LockFileEx), so runners on one
machine never share an ID or drop or restore each other's lines. A
taken id or a ledger it cannot write starts no scenario. Nor does a ledger dsh would refuse: the runner
decodes it as `profile.ParseLedger` does (one object per line, unknown fields refused) and stops before the
home or its line exist, naming the bad line and leaving the ledger as it was. The boot therefore reads `acceptance-candidate`
and never writes the table. `TestGatedProfilesSendOnlyModelRequests` reads that ledger as a file
(scenarioimport: no product import), refuses a run that is not DH-S-39's, launches both profiles on its
home and asserts each reports `acceptance-candidate`; every proxy-log line during each profile's run names
exactly a model host (parsed by `egressHost`, compared whole by `egressAllowed`, so a model host in a path,
query, user part or longer host name fails); `sdk-minimal` offers exactly the persistent shell and
`read_image`; and the outside write was attempted and refused (`outside=` non-zero) with no file left (a
stat error other than not-found fails). The three profile rows of
[enabling-table.md](enabling-table.md) are regenerated from this record's two DH-E-BUNDLE-5 rows
(`closure.S39ProfileStates`, `closure.RegenerateProfiles`): a platform is enabled only by one `pass` row
with its commit, `owner-runtime-key` in its Environment cell and its run record in Artifacts (the
closure's evidence rule, `evidenceBlockers`); a replay, a pass without a commit or run record, a
preflight failure, `skip` or a missing row leaves it disabled naming the result, and macOS is always
`disabled (D-2)`. `TestS39ProfilesEnabledAfterBundle5Passes` checks a copy of this record with both rows
`pass` against `closure/testdata/dhs39_enabling/profiles_pass.golden`; `TestS39CommittedProfileRows`
holds the committed table equal to this record's regeneration (today: disabled on Linux and Windows,
`not run (entry refused)`); `TestRecordedFollowsEnablingTable` (src/harness `boot/profile`) holds the
compiled-in `profile.Recorded()` equal to the table, so the binary enables the profiles on exactly the
platforms the table does. On a recorded pass, the same change edits the row, regenerates the table and adds
the GOOS to `profile.recorded`.

## Scenarios

| Scenario | Variant | Venue | Leg | Environment | Commit | Result | Artifacts |
| --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-UTIL-2 | Linux (WSL) | acceptance | required | E6; claude-session | | not run (entry refused) | |
| DH-E-SANDBOX-2 | Linux (WSL) | acceptance | required | E2; none | | not run (entry refused) | |
| DH-E-SANDBOX-3 | macOS | acceptance | required | | | not run (macos-return-stage) | |
| DH-E-HOST-11 | Linux (WSL) | acceptance | required | E6; none | | not run (entry refused) | |
| DH-E-HOST-11 | Windows | acceptance | required | E6; none | | not run (entry refused) | |
| DH-E-SANDBOX-5 | Linux (WSL) | acceptance | required | E1, E2; claude-session | | not run (entry refused) | |
| DH-E-SANDBOX-5 | Windows | acceptance | required | E1, E2; claude-session | | not run (entry refused) | |
| DH-E-EXEC-8 | Linux (WSL) | acceptance | required | E1, E2, E3; none | | not run (entry refused) | |
| DH-E-EXEC-8 | Windows | acceptance | required | E1, E2, E3; none | | not run (entry refused) | |
| DH-E-HOST-7 | Linux (WSL) | acceptance | required | E2; claude-session | | not run (entry refused) | |
| DH-E-HOST-8 | macOS | acceptance | required | | | not run (macos-return-stage) | |
| DH-E-HOST-9 | Windows | acceptance | required | E1; claude-session | | not run (entry refused) | |
| DH-E-EXEC-2 | macOS | acceptance | required | | | not run (macos-return-stage) | |
| DH-E-EXEC-3 | Windows | acceptance | required | E1; none | | not run (entry refused) | |
| DH-E-EXEC-7 | Windows | acceptance | required | E1; none | | not run (entry refused) | |
| DH-E-EXEC-4 | Linux (WSL) | acceptance | required | E2; none | | not run (entry refused) | |
| DH-E-EXEC-5 | macOS | acceptance | required | | | not run (macos-return-stage) | |
| DH-E-EXEC-6 | Windows | acceptance | required | E1; none | | not run (entry refused) | |
| DH-E-TOOLS-2 | Linux (WSL) | acceptance | required | E1, E2, E3; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-wsl-3285f66.txt) |
| DH-E-TOOLS-2 | Windows | acceptance | required | E1, E2, E3; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-win-3285f66.txt) |
| DH-E-TOOLS-3 | Linux (WSL) | acceptance | required | E1, E2; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-wsl-3285f66.txt) |
| DH-E-TOOLS-3 | Windows | acceptance | required | E1, E2; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-win-3285f66.txt) |
| DH-E-TOOLS-4 | Linux (WSL) | acceptance | required | E1, E2; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-wsl-3285f66.txt) |
| DH-E-TOOLS-4 | Windows | acceptance | required | E1, E2; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-win-3285f66.txt) |
| DH-E-CLI-3 | Linux (WSL) | acceptance | required | E1, E2; claude-session | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-wsl-3285f66.txt) |
| DH-E-CLI-3 | Windows | acceptance | required | E1, E2; claude-session | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-win-3285f66.txt) |
| DH-E-STORAGE-3 | Linux (WSL) | acceptance | required | E1, E2; owner-runtime-key | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-wsl-3285f66.txt) |
| DH-E-STORAGE-3 | Windows | acceptance | required | E1, E2; owner-runtime-key | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-win-3285f66.txt) |
| DH-E-JOBS-1 | Linux (WSL) | acceptance | required | E1, E2; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-wsl-3285f66.txt) |
| DH-E-JOBS-1 | Windows | acceptance | required | E1, E2; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-win-3285f66.txt) |
| DH-E-PTC-2 | Linux (WSL) | acceptance | required | E1, E2, E3; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-wsl-3285f66.txt) |
| DH-E-PTC-2 | Windows | acceptance | required | E1, E2, E3; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-win-3285f66.txt) |
| DH-E-PTC-3 | Linux (WSL) | acceptance | required | E1, E2; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-wsl-3285f66.txt) |
| DH-E-PTC-3 | Windows | acceptance | required | E1, E2; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-win-3285f66.txt) |
| DH-E-PTC-4 | Linux (WSL) | acceptance | required | E1, E2; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-wsl-3285f66.txt) |
| DH-E-PTC-4 | Windows | acceptance | required | E1, E2; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-win-3285f66.txt) |
| DH-E-UICONV-4 | Linux (WSL) | acceptance | required | E1, E2, E5; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-wsl-3285f66.txt) |
| DH-E-UICONV-4 | Windows | acceptance | required | E1, E2, E5; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-win-3285f66.txt) |
| DH-E-SDK-2 | Linux (WSL) | acceptance | required | E1, E2; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-wsl-3285f66.txt) |
| DH-E-SDK-2 | Windows | acceptance | required | E1, E2; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-win-3285f66.txt) |
| DH-E-BOOT-4 | Linux (WSL) | acceptance | required | E1, E2; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-wsl-3285f66.txt) |
| DH-E-BOOT-4 | Windows | acceptance | required | E1, E2; none | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-win-3285f66.txt) |
| DH-E-BUNDLE-5 | Linux (WSL) | acceptance | required | E6; owner-runtime-key | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-wsl-3285f66.txt) |
| DH-E-BUNDLE-5 | Windows | acceptance | required | E6; owner-runtime-key | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-win-3285f66.txt) |
| DH-E-UTIL-1 | Linux (WSL) | acceptance | required | E6; owner-runtime-key | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-wsl-3285f66.txt) |
| DH-E-UTIL-1 | Windows | acceptance | required | E6; owner-runtime-key | 3285f66 | not run (entry refused) | [run record](runs/DH-S-39-s39-73-win-3285f66.txt) |
| DH-E-CONNECT-1 | Linux (WSL) | acceptance | required | E5; claude-session | | not run (entry refused) | |
| DH-E-CONNECT-1 | Windows | acceptance | required | E5; claude-session | | not run (entry refused) | |
| DH-E-CONNECT-5 | Linux (WSL) | acceptance | required | E6; claude-session | | not run (entry refused) | |
| DH-E-CONNECT-5 | Windows | acceptance | required | E6; claude-session | | not run (entry refused) | |
| DH-E-CONNECT-6 | Linux (WSL) | acceptance | required | E6; owner-runtime-key | | not run (entry refused) | |
| DH-E-CONNECT-6 | Windows | acceptance | required | E6; owner-runtime-key | | not run (entry refused) | |
| DH-E-CONNECT-7 | Linux (WSL) | acceptance | required | E5; claude-session | | not run (entry refused) | |
| DH-E-CONNECT-7 | Windows | acceptance | required | E5; claude-session | | not run (entry refused) | |
| DH-E-EXT-1 | Linux (WSL) | acceptance | required | E1, E2; claude-session | | not run (entry refused) | |
| DH-E-EXT-1 | Windows | acceptance | required | E1, E2; claude-session | | not run (entry refused) | |
| DH-E-EXT-2 | Linux (WSL) | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-EXT-2 | Windows | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-EXT-4 | Linux (WSL) | acceptance | required | E1, E2; claude-session | | not run (entry refused) | |
| DH-E-EXT-4 | Windows | acceptance | required | E1, E2; claude-session | | not run (entry refused) | |
| DH-E-MEDIA-1 | Linux (WSL) | acceptance | required | E4; none | | not run (entry refused) | |
| DH-E-MEDIA-2 | Windows | acceptance | required | E4; none | | not run (entry refused) | |
| DH-E-MEDIA-2 | macOS | acceptance | required | | | not run (macos-return-stage) | |
| DH-E-MEDIA-3 | Linux (WSL) | acceptance | required | E4; none | | not run (entry refused) | |
| DH-E-MEDIA-3 | Windows | acceptance | required | E4; none | | not run (entry refused) | |
| DH-E-SDK-3 | Linux (WSL) | acceptance | required | E7; owner-runtime-key | | not run (entry refused) | |
| DH-E-SDK-3 | Windows | acceptance | required | E7; owner-runtime-key | | not run (entry refused) | |
| DH-E-ACPSDK-1 | Linux (WSL) | acceptance | required | E7; owner-runtime-key | | not run (entry refused) | |
| DH-E-ACPSDK-1 | Windows | acceptance | required | E7; owner-runtime-key | | not run (entry refused) | |
| DH-E-PYSDK-1 | Linux (WSL) | acceptance | required | E7; owner-runtime-key | | not run (entry refused) | |
| DH-E-PYSDK-1 | Windows | acceptance | required | E7; owner-runtime-key | | not run (entry refused) | |
| DH-E-PYSDK-2 | Linux (WSL) | acceptance | required | E7; none | | not run (entry refused) | |
| DH-E-PYSDK-2 | Windows | acceptance | required | E7; none | | not run (entry refused) | |
| DH-E-PYSDK-3 | Linux (WSL) | acceptance | required | E7; none | | not run (entry refused) | |
| DH-E-PYSDK-3 | Windows | acceptance | required | E7; none | | not run (entry refused) | |

## Owner defaults (M4-C-10)

| Default | Raised in | Text (impl.md sec. 9.1) | Confirmed | By | Commit |
| --- | --- | --- | --- | --- | --- |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |

## Evidence record (impl.md sec. 7.3)

### Source and build identity
Branch `ws/harness-DSH-M4/phase-platform-acceptance-on-real-systems-stage-platform-acceptance-preflight-and-environment-inventory`
from `63a23b5b`. No scored run, so no build is recorded.

### Environment and fixture
See "Environment inventory (E1..E7)".

### Exact tests and commands
- `go test ./acceptance/` and `go test -race -run 'TestS39|TestSplit' ./acceptance/` in `tools/harness-gate` (`GOWORK=off`): ok.
- `go test -run 'TestS32|TestS39' .` in `tools/harness-gate`: ok.
- `go vet` (default tags and `-tags=replay,scenario,bench`) on `. ./acceptance/`: exit 0.
- Stage 7.3: `go test -run TestS39 ./closure/` in `tools/harness-gate` (`GOWORK=off`): ok;
  `go test -run 'TestRecordedFollowsEnablingTable|TestGatedProfiles' ./internal/boot/profile/` in
  `src/harness`: ok; `go vet ./closure/`: exit 0.
- Stage 7.3 runs: `harness-gate acceptance --story harness:DSH-M4 --stage DH-S-39 --lane win|wsl
  --scenario DH-E-TOOLS-2,DH-E-TOOLS-3,DH-E-TOOLS-4,DH-E-CLI-3,DH-E-STORAGE-3,DH-E-JOBS-1,DH-E-PTC-2,DH-E-PTC-3,DH-E-PTC-4,DH-E-UICONV-4,DH-E-SDK-2,DH-E-BOOT-4,DH-E-BUNDLE-5,DH-E-UTIL-1
  --run s39-73-<lane>-3285f66`: exit 1 at gate entry (records under `runs/`).

### Run identifiers
Stage 7.3 attempts at `3285f66`: `s39-73-win-3285f66` (sha256 `1674c5506c90f0ad6543d5ce0bf7ed7c54aa3080c59f809372997e80169f011c`)
and `s39-73-wsl-3285f66` (sha256 `5416ad29c4338519a6f8477fef02535c0e469964fc72dcf9b890771105781ea5`),
credential kind `none` (no scenario started). Neither is a scored run.

### Results
No row has run. 70 Linux and Windows halves read `not run (entry refused)`; 5 macOS rows read
`not run (macos-return-stage)`. DH-S-39 is open.

### Manual checks
None yet.

### Cleanup evidence
None: nothing ran.

### Open items
- The entry: DH-S-22 and DH-S-32 closed; guarded batches 27.8, 27.9, 28.3, 34.9, 35.7 and 38.4 passed; the
  DH-S-36 record's table parse error fixed by its owner.
- The operator-owned E1 and E3..E7 values in the inventory, and the lab runner labels.
- The `dsh-m4-acceptance` environment variables for the TEC-3 endpoints (operator).
- Human review of the keychain and TLS-trust probes (`acceptance/dhs39probe.go`).
- Stage 7.3: all nine scenarios of 7.3 are authored (table above) and take their machine-specific
  commands as `DSH_SCENARIO_*` inputs, which the lab runners must supply; their log checks are pinned by
  fixtures over the product's payload shapes (`testkit/scenarios/s39_checks_test.go`).
- Stage 7.3: the DH-S-36 record's table parse error (line 23) stops the entry gate before it reads any
  state; it is DH-S-36's to fix.
- `main` at `3285f66`: the `tools/harness-gate` root and `acceptance` test packages do not build
  (`acceptance.CleanVMEnv` undefined in `s39run_test.go` and `acceptance/dhs39_test.go` after its rename to
  `CleanVMEnvFor`), and `closure.TestM4StageEntriesMatchImpl` fails on DH-S-35; both predate Stage 7.3.