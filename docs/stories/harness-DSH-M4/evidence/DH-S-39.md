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
| 7.4 (39.18) | `DH-E-MEDIA-1`, `-2`, `-3` authored (`src/harness/internal/testkit/scenarios/media_office_scenario_test.go`) | | compiles under `-tags scenario`; indexed once under DH-S-39; not run (entry refused) |
| 7.4 (39.17) | `DH-E-EXT-1`, `-2`, `-4` authored (`src/harness/internal/testkit/scenarios/ext_plugin_scenario_test.go`; the plugin is a Python program the test writes) | | compiles under `-tags scenario`; indexed once under DH-S-39; not run (entry refused) |
| 7.4 (39.16) | `DH-E-CONNECT-1`, `-5`, `-6`, `-7` authored (`src/harness/internal/testkit/scenarios/connect_scenario_test.go`; servers, pages, vendor key and TLS proxy are operator inputs) | | compiles under `-tags scenario`; indexed once under DH-S-39; not run (entry refused) |
| 7.4 (39.19) | `DH-E-SDK-3`, `DH-E-ACPSDK-1` authored (`src/harness/internal/testkit/scenarios/acp_sdk_scenario_test.go`; the E7 ACP client is an operator input, the test binary taps its stdio) | | compiles under `-tags scenario`; indexed once under DH-S-39; not run (entry refused) |
| 7.4 (39.20) | `DH-E-PYSDK-1`, `-2`, `-3` and the acceptance-wheel workflow authored (`src/harness/internal/testkit/scenarios/pysdk_wheel_scenario_test.go`: `gh release download` and SHA256SUMS check on the controller, scp to the lane's E7 clean VM, the SHA-256 re-checked there, user-style pip/uv install and every driver run there over ssh, each wheel's file name and SHA-256 appended to `DSH_SCENARIO_PYSDK_RECORD`) | | compiles under `-tags scenario`; indexed once under DH-S-39; not run (entry refused) |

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
| DH-E-TOOLS-2 | Linux (WSL) | acceptance | required | E1, E2, E3; none | | not run (entry refused) | |
| DH-E-TOOLS-2 | Windows | acceptance | required | E1, E2, E3; none | | not run (entry refused) | |
| DH-E-TOOLS-3 | Linux (WSL) | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-TOOLS-3 | Windows | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-TOOLS-4 | Linux (WSL) | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-TOOLS-4 | Windows | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-CLI-3 | Linux (WSL) | acceptance | required | E1, E2; claude-session | | not run (entry refused) | |
| DH-E-CLI-3 | Windows | acceptance | required | E1, E2; claude-session | | not run (entry refused) | |
| DH-E-STORAGE-3 | Linux (WSL) | acceptance | required | E1, E2; owner-runtime-key | | not run (entry refused) | |
| DH-E-STORAGE-3 | Windows | acceptance | required | E1, E2; owner-runtime-key | | not run (entry refused) | |
| DH-E-JOBS-1 | Linux (WSL) | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-JOBS-1 | Windows | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-PTC-2 | Linux (WSL) | acceptance | required | E1, E2, E3; none | | not run (entry refused) | |
| DH-E-PTC-2 | Windows | acceptance | required | E1, E2, E3; none | | not run (entry refused) | |
| DH-E-PTC-3 | Linux (WSL) | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-PTC-3 | Windows | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-PTC-4 | Linux (WSL) | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-PTC-4 | Windows | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-UICONV-4 | Linux (WSL) | acceptance | required | E1, E2, E5; none | | not run (entry refused) | |
| DH-E-UICONV-4 | Windows | acceptance | required | E1, E2, E5; none | | not run (entry refused) | |
| DH-E-SDK-2 | Linux (WSL) | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-SDK-2 | Windows | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-BOOT-4 | Linux (WSL) | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-BOOT-4 | Windows | acceptance | required | E1, E2; none | | not run (entry refused) | |
| DH-E-BUNDLE-5 | Linux (WSL) | acceptance | required | E6; owner-runtime-key | | not run (entry refused) | |
| DH-E-BUNDLE-5 | Windows | acceptance | required | E6; owner-runtime-key | | not run (entry refused) | |
| DH-E-UTIL-1 | Linux (WSL) | acceptance | required | E6; owner-runtime-key | | not run (entry refused) | |
| DH-E-UTIL-1 | Windows | acceptance | required | E6; owner-runtime-key | | not run (entry refused) | |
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

### Run identifiers
None: the entry refuses every scored run.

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