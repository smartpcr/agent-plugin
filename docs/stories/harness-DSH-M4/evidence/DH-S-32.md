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
| `service:owner-runtime-key` | `DH-E-LLM-2`, `DH-E-LLM-4`, `DH-E-CONTEXT-4`, `DH-E-UTIL-4` | D-3: `DSH_OWNER_RUNTIME_KEY` read only from the tester's shell; absent fails |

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

## Evidence record (impl.md sec. 7.3)

### Exact tests and commands
- `go test ./acceptance/ ./closure/` in `tools/harness-gate` (`GOWORK=off`): ok.
- `go test -run 'TestM4|Entry' .` in `tools/harness-gate`: ok.
- `go test -run 'TestS32|TestS17|Workflow|ModelKey|Keyless' .` in `tools/harness-gate`: ok.
- `go test -run 'TestS32' .` (route, proxy, chrome, secret-in-record tests): ok.
- `go test -run 'TestS18|Workflow|Lint' .`: ok.
- `go test -race -run 'TestS32|TestS17|TestS18|Workflow|Lint|TestEvidence|TestScenarioGates|TestM4|Entry' .`: ok (incl. https logging-proxy cases).
- `go vet` (default tags and `-tags=replay,scenario,bench`) on `. ./acceptance/ ./closure/`: exit 0.

### Open items
- DH-S-17, DH-S-18 and DH-S-22 are not closed; DH-S-23..DH-S-31 are not admitted as built.
- No lane has run on an evidence commit.
- Stage 5.3: DH-E-SUBAGENT-3's no-browser half runs on a headless `dsh sdk` host whose root has no answerer bound. This follows DH-ADR-SUBAGENT-6: "when nobody answers for the root, the request settles `unavailable` and the call is denied". A web host with its tabs closed keeps its UI answerer bound (`ui/interaction/component.go`), so a request there would wait, not settle. The runner asserts `approval/unavailable`, that the file is absent, a non-empty child report and the root's settlement notice for that run.
- Stage 5.3: the brief's "host kill with children ... `host-exit`" scenario is DH-E-SUBAGENT-2 in `docs/harness/areas/subagent-team.md`, whose ledger stop is `interrupted`; the runners follow the area doc (operator answer `subagent6-label`).
- Stage 5.3: per operator answer `s32-entry-refused`, the runners are authored and the lanes run once DH-S-17/18/22 close and a signed-in route, WSL lane and E5 Chromium are available.
