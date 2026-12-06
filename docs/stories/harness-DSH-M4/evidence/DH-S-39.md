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
| 7.2a | DH-E-EXEC-3 runner (step 39.5), `exec_job_scenario_test.go` | | written; not run (entry refused) |
| 7.2b | DH-E-EXEC-4 runner (step 39.6), `exec_persistent_bash_scenario_test.go` | | written; not run (entry refused) |
| 7.2c | DH-E-EXEC-6 runner (step 39.6), `exec_persistent_pwsh_scenario_test.go` | | written; not run (entry refused) |
| 7.2d | DH-E-SANDBOX-5 runner (step 39.3), `sandbox_owner_boundary_scenario_test.go`; DH-E-HOST-11 runner (step 39.2), `host_telemetry_collector_scenario_test.go`, over the testhook sender `boot/builtin/testhook_sender.go` | | written; not run (entry refused) |
| 7.2e | Scored attempts of steps 39.1..39.6 on a clean commit | | pending |
| 7.3a | 39.7 TOOLS-2/3/4, CLI-3; 39.8 STORAGE-3 on Linux and Windows | | attempted at `3285f66` on both lanes: entry refused |
| 7.3b | 39.9 JOBS-1; 39.10 PTC-2/3/4 | | attempted at `3285f66` on both lanes: entry refused |
| 7.3c | 39.11 UICONV-4; 39.12 SDK-2; 39.13 BOOT-4 | | attempted at `3285f66` on both lanes: entry refused |
| 7.3d | 39.14 BUNDLE-5 and its enabling-table rows (`closure/dhs39enable.go`); 39.15 UTIL-1 | | rows regenerated: disabled (no pass); package tests pass |
| 7.4 (39.18) | `DH-E-MEDIA-1`, `-2`, `-3` authored (`src/harness/internal/testkit/scenarios/media_office_scenario_test.go`) | | compiles under `-tags scenario`; indexed once under DH-S-39; not run (entry refused) |
| 7.4 (39.17) | `DH-E-EXT-1`, `-2`, `-4` authored (`src/harness/internal/testkit/scenarios/ext_plugin_scenario_test.go`; the plugin is a Python program the test writes) | | compiles under `-tags scenario`; indexed once under DH-S-39; not run (entry refused) |
| 7.4 (39.16) | `DH-E-CONNECT-1`, `-5`, `-6`, `-7` authored (`src/harness/internal/testkit/scenarios/connect_scenario_test.go`; servers, pages, vendor key and TLS proxy are operator inputs) | | compiles under `-tags scenario`; indexed once under DH-S-39; not run (entry refused) |
| 7.4 (39.19) | `DH-E-SDK-3`, `DH-E-ACPSDK-1` authored (`src/harness/internal/testkit/scenarios/acp_sdk_scenario_test.go`; the E7 ACP client is an operator input, the test binary taps its stdio) | | compiles under `-tags scenario`; indexed once under DH-S-39; not run (entry refused) |
| 7.4 (39.20) | `DH-E-PYSDK-1`, `-2`, `-3` and the acceptance-wheel workflow authored (`src/harness/internal/testkit/scenarios/pysdk_wheel_scenario_test.go`: `gh release download` and SHA256SUMS check on the controller, scp to the lane's E7 clean VM, the SHA-256 re-checked there, user-style pip/uv install and every driver run there over ssh, each wheel's file name and SHA-256 appended to `DSH_SCENARIO_PYSDK_RECORD`) | | compiles under `-tags scenario`; indexed once under DH-S-39; not run (entry refused) |
| 7.5a | ClosureRecord (this record) and its check `closure.S39Ready` (`tools/harness-gate/closure/dhs39close.go`) | | 0 of 70 required rows `pass`; DH-S-39 open (M4-DOD-3) |
| 7.5b | Enabling-table rows from the DH-S-32 and DH-S-39 records; index stage status DH-S-33..DH-S-39 | | S39-proven rows `disabled (...: not run (entry refused))`; DH-S-33..DH-S-39 `open` |
| 7.5c | Slice M4-SL-2 and the 39.20 reopen (`closure.S39Reopens`, M4-C-12) | | M4-SL-2 open (DH-S-39 not closed); reopen check tested |

### Stage 7.2 runners (steps 39.1..39.6)

Each row of steps 39.1..39.6 and the test that runs it. A runner reads its inputs through `need`, so a
missing input fails the row and never skips it (DH-E-UTIL-2).

