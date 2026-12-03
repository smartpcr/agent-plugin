# DH-S-32 evidence

Closure status: open

Evidence record of impl.md DH-S-32 for story `harness:DSH-M4` (implementation-plan Stage 5.1, core
acceptance preflight and credentials). DH-S-32 is an acceptance stage: its 17 scenario rows run only after
its entry holds, and no row has run yet.

**Kind.** Acceptance. Entry (M4-C-1, D-1; tech-spec section 3.1): DH-S-23..DH-S-31 built with their
guarded batches (23.14, 30.8) passed, and DH-S-17, DH-S-18 and DH-S-22 **closed**, each cited by the
closure commit of its `ClosureRecord` ("Closure status: closed at <sha>"). A prerequisite that is only
`built` refuses the run before any scenario starts, and so does a closed prerequisite whose record cites
no closure commit (`closure.CitedClosureStages`).

## Entry confirmation

Checked with `harness-gate entry --story harness:DSH-M4 --stage DH-S-32 --scored`
(`closure.CheckStageEntryAt`; the closure commits are listed by `closure.ClosureCitations`).

| Prerequisite | Needed | State on this branch | Closure commit |
| --- | --- | --- | --- |
| DH-S-17 | closed | not closed (`docs/stories/harness-DSH-M2/evidence/DH-S-17.md` reads open) | none |
| DH-S-18 | closed | not closed (`docs/stories/harness-DSH-M2/evidence/DH-S-18.md` reads open) | none |
| DH-S-22 | closed (D-1) | no record (`docs/stories/harness-DSH-M3/evidence/DH-S-22.md`); open through step 22.12 | none |
| DH-S-23..DH-S-31 | built, 23.14 and 30.8 passed | see each stage's record | n/a |

The entry refuses the run: no DH-S-32 scenario may start, and this record stays open.

## Preflights

Run once per service before any scenario (`acceptance.PreflightRows`); a failed preflight records the
row `fail (preflight: <service>)`, never a skip.

| Service | Rows | Check |
| --- | --- | --- |
| `service:linux-wsl` | every `wsl` row | the WSL lane host |
| `service:model-route-claude-code` or `service:model-route-copilot` | `claude-session` / `copilot-session` rows | one tiny completion on the selected route |
| `service:chromium` | 32.6 (`DH-E-UICONV-5`), 32.10 (`DH-E-SUBAGENT-3`) | E5 Chrome for Testing: major >= 150 and one headless start |
| `service:logging-proxy` | `DH-E-UTIL-4` | the logging proxy named by `DSH_TLS_PROXY_URL` answers `CONNECT` |
| `service:system-proxy` | `DH-E-UTIL-4` | Windows only: WinINET (`reg query HKCU\...\Internet Settings`) has `ProxyEnable` 1, no `AutoConfigURL`, the https address of `ProxyServer` equal to the logging proxy (an `http=`-only or empty `https=` list fails: the product sends https direct), `ProxyOverride` bypasses only loopback and `<local>`; no `HTTPS_PROXY`/`HTTP_PROXY`/`ALL_PROXY`/`NO_PROXY` in the environment |
| `service:owner-runtime-key` | `DH-E-LLM-2`, `DH-E-LLM-4`, `DH-E-CONTEXT-4`, `DH-E-UTIL-4` | D-3: `DSH_OWNER_RUNTIME_KEY` read only from the tester's shell, plus its account class `DSH_OWNER_ACCOUNT_CLASS` (one line, never holding the key); absent fails |

The probes are `hostServiceProbe` in `tools/harness-gate/s32run.go`: linux-wsl is Linux with
`WSL_DISTRO_NAME` set or `/proc/version` naming microsoft; the route is one `claude -p` / `copilot -p`
completion that must exit 0 with output; chromium is the `DSH_BROWSER` or `PATH` binary whose
`--version` (or, on Windows, the version directory beside it) has major >= 150 (`browser.MinMajor`,
bound by `TestS32ChromeFloorIsTheBrowserFloor`) and that prints a page from `--headless=new
--dump-dom about:blank` within 10 s; logging-proxy is `DSH_TLS_PROXY_URL` (http/https with a host),
`DSH_EXTRA_CA_CERTS` holding a parsable PEM certificate when set, for `https` a verified TLS
handshake (system roots plus `DSH_EXTRA_CA_CERTS`, never unverified), and an HTTP status line
answering one `CONNECT` within 5 s (errors name host:port only). A failed row does not run, and the run exits
non-zero with the stage open.