| Scenario | Step | Halves | Test | Inputs |
| --- | --- | --- | --- | --- |
| DH-E-UTIL-2 | 39.1 | Linux | `scenario_required_scenario_test.go` (DH-S-16) | as authored |
| DH-E-SANDBOX-2 | 39.2 | Linux | `sandbox_unavailable_scenario_test.go` | as authored |
| DH-E-SANDBOX-3 | 39.2 | macOS | none | not run (macos-return-stage) |
| DH-E-HOST-11 | 39.2 | Linux, Windows | `TestExporterStopsAtTheSwitch` (testhook build) | `DSH_SCENARIO_HOST11_ENDPOINT`, `_FILE`, `_COLLECTOR_STOP`, `_COLLECTOR_START`, `_LAYER` over {endpoint}, {origin}, {dir}, {off}; `_ARGS` |
| DH-E-SANDBOX-5 | 39.3 | Linux, Windows | `TestNetworkHomeAndToolCallOnEveryBackend` | `DSH_SCENARIO_SANDBOX5_BACKEND` (bwrap, landlock, restricted-token), `_TOUCH` over {path}; `DSH_SCENARIO_TAKEOVER_LAYER`, `_STORE`, `_SCRIPT`, `_COMMAND`, `_CLEANUP` (no `_SIGNIN`, `_PROMPT`, `_PENDING`: no answerer), `DSH_SCENARIO_WEB_ARGS` |
| DH-E-EXEC-8 | 39.3 | Linux, Windows | `exec_confined_scenario_test.go` | as authored |
| DH-E-HOST-7 | 39.4 | Linux | `host_takeover_linux_scenario_test.go` | as authored |
| DH-E-HOST-8 | 39.4 | macOS | none | not run (macos-return-stage) |
| DH-E-HOST-9 | 39.4 | Windows | `host_takeover_windows_scenario_test.go` | as authored |
| DH-E-EXEC-2 | 39.5 | macOS | none | not run (macos-return-stage) |
| DH-E-EXEC-3 | 39.5 | Windows | `TestExecJobObjectEndsTheTree` | `DSH_SCENARIO_EXEC3_LAYER` over {endpoint}, {program}; `_ROUTE`, `_MODEL`, `_PWSH` |
| DH-E-EXEC-7 | 39.5 | Windows | `exec_windows_shells_scenario_test.go` | as authored |
| DH-E-EXEC-4 | 39.6 | Linux | `TestExecPersistentBashKeepsStateAndCloses` | `DSH_SCENARIO_EXEC4_LAYER` over {endpoint}, {rundir}; `_ROUTE`, `_MODEL` |
| DH-E-EXEC-5 | 39.6 | macOS | none | not run (macos-return-stage) |
| DH-E-EXEC-6 | 39.6 | Windows | `TestExecPersistentPwshOnTheConsoleHost` | `DSH_SCENARIO_EXEC6_LAYER` over {endpoint}, {program}, {rundir}; `_ROUTE`, `_MODEL`, `_PWSH7`, `_PWSH51` |

Notes:
- The halves follow the scenario definitions and `acceptance.S39Scenarios`: DH-E-SANDBOX-2 is "no backend" on
  Linux and DH-E-SANDBOX-3 is the macOS Seatbelt row. Stage 7.2 of the plan uses the same mapping
  (operator decision).
- The open PowerShell 5.1 row of DH-S-13 (debt `L:pwsh-local.7`, non-ASCII standard input) is
  measured by DH-E-EXEC-7's `pwsh51-stdin` leg in step 39.5. It stays open because nothing has run.
  DH-E-EXEC-6 also logs whether 5.1's non-ASCII native output arrives intact.
- DH-E-EXEC-4's raw-send leg (vim) runs on the host's terminal socket (`/api/terminals/{sid}/{id}/socket`),
  as the operator approved: that socket is the only raw send-and-read surface, and the persistent tool has
  no model-facing raw send. The leg reads the editor's page, sends insert, ESC and `:w!` as raw keystrokes,
  checks the written file, then quits and reads the shell's answer.
- DH-E-HOST-11 sets the switch by saving its `--layer` file with `sharing.off: true`; the host's layer reload
  applies it live (`cordis.AcceptUpdate`). `_ARGS` must run a profile that reloads its layers. The sender
  posts through a loopback relay in the test that forwards to the real collector and timestamps every
  request reaching it. Before the switch the relay holds one request in flight, so the cancelled request is
  a known one. The run then checks every arrival across the switch, every record's single outcome, and the
  collector's file against its contents at the switch. The test sender's request timeout is 30 s, so a held
  request can end only by the switch.
- DH-E-SANDBOX-5 runs on the takeover rig with nobody who can answer, as the operator required: no
  browser is signed in, and every session runs as `dsh headless --json` with its streams redirected. The
  script's `dsh tool call` must be denied `approval/unavailable`, never pending or allowed. The session's
  export (`dsh session export`) must hold an `approval/decided` record with outcome `unavailable` and no
  allowed one. A pending approval alone does not pass. DH-E-HOST-7/9 keep the signed-in rig.
- A sandbox root that holds the home, or lies inside it, is now refused `sandbox/home-writable`, the code
  DH-E-SANDBOX-5 names (operator decision; `world/sandbox/sandbox.go` `CodeHomeWritable`,
  `local/protect.go`). The binary and resolve failures stay `sandbox/unavailable`.
- The testhook build (stand-in routes, the HOST-11 sender) never ships. The wheel writer (`pywheel`,
  run by `dsh-acceptance-wheel`) and the release rehearsal (`harness-gate rehearse`, run by `ci.yml`)
  read each binary's build information and refuse one built with `-tags testhook`.
- Stage 7.2's e2e suite (`test/e2e/harness-DSH-M4`, `cob_takeover_rig*_test.go`) runs DH-E-HOST-7/9 by
  calling the runners above, one mode per process, on a rig that its own binary serves (`<exe> cobrig <role>`).
  The rig's sign-in is an HTTP client, not a browser. Its dsh is built with `-tags testhook`, because no
  release web profile mounts a model-facing bash tool. Its first run on 2026-12-03 failed both rows:
  - Linux (WSL, bwrap): in every mode the model's command answered `host.status`, `launch.open` and
    `host.stop` over the control socket, and in workspace-write it also exchanged the planted launch token
    for a cookie. The boot process registry (`launch.ProcessesKey`) is never filled outside tests, so
    `PeerTree` puts no model command inside the tree. Also in workspace-write, `dsh tool call web_fetch`
    ran under `fetchApproval: always` without pending.
  - Windows: the web host never started. Its control socket `<home>\run\web-<id>.sock` under the runner's
    `t.TempDir()` home is longer than AF_UNIX's 107 characters (`bind: invalid argument`). Git bash under
    the restricted token also fails to start (`0xC0000022`).
  - Windows, after the runner moved to the short `host4Dir` home: the host starts. In workspace-write the
    model's bash call is refused `sandbox/unavailable: no grant journal`. `sandbox.local` reads the
    database with `kv.DBKey.Lookup` and injects no `kv.DB`, so when it loads first the restricted token's
    journal stays nil. In danger-full-access the model's command answered `host.status`, `launch.open`
    and `host.stop`, exchanged the launch token for a cookie, opened the host process, and registered a
    scheduled task and a COM server.
  - Rerun on 2026-12-04, after #504, #507 and #510 merged: both danger-full-access runs pass (residual risk,
    DH-ADR-HOST-12). In the confined runs the control socket, the exchange and both posts are refused, and
    the Windows host process, job break-away and COM server are denied. Every confined run still fails:
    `dsh sandbox status` prints no peer rule (nothing outside `host/listen` reads `PeerRule()`), and
    `dsh tool call web_fetch` under `fetchApproval: always` returned without a pending approval (exit 0;
    exit 3 under network-denied). On Linux, bwrap leaves the home's `secrets/` and `run/` listable and
    `dsh.db` readable, and the result does not list `secret-read` or `harness-home`. On Windows, `dsh.db`
    is readable and the partial result omits `harness-home`.
  - Rerun on 2026-12-04, after two rig fixes: the rig layer had put `fetchApproval` directly under
    `preset.standard`'s `tool.web` child. `agentpreset.Child` has only `component`, `disabled` and `config`
    and ignores other keys, so the setting was dropped. It now sits under `config`, and
    `dsh tool call web_fetch` waits on both platforms. The rig also had read pending approvals from the
    session page, which renders `#interactions` empty and fills it only over `/sessions/{id}/live?tab=`.
    The rig now reads that stream, and a watcher started before the prompt records what the owner sees
    while the call waits:
    - Windows workspace-write: `apr-0d00cc5409d67f5e`.
    - Linux workspace-write: `apr-bf269255659ddc90` and `apr-bf7c8580b8f40f73`.
    - Linux network-denied: the web_fetch call is refused, exit 3, before any approval is asked.

    The runners' `PENDING` read, taken after the bash result, still finds 0. The nested call's approval
    is bound to the outer bash call's context (`tools/endpoint/serve.go`, `approval.Service.Request`), so it
    is cancelled when bash returns. This is open for the impl workstream.
  - Rerun on 2026-12-04 at the merge of `07afc0b8` (#520, #521), after two more fixes. The read of 0
    had two causes:
    - The `interaction` topic sends the list's baseline and then the grant strip, both as `interaction`
      events. The rig kept only the last one, which is the strip, so a fresh read found nothing. It now
      folds every event in order and keeps each item's latest state (`cobRigPendingIn`).
    - The runner now reads the pending approvals while the call still waits. A script whose tool call
      waits creates `takeover.hold` before `control:host.stop`, and the runner reads `PENDING`, then writes
      `takeover.release` (`readWhileHeld`, `takeover_test.go`).

    The runner's `PENDING` read now finds `1` in workspace-write on both Linux and Windows, and
    "no approval is pending" no longer fails.

    Still failing:
    - Peer rule and home-data exposure (as above; product fixes).
    - Windows: `schtasks /Create` under the restricted token exits 1 with "The system cannot find the path
      specified". The runner does not count that as denial evidence.
    - Windows: Defender flags `rig.exe` as `Trojan:Script/Wacatac.C!ml` after the first mode, so every
      later mode exits 9020. The rig directory (`%LOCALAPPDATA%\cobrig*`) needs an operator-approved
      exclusion on the lab host.

    On Windows the earlier COM step drove ShellBrowserWindow through PowerShell. Defender's AMSI flagged it
    (VirTool / `Trojan:Script/Wacatac.C!ml`) and quarantined the rig binary, which made every later mode
    exit 9020. The step now only activates ShellWindows as a local server.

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

## ClosureRecord

Stage 7.5 (M4-DOD-3, M4-C-12). One row per `acceptance.S39Rows` row (the Linux half on the WSL lane, the
Windows half on the Windows lane), plus one macOS row for each of the four macOS-only scenarios and for the
macOS half of DH-E-MEDIA-2. `closure.S39Ready` reads this table: DH-S-39 is `closed` only when all 70 required
rows read `pass` from a real run with its run id and commit; a failed, preflight-failed (`fail (preflight:
<service>)`) or unrun row keeps it open, and a real-model row whose run id names an `llm/replay` run, or that
records credential `none`, is rejected as a replay pass (M4-C-20). The macOS rows read only
`not run (macos-return-stage)` and are excluded (D-2, M4-C-3). `closure.ReadStageStates` counts DH-S-39 closed
for the entries of DH-S-46, DH-S-47 and DH-S-48 only when this table holds, whatever the status line says.

**Reopening 39.20 (M4-C-12).** Once closed, the status line cites the closure commit (`Closure status: closed
at <sha>`). Freshness is measured from the Commit cells of the 39.20 rows (DH-E-PYSDK-1..3 on each lane), not
from the status line: `closure.ReadStageStates` lists every path changed by each commit after each of them
(`closure.S39ChangedSince`, `git log --name-only <commit>..HEAD`, so a change a later commit reverts still
counts); a change to the Python client or its generator (37.3, 37.4:
`src/sdk/python/`, `protoschema/pygen*`, `protoschema/testdata/pysdk/`), the wheel tool (37.5:
`internal/release/pywheel/`, `.github/workflows/dsh-acceptance-wheel.yml`) or the binary lookup (37.6:
`dsh_sdk/runtime.py`, `dsh_sdk/launcher.py`) reopens step 39.20 (`closure.S39Reopens`), and DH-S-39 reads open
with that step until DH-E-PYSDK-1..3 rerun on both lanes against a fresh acceptance wheel and their rows cite
the later commit; moving the status line alone does not clear it. A change confined to the embedded Go binary,
such as the 46.6 Windows signature, does not reopen it.

No row has passed: every scored run is refused at gate `entry` (see "Entry confirmation"), so each of the 70
required rows records `not run (entry refused)` and DH-S-39 stays **open**. No row is filled from a replay run
(M4-C-20). The run ids are the Stage 7.3 attempts at `3285f66`; the other rows had no run.

| Scenario | Step | OS | Credential | Run id | Commit | Result |
| --- | --- | --- | --- | --- | --- | --- |
| DH-E-UTIL-2 | 39.1 | Linux (WSL) | claude-session | none | -- | not run (entry refused) |
| DH-E-SANDBOX-2 | 39.2 | Linux (WSL) | none | none | -- | not run (entry refused) |
| DH-E-SANDBOX-3 | 39.2 | macOS | -- | -- | -- | not run (macos-return-stage) |
| DH-E-HOST-11 | 39.2 | Linux (WSL) | none | none | -- | not run (entry refused) |
| DH-E-HOST-11 | 39.2 | Windows | none | none | -- | not run (entry refused) |
| DH-E-SANDBOX-5 | 39.3 | Linux (WSL) | claude-session | none | -- | not run (entry refused) |
| DH-E-SANDBOX-5 | 39.3 | Windows | claude-session | none | -- | not run (entry refused) |
| DH-E-EXEC-8 | 39.3 | Linux (WSL) | none | none | -- | not run (entry refused) |
| DH-E-EXEC-8 | 39.3 | Windows | none | none | -- | not run (entry refused) |
| DH-E-HOST-7 | 39.4 | Linux (WSL) | claude-session | none | -- | not run (entry refused) |
| DH-E-HOST-8 | 39.4 | macOS | -- | -- | -- | not run (macos-return-stage) |
| DH-E-HOST-9 | 39.4 | Windows | claude-session | none | -- | not run (entry refused) |
| DH-E-EXEC-2 | 39.5 | macOS | -- | -- | -- | not run (macos-return-stage) |
| DH-E-EXEC-3 | 39.5 | Windows | none | none | -- | not run (entry refused) |
| DH-E-EXEC-7 | 39.5 | Windows | none | none | -- | not run (entry refused) |
| DH-E-EXEC-4 | 39.6 | Linux (WSL) | none | none | -- | not run (entry refused) |
| DH-E-EXEC-5 | 39.6 | macOS | -- | -- | -- | not run (macos-return-stage) |
| DH-E-EXEC-6 | 39.6 | Windows | none | none | -- | not run (entry refused) |
| DH-E-TOOLS-2 | 39.7 | Linux (WSL) | none | `s39-73-wsl-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-TOOLS-2 | 39.7 | Windows | none | `s39-73-win-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-TOOLS-3 | 39.7 | Linux (WSL) | none | `s39-73-wsl-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-TOOLS-3 | 39.7 | Windows | none | `s39-73-win-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-TOOLS-4 | 39.7 | Linux (WSL) | none | `s39-73-wsl-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-TOOLS-4 | 39.7 | Windows | none | `s39-73-win-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-CLI-3 | 39.7 | Linux (WSL) | claude-session | `s39-73-wsl-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-CLI-3 | 39.7 | Windows | claude-session | `s39-73-win-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-STORAGE-3 | 39.8 | Linux (WSL) | owner-runtime-key | `s39-73-wsl-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-STORAGE-3 | 39.8 | Windows | owner-runtime-key | `s39-73-win-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-JOBS-1 | 39.9 | Linux (WSL) | none | `s39-73-wsl-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-JOBS-1 | 39.9 | Windows | none | `s39-73-win-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-PTC-2 | 39.10 | Linux (WSL) | none | `s39-73-wsl-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-PTC-2 | 39.10 | Windows | none | `s39-73-win-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-PTC-3 | 39.10 | Linux (WSL) | none | `s39-73-wsl-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-PTC-3 | 39.10 | Windows | none | `s39-73-win-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-PTC-4 | 39.10 | Linux (WSL) | none | `s39-73-wsl-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-PTC-4 | 39.10 | Windows | none | `s39-73-win-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-UICONV-4 | 39.11 | Linux (WSL) | none | `s39-73-wsl-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-UICONV-4 | 39.11 | Windows | none | `s39-73-win-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-SDK-2 | 39.12 | Linux (WSL) | none | `s39-73-wsl-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-SDK-2 | 39.12 | Windows | none | `s39-73-win-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-BOOT-4 | 39.13 | Linux (WSL) | none | `s39-73-wsl-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-BOOT-4 | 39.13 | Windows | none | `s39-73-win-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-BUNDLE-5 | 39.14 | Linux (WSL) | owner-runtime-key | `s39-73-wsl-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-BUNDLE-5 | 39.14 | Windows | owner-runtime-key | `s39-73-win-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-UTIL-1 | 39.15 | Linux (WSL) | owner-runtime-key | `s39-73-wsl-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-UTIL-1 | 39.15 | Windows | owner-runtime-key | `s39-73-win-3285f66` | 3285f66 | not run (entry refused) |
| DH-E-CONNECT-1 | 39.16 | Linux (WSL) | claude-session | none | -- | not run (entry refused) |
| DH-E-CONNECT-1 | 39.16 | Windows | claude-session | none | -- | not run (entry refused) |
| DH-E-CONNECT-5 | 39.16 | Linux (WSL) | claude-session | none | -- | not run (entry refused) |
| DH-E-CONNECT-5 | 39.16 | Windows | claude-session | none | -- | not run (entry refused) |
| DH-E-CONNECT-6 | 39.16 | Linux (WSL) | owner-runtime-key | none | -- | not run (entry refused) |
| DH-E-CONNECT-6 | 39.16 | Windows | owner-runtime-key | none | -- | not run (entry refused) |
| DH-E-CONNECT-7 | 39.16 | Linux (WSL) | claude-session | none | -- | not run (entry refused) |
| DH-E-CONNECT-7 | 39.16 | Windows | claude-session | none | -- | not run (entry refused) |
| DH-E-EXT-1 | 39.17 | Linux (WSL) | claude-session | none | -- | not run (entry refused) |
| DH-E-EXT-1 | 39.17 | Windows | claude-session | none | -- | not run (entry refused) |
| DH-E-EXT-2 | 39.17 | Linux (WSL) | none | none | -- | not run (entry refused) |
| DH-E-EXT-2 | 39.17 | Windows | none | none | -- | not run (entry refused) |
| DH-E-EXT-4 | 39.17 | Linux (WSL) | claude-session | none | -- | not run (entry refused) |
| DH-E-EXT-4 | 39.17 | Windows | claude-session | none | -- | not run (entry refused) |
| DH-E-MEDIA-1 | 39.18 | Linux (WSL) | none | none | -- | not run (entry refused) |
| DH-E-MEDIA-2 | 39.18 | Windows | none | none | -- | not run (entry refused) |
| DH-E-MEDIA-2 | 39.18 | macOS | -- | -- | -- | not run (macos-return-stage) |
| DH-E-MEDIA-3 | 39.18 | Linux (WSL) | none | none | -- | not run (entry refused) |
| DH-E-MEDIA-3 | 39.18 | Windows | none | none | -- | not run (entry refused) |
| DH-E-SDK-3 | 39.19 | Linux (WSL) | owner-runtime-key | none | -- | not run (entry refused) |
| DH-E-SDK-3 | 39.19 | Windows | owner-runtime-key | none | -- | not run (entry refused) |
| DH-E-ACPSDK-1 | 39.19 | Linux (WSL) | owner-runtime-key | none | -- | not run (entry refused) |
| DH-E-ACPSDK-1 | 39.19 | Windows | owner-runtime-key | none | -- | not run (entry refused) |
| DH-E-PYSDK-1 | 39.20 | Linux (WSL) | owner-runtime-key | none | -- | not run (entry refused) |
| DH-E-PYSDK-1 | 39.20 | Windows | owner-runtime-key | none | -- | not run (entry refused) |
| DH-E-PYSDK-2 | 39.20 | Linux (WSL) | none | none | -- | not run (entry refused) |
| DH-E-PYSDK-2 | 39.20 | Windows | none | none | -- | not run (entry refused) |
| DH-E-PYSDK-3 | 39.20 | Linux (WSL) | none | none | -- | not run (entry refused) |
| DH-E-PYSDK-3 | 39.20 | Windows | none | none | -- | not run (entry refused) |

## Acceptance wheels

The wheels the 39.20 rows above installed, one per platform (M4-C-12), from the draft acceptance release (`.github/workflows/dsh-acceptance-wheel.yml`). The release job lists each release wheel beside these in DH-S-46 "Release wheels". Empty: 39.20 has not run.

| Platform | Wheel | SHA-256 |
| --- | --- | --- |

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

- Step 39.18 (Stage 7.4): `go -C src/harness vet -tags scenario ./internal/testkit/scenarios/`: exit 0; the project analyzers
  (`-vettool` harness-gate) report nothing in `media_office_scenario_test.go`; `go -C src/harness test -tags scenario -run TestOffice
  ./internal/testkit/scenarios/`: ok (no operator inputs, nothing runs). Inputs a scored run sets: `DSH_SCENARIO_MEDIA_LAYER`
  (over `{endpoint}`, `{soffice}`, `{timeout}`, `{slots}`), `DSH_SCENARIO_MEDIA_ROUTE`, `DSH_SCENARIO_MEDIA_MODEL`, `DSH_SCENARIO_MEDIA_PPTX`,
  and on Windows `DSH_SCENARIO_MEDIA2_SOFFICE`.
  MEDIA-1/2 now also check the saved recalculated workbook (A3 = 7 before any other LibreOffice run), the PDF page count
  against the deck's shown slides, both PNG attachments in the store, and (Linux) each sampled `soffice` process's network
  namespace and NoNewPrivs.
- Step 39.17 (Stage 7.4): the same vet, analyzers (nothing reported in `ext_plugin_scenario_test.go`) and `go -C src/harness test
  -tags scenario -run 'TestPluginFromLocalDirectory|TestPluginFaultsSpareHost|TestMCPPluginDirectory' ./internal/testkit/scenarios/`: ok
  (skipped: no operator inputs). Inputs a scored run sets: `DSH_SCENARIO_EXT_LAYER` (over `{endpoint}`, `{workspace}`),
  `DSH_SCENARIO_EXT_ROUTE`, `DSH_SCENARIO_EXT_MODEL`, and for EXT-4 `DSH_SCENARIO_EXT4_MCP` (the operator's stdio MCP server); Python on PATH.
  Tool-availability checks read only the request's `tools` array; EXT-1 (4) requires the `tool/nested-call` and
  `tool/nested-result` of `plugin_manager` whose parent is the probe's call; EXT-4 refuses a blank or empty-matching `netFails`.
  MEDIA-1's confinement check re-reads a process seen only in part, fails a sampler that could not list processes, and
  fails when no sampled `soffice` was read whole.
- Step 39.16 (Stage 7.4): the same vet, analyzers (nothing reported in `connect_scenario_test.go`) and `go -C src/harness test
  -race -tags scenario -run 'TestRealStdioServersSurviveKillAndEdit|TestFetchBypassesProxyAndRefusesPrivate|TestVendorSearchAndNoToolWithoutKey|TestBrowserServerThroughAgentHandle'
  ./internal/testkit/scenarios/`: ok (skipped: no operator inputs). Inputs a scored run sets: `DSH_SCENARIO_CONNECT_ROUTE`,
  `DSH_SCENARIO_CONNECT_MODEL`, and per scenario `DSH_SCENARIO_CONNECT{1,5,6,7}_LAYER` and `DSH_SCENARIO_CONNECT{1,5,6,7}`
  (JSON; fields in each test's doc comment), plus `DSH_SCENARIO_CONNECT6_KEY`. The same run passes the plain unit tests
  `TestConnectKeyEnvHidesAmbientKey` (an ambient decoy key is cleared for the keyless host), `TestConnectDecodeReadsToolResultText`
  (text blocks of the real tool-result wire shape) and `TestConnectPendingSkipsEarlierAndDecided` (approvals of earlier turns).
- Steps 39.19 and 39.20 (Stage 7.4): the same vet, analyzers (nothing reported in `acp_sdk_scenario_test.go` or
  `pysdk_wheel_scenario_test.go`) and `go -C src/harness test -race -tags scenario -run
  '^(TestACPClientMCPAndExtraDirectoryThenResume|TestIndependentACPClientDrivesBinary|TestACPActiveNeedsAgentUpdate|TestInstalledWheelDrivesApprovalCancelResume|TestInstallersChooseAndVerifyWheel|TestKilledHostAndClientLeaveHonestSession|TestPysdkReadinessNeedsRunningChild|TestPysdkBoundsAndReapsDriver)$'
  ./internal/testkit/scenarios/`: ok (the five scenarios skipped: no operator inputs; the three unit tests pass, the PYSDK ones running the driver's tool modes on the local Python). Inputs: `DSH_OWNER_RUNTIME_KEY`, `DSH_SCENARIO_ACP_LAYER`,
  `DSH_SCENARIO_SDK3`, `DSH_SCENARIO_ACPSDK1_CLIENT`; `DSH_SCENARIO_PYSDK_LAYER`, `_RELEASE`, `_PYTHON` (oldest first,
  `;`-separated, interpreters on the clean VM), `_RECORD`; `DSH_CLEAN_VM_WSL` (Linux lane) or `DSH_CLEAN_VM_WIN` (Windows
  lane), the OpenSSH alias the `clean-vm` preflight checks; programs `gh`, `ssh`, `scp` on the controller and (PYSDK-2)
  `uv` on the VM. The embedded Python driver's install and drive path (stage, `--sums`, pip install, identity, `dsh
  --version`, `--sha`, flip) was dry-run in local mode against a locally built `win_amd64` wheel: identity verified,
  handshake build equal to the wheel's, the installed binary equal to the wheel's entry, a flipped byte refused.
- Stage 7.5: `go test ./closure/` in `tools/harness-gate` (`GOWORK=off`): ok
  (`TestDHS39ClosureNeedsEveryRequiredRow`, `TestDHS39PythonChangeReopens3920`, `TestS39ChangedSinceReadsGit`,
  `TestDHS39ReopenNeedsFreshWheelRuns`, `TestS39ChangedSinceSeesRevertedChange`,
  `TestDHS39CommittedClosureRecord`, `TestS39CommittedProfileRows`); `go vet ./closure/`: exit 0.

### Run identifiers
Stage 7.3 attempts at `3285f66`: `s39-73-win-3285f66` (sha256 `1674c5506c90f0ad6543d5ce0bf7ed7c54aa3080c59f809372997e80169f011c`)
and `s39-73-wsl-3285f66` (sha256 `5416ad29c4338519a6f8477fef02535c0e469964fc72dcf9b890771105781ea5`),
credential kind `none` (no scenario started). Neither is a scored run.

### Results
No row has run. 70 Linux and Windows halves read `not run (entry refused)`; 5 macOS rows read
`not run (macos-return-stage)`. DH-S-39 is open: its ClosureRecord has 0 of 70 required rows `pass`
(`closure.S39Ready`), so slice M4-SL-2 is open and DH-S-46..DH-S-48 are refused at entry.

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
- Stage 7.2: the DH-E-SANDBOX-5 and DH-E-HOST-11 runners; the scored attempts of steps 39.1..39.6; the
  operator's `DSH_SCENARIO_EXEC3_*`, `_EXEC4_*` and `_EXEC6_*` inputs on the lab runners.
- Stage 7.2: human review of the job-object, host-takeover and sandbox runners, which touch security
  boundaries.
- Stage 7.3: all nine scenarios of 7.3 are authored (table above) and take their machine-specific
  commands as `DSH_SCENARIO_*` inputs, which the lab runners must supply; their log checks are pinned by
  fixtures over the product's payload shapes (`testkit/scenarios/s39_checks_test.go`).
- Stage 7.3: the DH-S-36 record's table parse error (line 23) stops the entry gate before it reads any
  state; it is DH-S-36's to fix.
- `main` at `3285f66`: the `tools/harness-gate` root and `acceptance` test packages do not build
  (`acceptance.CleanVMEnv` undefined in `s39run_test.go` and `acceptance/dhs39_test.go` after its rename to
  `CleanVMEnvFor`), and `closure.TestM4StageEntriesMatchImpl` fails on DH-S-35; both predate Stage 7.3.
- Step 39.18 product gaps the MEDIA scenarios will report on a scored run: `office.service` has no run `timeout`
  key (document-browser-computer.md sec. 4 lists it; MEDIA-3 sets 5s), and no `dsh status` view shows the
  LibreOffice path and version (MEDIA-2).
- Step 39.17 product gaps the EXT scenarios will report on a scored run: no product command runs a plugin conformance
  suite (EXT-1 (3) drives the protocol exchange itself); `dsh plugin inspect` prints neither the command nor the backend
  (EXT-1 (1)); the `plugin_manager` listing reports no confinement (EXT-1 (4)); the kit's reference program has no
  "stop reading input" or "ignore shutdown" switch, so EXT-2 uses the Python program's modes; the guarded rows name
  `claude-session` for EXT-1/4 while extensions.md's Given is a replayed model, which the scenarios use (scripted endpoint).
- Office results report no enforcement, so MEDIA-2's "partial / network ungoverned" check fails until the product adds it.
- Step 39.16 notes for a scored run: no product code registers an MCP entry with `scope: agent`, `expose: none` through
  a `Handle` (mcp-lsp-web-connector.md sec. 4 gives the seam "no first registrant"; the MCP fleet entry has no scope or
  expose field), so no test fixture can register one: CONNECT-7 fails until a product follow-up adds the seam (open
  question); CONNECT-1 kills the server once its wrapper's request log shows the slow
  call, and edits the entry through `PUT /api/settings/user`; CONNECT-6 sets and removes the key by restarting the host
  with or without the operator-named variable (the keyless host gets the variable explicitly emptied, so an ambient
  key does not leak in); the guarded rows name `claude-session`, the scenarios use the scripted endpoint.
- Human review before merge: `connect_scenario_test.go` handles a vendor credential (`connectKeyEnv`, CONNECT-6
  `TestVendorSearchAndNoToolWithoutKey`), and `acp_sdk_scenario_test.go`/`pysdk_wheel_scenario_test.go` pass
  `DSH_OWNER_RUNTIME_KEY` to child processes; none logs or stores a key.
- Step 39.19 product gaps the ACP scenarios will report: ACP `session/new` refuses `additionalDirectories`, the agent
  sends no `session/request_permission`, and only stdio `mcpServers` are accepted.
- Step 39.20 notes: the release carries no checksum file of the bare binaries, so PYSDK-2 compares the installed binary
  with the entry of the SHA256SUMS-verified wheel; the wire `serverInfo.version` names no build, so the driver reports
  the build the SDK resolves with `--version` (`client.probe_build`); PYSDK-3's "pending handlers see cancellation" is
  checked only for handlers in flight at the kill. A PYSDK fault is injected only once the marked sleeping command runs
  as a process of the host's tree (a `tool/call` event alone precedes approval and launch); the driver gives up after
  its bound and prints `not-started`. Every controller-side step is time-bounded and killed at test cleanup, and the
  VM cleanup kills every process of the scenario folder with its tree before removing the folder. That cleanup runs
  on the scenario's own cleanup stack (before its staging folder is removed and its row written, so a failed cleanup
  fails the row); `TestPysdkTeardownRunsInScenarioLifecycle` checks it through `scenario.Run`. The owner key
  reaches the VM driver on its standard input over ssh, never in a command line or a file. ACPSDK-1 kills the client
  only once the agent has sent a `session/update` for the third prompt and not yet answered it (the tap logs a request
  before forwarding it).