`harness-gate acceptance` runs the secret scan (`acceptance.CheckSecrets`) on every run, passed or
failed, over the evidence record and each `--log`. The known values are the set ones of
`DSH_OWNER_RUNTIME_KEY`, the API-key, session-token and call-token variables (`s32SecretEnv`), plus
key-shaped strings; a hit fails the run naming the file, line and kind, never the value (M4-C-4, SP-11).
The verdict (`secrets: passed` or `secrets: FAILED`) is written into the record before its exit line
and sha256, so a leak leaves a checksummed record with a non-zero exit.

`--route` selects the credential and the leg: on `copilot` the index's session rows need
`copilot-session` (backed by the route's tiny completion) and only the `copilot-cli` leg runs
(`DSH_SCENARIO_ROUTES=copilot-cli`); on `claude-code` they need `claude-session` and only the
`claude-code` leg runs (`Config.RequiredLeg`; S17 is unchanged).

## Runner and workflow

`harness-gate acceptance --story harness:DSH-M4 --stage DH-S-32 --lane wsl|win --route claude-code|copilot
[--scenario IDs] [--log FILE]... --evidence FILE|--run ID` runs gates entry, preflight and scenarios,
then the secret scan. The `s32` job of `.github/workflows/harness-scenarios.yml` (dispatch of
DH-S-32 only) has one matrix row per `acceptance.S32Rows` row with its credential column
(`TestS32WorkflowRows`). Session and keyless rows run the runner on the lab runner with
`DSH_REQUIRE_SCENARIOS` set to the row; `owner-runtime-key` rows only record that the owner runs them
interactively (e2e-scenarios.md, D-3).

## Scenarios

| Scenario | Step | Lane | Credential | Result |
| --- | --- | --- | --- | --- |
| Every DH-S-32 row of `test/harness/acceptance-index.yaml` (`acceptance.S32Rows`) | 32.1..32.11 | wsl / win | none, claude-session, copilot-session, owner-runtime-key | not run (entry refused) |

### Stage 5.2 runs (steps 32.1..32.4)

Each ready row's preflight line records its credential kind and account class
(`acceptance.AccountClass`): `owner-runtime-key` rows the owner's `DSH_OWNER_ACCOUNT_CLASS`,
session rows "operator's signed-in Claude Code account" or "... GitHub Copilot account"; never a value.
Build identity is the record's `commit:` line; the run id is the record name
`artifacts/harness/DH-S-32-<run>.txt` with its `sha256:` line.

Runs attempted on commit `cdb0da49505c48f7643594332392738b3160cd34` (clean tree), both refused at
gate `entry` before any preflight or scenario (10 refusals: DH-S-23..DH-S-26, DH-S-29..DH-S-31 not
built; DH-S-17, DH-S-18 not closed; DH-S-22 has no closed `ClosureRecord`, open through step 22.12).
Secret scan: passed on both.

| Run id | Command | Exit | sha256 |
| --- | --- | --- | --- |
| `s52-wsl-cdb0da49` | `acceptance --lane wsl --route claude-code --scenario DH-E-LLM-2,DH-E-LLM-4,DH-E-VIEW-3,DH-E-CONTEXT-1,DH-E-CONTEXT-3,DH-E-CONTEXT-4,DH-E-CONTEXT-5` (from the Windows host; the entry refuses before the lane host is probed) | 1 | `92b52b1bfd019e77ab0974d13758d0545959994aaeac47bda8e2d94034546a1b` |
| `s52-win-cdb0da49` | `acceptance --lane win --route claude-code --scenario DH-E-UTIL-4` | 1 | `e636f3ec94e6e0508a0281cac9ed514e0d33fabee909bd07d788edd158d2e45f` |

| Scenario | Step | Lane | Credential | Account class | Run id | Result |
| --- | --- | --- | --- | --- | --- | --- |
| DH-E-LLM-2 | 32.1 | wsl | owner-runtime-key | not recorded (no preflight ran) | `s52-wsl-cdb0da49` | not run (entry refused) |
| DH-E-LLM-4 | 32.1 | wsl | owner-runtime-key | not recorded (no preflight ran) | `s52-wsl-cdb0da49` | not run (entry refused) |
| DH-E-VIEW-3 | 32.2 | wsl | claude-session | operator's signed-in Claude Code account | `s52-wsl-cdb0da49` | not run (entry refused) |
| DH-E-CONTEXT-1 | 32.3 | wsl | claude-session | operator's signed-in Claude Code account | `s52-wsl-cdb0da49` | not run (entry refused) |
| DH-E-CONTEXT-3 | 32.3 | wsl | claude-session | operator's signed-in Claude Code account | `s52-wsl-cdb0da49` | not run (entry refused) |
| DH-E-CONTEXT-4 | 32.3 | wsl | owner-runtime-key | not recorded (no preflight ran) | `s52-wsl-cdb0da49` | not run (entry refused) |
| DH-E-UTIL-4 (Windows) | 32.3 | win | owner-runtime-key | not recorded (no preflight ran) | `s52-win-cdb0da49` | not run (entry refused) |
| DH-E-UTIL-4 (macOS) | 32.3 | -- | -- | -- | -- | not run (macos-return-stage) |
| DH-E-CONTEXT-5 | 32.4 | wsl | claude-session | operator's signed-in Claude Code account | `s52-wsl-cdb0da49` | not run (entry refused) |

None of these rows is `pass`; each stays open until a scored run after the entry admits DH-S-32. The
records are local artifacts (`artifacts/` is git-ignored); their checksums above bind them.

### Stage 5.3 rows (steps 32.5 to 32.11)

Runners in `src/harness/internal/testkit/scenarios/`. Each new runner runs one leg per route `DSH_SCENARIO_ROUTES` selects (`forEachRoute`), so `--route` picks the leg. No run id is attached: the entry is refused, so no row has run.

| Scenario | Step | Runner | Operator input | Result | Run id |
| --- | --- | --- | --- | --- | --- |
| DH-E-PTC-5 | 32.5 | `workflow_scenario_test.go` (existing) | as authored | not run (entry refused) | none |
| DH-E-UICONV-5 | 32.6 | `uiconv_toolcards_scenario_test.go` (existing) | `DSH_BROWSER` | not run (entry refused) | none |
| DH-E-JOBS-3 | 32.7 | `TestScheduleFiresAfterDowntimeOnce` | `DSH_SCENARIO_JOBS3_LAYER` | not run (entry refused) | none |
| DH-E-JOBS-4 | 32.8 | `TestGoalRunsRoundsAndStops` | `DSH_SCENARIO_JOBS4_LAYER` | not run (entry refused) | none |
| DH-E-SUBAGENT-1 | 32.9 | `TestRealModelDelegatesAndForks` | `DSH_SCENARIO_SUB1_LAYER` | not run (entry refused) | none |
| DH-E-SUBAGENT-2 | 32.9 | `TestStopAndKillLeaveNoChild` (in-process spawn only, M4-I-4) | `DSH_SCENARIO_SUB2_LAYER` | not run (entry refused) | none |
| DH-E-SUBAGENT-6 | 32.9 | `TestTwoAgentsShareATaskBoard` | `DSH_SCENARIO_SUB6_LAYER` | not run (entry refused) | none |
| DH-E-SUBAGENT-3 | 32.10 | `TestChildApprovalReachesABrowser` (`subagent_browser_scenario_test.go`; grant rig) | `DSH_BROWSER`, the DH-E-HUMAN-1 rig inputs, `DSH_SCENARIO_SUB3_LAYER`, `DSH_SCENARIO_SUB3_PROMPT`, `DSH_SCENARIO_SUB3_DIRECT_PROMPT` | not run (entry refused) | none |
| DH-E-PTC-1 | 32.11 | `workflow_scenario_test.go` (existing) | as authored | not run (entry refused) | none |

The pure oracles of the new runners (`boardFaults`, `deliveryFaults`, `reminderField`, `numbered`, `recoveryFaults`, `roundOpen`) are checked by `dhs32_stage53_check_test.go`.

## ClosureRecord

Stage 5.4 (M4-DOD-3, M4-C-20). One row per `acceptance.S32Rows` row on its required OS, plus the macOS
half of DH-E-UTIL-4. `closure.S32Ready` reads this table: DH-S-32 is `closed` only when all 17 required
rows read `pass` from a real run with its run id and commit; a failed, preflight-failed or unrun row
keeps it open, and a real-model row whose run id names an `llm/replay` run, or a real-model row recorded
credential `none`, is rejected as a replay pass (M4-C-20). The keyless DH-E-UICONV-5 row is indexed
`evidence: replay` (a replayed turn in a real browser), so its run may be an `llm/replay` run. `closure.ReadStageStates` counts DH-S-32
closed for the entries of DH-S-39 and DH-S-47 only when this table holds, whatever the status line says.

No row has passed: every scored run is refused at gate `entry` (see "Entry confirmation"), so each
required row records `not run (entry refused)` and DH-S-32 stays **open**. No row is filled from a
replay run (M4-C-20). Run ids are those of "Stage 5.2 runs"; the Stage 5.3 rows had no run.

| Scenario | Step | OS | Credential | Run id | Commit | Result |
| --- | --- | --- | --- | --- | --- | --- |
| DH-E-LLM-2 | 32.1 | Linux (WSL) | owner-runtime-key | `s52-wsl-cdb0da49` | cdb0da49 | not run (entry refused) |
| DH-E-LLM-4 | 32.1 | Linux (WSL) | owner-runtime-key | `s52-wsl-cdb0da49` | cdb0da49 | not run (entry refused) |
| DH-E-VIEW-3 | 32.2 | Linux (WSL) | claude-session | `s52-wsl-cdb0da49` | cdb0da49 | not run (entry refused) |
| DH-E-CONTEXT-1 | 32.3 | Linux (WSL) | claude-session | `s52-wsl-cdb0da49` | cdb0da49 | not run (entry refused) |
| DH-E-CONTEXT-3 | 32.3 | Linux (WSL) | claude-session | `s52-wsl-cdb0da49` | cdb0da49 | not run (entry refused) |
| DH-E-CONTEXT-4 | 32.3 | Linux (WSL) | owner-runtime-key | `s52-wsl-cdb0da49` | cdb0da49 | not run (entry refused) |
| DH-E-UTIL-4 | 32.3 | Windows | owner-runtime-key | `s52-win-cdb0da49` | cdb0da49 | not run (entry refused) |
| DH-E-UTIL-4 | 32.3 | macOS | -- | -- | -- | not run (macos-return-stage) |
| DH-E-CONTEXT-5 | 32.4 | Linux (WSL) | claude-session | `s52-wsl-cdb0da49` | cdb0da49 | not run (entry refused) |
| DH-E-PTC-5 | 32.5 | Linux (WSL) | claude-session | none | -- | not run (entry refused) |
| DH-E-UICONV-5 | 32.6 | Linux (WSL) | none | none | -- | not run (entry refused) |
| DH-E-JOBS-3 | 32.7 | Linux (WSL) | claude-session | none | -- | not run (entry refused) |
| DH-E-JOBS-4 | 32.8 | Linux (WSL) | claude-session | none | -- | not run (entry refused) |
| DH-E-SUBAGENT-1 | 32.9 | Linux (WSL) | claude-session | none | -- | not run (entry refused) |
| DH-E-SUBAGENT-2 | 32.9 | Linux (WSL) | claude-session | none | -- | not run (entry refused) |
| DH-E-SUBAGENT-6 | 32.9 | Linux (WSL) | claude-session | none | -- | not run (entry refused) |
| DH-E-SUBAGENT-3 | 32.10 | Linux (WSL) | claude-session | none | -- | not run (entry refused) |
| DH-E-PTC-1 | 32.11 | Linux (WSL) | claude-session | none | -- | not run (entry refused) |

Closure: **open** (0 of 17 required rows `pass`). Slice M4-SL-1 (DH-S-23..DH-S-32) is not complete
until this table holds and the status line reads `closed at <sha>` (tech-spec "Implementation slices",
D-6).

## Quality lanes (impl.md sec. 7.3)

The lanes ran twice, each time on a clean Stage 5.2 commit (WSL from a native ext4 clone,
`~/src/dhs32-<sha7>`). Both are pre-merge: the PR head is `e1fcda91` plus merge `6837a2e0`, which brings in
#473's code from `origin/main`; no lane has run on that merged head, so these records do not prove it. Records are in `docs/stories/harness-DSH-M1/evidence/runs/`. No lane is
green: the gate stops at a gate whose failures are all in files this stage does not change.

| run id | commit | lane | exit | first failing gate | sha256 |
|--------|--------|------|------|--------------------|--------|
| `win-a49ef61-20261203T1011Z` | `a49ef612` (pre-merge) | `lanes/win.ps1` | 1 | 2/14 vet (`src/harness` only) | `8a99cd5241b538750476d8c8b24e6f21bbceff2534ff9add378a75a85e2b719f` |
| `wsl-a49ef61-20261203T1012Z` | `a49ef612` (pre-merge) | `lanes/wsl.sh` | 1 | 2/14 vet (`src/harness` only) | `b96bdf3fe871a079459c14eb5a86fd192faa473d4ac1e5b8ead40945a5209b3f` |
| `wsl-a49ef61-20261203T1012Z-rehearse` | `a49ef612` (pre-merge) | `lanes/wsl.sh` (rehearse) | 0 | none | `7ebce8562a978e721333bf46ff588962e1d6b05fe9a535a00120ccff08328f8e` |
| `win-75b5fa2-20261203T0956Z` | `75b5fa24` | `lanes/win.ps1` | 1 | 1/14 gofmt | `0a4aa90b472c65fe5d28006adffd897368a0ce2663cbbf124000928b97079fe4` |
| `wsl-75b5fa2-20261203T0956Z` | `75b5fa24` | `lanes/wsl.sh` | 1 | 1/14 gofmt | `2008018a7b7074a040274a1a70f06beb6095e61da5404eda26daa3d76cdbbe13` |
| `wsl-75b5fa2-20261203T0956Z-rehearse` | `75b5fa24` | `lanes/wsl.sh` (rehearse) | 0 | none | `1ce7e086201b1425c8a442de66ccf021b57467b567aa53f2cd10e1a0a2d160ce` |

**`75b5fa24`, gofmt (fixed).** Two inherited files were unformatted:
`src/harness/internal/world/fs/changes/component.go` (#442) and
`src/harness/test/e2e/harness-DSH-M4/connectors_plugins_credentials_and_operations_acp_protocol_reference_and_presets_test.go`
(#453). Commit `a49ef612` formats both with the go1.27.4 `gofmt` and nothing else; gofmt passes there.

**`a49ef612`, vet (external).** In the vet gate, `src/go` and `src/sdk` pass every tag set; all six
`src/harness` runs fail. The Windows record holds 96 unique findings in 42 files, none changed on this
branch (`git diff --name-only cdb0da49 HEAD` shares no path with them):
- 1 compile error: `internal/wire/plugin/proto/session.go:95: unknown field Unknown in struct literal of
  type jsonrpc.Options`. `src/sdk/jsonrpc/conn.go:61` has the field, but `src/harness/go.mod` pins
  `src/sdk v0.0.0-20261127083844-3527b3c66344`, which predates it, and a `GOWORK=off` gate resolves the pin.
  Introduced by #464 / #472 (plugin stages); `origin/main` has the same pin.
- 95 analyzer findings from the project's own analyzers: QG-4 `time.Sleep` in tests (41), QG-5 goroutine or
  listener without `t.Cleanup` (41), DH-D-EXEC-4 `subprocess.Spec` without `Launch` (6, `world/ssh/helper`),
  DH-ADR-TOOLCHAIN-8 `Root`/unchecked type assertion (4), DH-D-UTIL-8 (3), in `connect/mcp`,
  `delegate/{workflow,schedule,subagent,goal}`, `context/compact`, `boot` and others.

Repairing these is work for the stages that own those packages (about 42 files across a dozen
packages, past this stage's step boundary); this stage leaves them unchanged. The
`tools/harness-gate` changes of this stage pass their own package checks (below). The lanes become
evidence of record once those owners land their fixes and the lanes are rerun on the merged commit.

## Evidence record (impl.md sec. 7.3)

### Exact tests and commands
- `go test ./acceptance/ ./closure/` in `tools/harness-gate` (`GOWORK=off`): ok.
- Stage 5.2: `go test ./acceptance/` (`TestS32OwnerAccountClass`), `go test -race -run TestS32 .`
  (`TestS32SystemProxyPreflight`, `TestS32Util4RecordsTheMacOSHalf`), and
  `go test -tags e2e ./test/e2e/harness-DSH-M4/ -run TestE2E_core_acceptance_on_linux_core_acceptance_preflight_and_credentials`: ok.
- `go test -run 'TestM4|Entry' .` in `tools/harness-gate`: ok.
- `go test -run 'TestS32|TestS17|Workflow|ModelKey|Keyless' .` in `tools/harness-gate`: ok.
- `go test -run 'TestS32' .` (route, proxy, chrome, secret-in-record tests): ok.
- `go test -run 'TestS18|Workflow|Lint' .`: ok.
- `go test -race -run 'TestS32|TestS17|TestS18|Workflow|Lint|TestEvidence|TestScenarioGates|TestM4|Entry' .`: ok (incl. https logging-proxy cases).
- `go vet` (default tags and `-tags=replay,scenario,bench`) on `. ./acceptance/ ./closure/`: exit 0.

### Open items
- DH-S-17, DH-S-18 and DH-S-22 are not closed; DH-S-23..DH-S-31 are not admitted as built.
- No lane is green. On the last pre-merge commit `a49ef612` both lanes fail at gate 2/14 vet on 96 inherited
  `src/harness` findings (stale `src/sdk` pin plus analyzer findings; see "Quality lanes"); this
  waits on the owning stages, and the lanes are rerun after their fixes merge. No lane has run on
  the merged PR head (`e1fcda91` + merge `6837a2e0`).
- Steps 32.1..32.4 have no `pass`: they need the entry admitted, the owner's key and account class in
  the tester's shell (LLM-2, LLM-4, CONTEXT-4, UTIL-4), the signed-in route on the WSL lane, and a
  Windows host whose WinINET proxy is the logging proxy (this host reads `ProxyEnable` 0x0).
- Stage 5.3: DH-E-SUBAGENT-3's no-browser half runs on a headless `dsh sdk` host whose root has no answerer bound. This follows DH-ADR-SUBAGENT-6: "when nobody answers for the root, the request settles `unavailable` and the call is denied". A web host with its tabs closed keeps its UI answerer bound (`ui/interaction/component.go`), so a request there would wait, not settle. The runner asserts `approval/unavailable`, that the file is absent, a non-empty child report and the root's settlement notice for that run.
- Stage 5.3: the brief's "host kill with children ... `host-exit`" scenario is DH-E-SUBAGENT-2 in `docs/harness/areas/subagent-team.md`, whose ledger stop is `interrupted`; the runners follow the area doc (operator answer `subagent6-label`).
- Stage 5.3: per operator answer `s32-entry-refused`, the runners are authored and the lanes run once DH-S-17/18/22 close and a signed-in route, WSL lane and E5 Chromium are available.
