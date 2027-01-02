# DH-S-50 evidence

Closure status: open

Run kind: rehearsal

Evidence record of [impl.md DH-S-50](../../../harness/impl.md#dh-s-50), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2. No step is closed. The step 50.9 rows are rehearsals of batches 50.9 and 50.9u (implementation-plan Stage 3.8); a `pending` row has no runner record. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 50.1 | DH-D-HOST-6 | 8adfb6f46a39f83fd81c0d307372c44d0b755719 |  |
| 50.2 | DH-D-UICORE-9 | 8adfb6f46a39f83fd81c0d307372c44d0b755719 |  |
| 50.3 | DH-D-VIEW-9 | 2ac717850c7d59fe8b7ef5aa1ea6bbfb14e83725 |  |
| 50.4 | DH-D-STORE-9 | 5a1e674bfce755064cf7e1ff90b2f32c1b064215 |  |
| 50.5 | DH-D-STORE-10 | 4894a60bd1a5cd20e4407c1c02c723b12884418a |  |
| 50.6 | DH-D-HOST-9 | 2d87bf85805f2364a68036ab386ec674460373b1 | Stage 3.5: `internal/host/openpath`, `internal/host/routes/openin`; commit filled at merge |
| 50.7 | DH-D-CLI-8, DH-D-WEBAPP-10 | 9e943710e462739281055c6a18c7656d78b0c138 |  |
| 50.8 | DH-D-HUMAN-10, DH-D-UISIDE-9 | 2d87bf85805f2364a68036ab386ec674460373b1 | UISIDE-9 in Stage 3.5: `internal/ui/openin`, `ui/nav`, `ui/side`, `ui/preview`. ~~H-20~~ ("Open in") struck; commit filled at merge |
| 50.9 | DH-D-WEBAPP-5, DH-D-WEBAPP-1 |  |  |

## Scenarios

A `later` row is authored by this stage and runs at its DH-S-58 step; its result is recorded in [DH-S-58.md](DH-S-58.md).

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class | Lane | Run kind | Record |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-STORE-3 | 50.9 | Linux (WSL) | guarded | scratch homes, capturing proxy and second device | a3ddb64 | dropped (environment unavailable: upstream-sessions) | [preflight record](runs/DH-S-50-guarded-50.9-wsl-a3ddb64.txt#preflight) |  | none | wsl | rehearsal | docs/stories/harness-DSH-M5/evidence/runs/DH-S-50-guarded-50.9-wsl-a3ddb64.txt |
| DH-E-STORE-4 | 50.9 | Linux (WSL) | guarded | scratch homes, capturing proxy and second device | a3ddb64 | open (credential policy) | docs/stories/harness-DSH-M5/evidence/runs/DH-S-50-guarded-50.9-wsl-a3ddb64.txt |  | none | wsl | rehearsal | docs/stories/harness-DSH-M5/evidence/runs/DH-S-50-guarded-50.9-wsl-a3ddb64.txt |
| DH-E-VIEW-4 | 50.9 | Linux (WSL) | guarded | scratch homes, capturing proxy and second device | a3ddb64 | dropped (environment unavailable: vendor-upload-endpoint) | [preflight record](runs/DH-S-50-guarded-50.9-wsl-a3ddb64.txt#preflight) |  | none | wsl | rehearsal | docs/stories/harness-DSH-M5/evidence/runs/DH-S-50-guarded-50.9-wsl-a3ddb64.txt |
| DH-E-ELECTRONUPDATER-2 | 50.9 | Linux (WSL) | guarded | scratch home and private test-key feed of N and N+1 | a3ddb64 | passed | docs/stories/harness-DSH-M5/evidence/runs/DH-S-50-guarded-50.9u-wsl-a3ddb64.txt | N 0.5.0, N+1 0.5.1, linux/amd64 | no account | wsl | rehearsal | docs/stories/harness-DSH-M5/evidence/runs/DH-S-50-guarded-50.9u-wsl-a3ddb64.txt |
| DH-E-ELECTRONUPDATER-2 | 50.9 | Windows | guarded | scratch home and private test-key feed of N and N+1 | 68315be | passed | docs/stories/harness-DSH-M5/evidence/runs/DH-S-50-guarded-50.9u-windows-68315be.txt | N 0.5.0, N+1 0.5.1, windows/amd64 | none (keyless) | windows | rehearsal | docs/stories/harness-DSH-M5/evidence/runs/DH-S-50-guarded-50.9u-windows-68315be.txt |
| DH-E-ELECTRONUPDATER-2 | 50.9 | macOS | guarded |  |  | not run (macos-return-stage) | docs/stories/harness-DSH-M5/evidence/runs/DH-S-50-guarded-50.9u-wsl-a3ddb64.txt |  | none | macos | rehearsal | docs/stories/harness-DSH-M5/evidence/runs/DH-S-50-guarded-50.9u-wsl-a3ddb64.txt |
| DH-E-WEBAPP-3 | 50.9 | Linux (WSL) | guarded | scratch homes, capturing proxy and second device | a3ddb64 | dropped (environment unavailable: second-machine-browser) | [preflight record](runs/DH-S-50-guarded-50.9-wsl-a3ddb64.txt#preflight) |  | none | wsl | rehearsal | docs/stories/harness-DSH-M5/evidence/runs/DH-S-50-guarded-50.9-wsl-a3ddb64.txt |
| DH-E-HOST-3 | 58.2 | -- | later |  |  | pending |  |  |  |  |  |  |
| DH-E-UISET-2 | 58.2 | -- | later |  |  | pending |  |  |  |  |  |  |
| DH-E-HUMAN-5 | 58.2 | -- | later |  |  | pending |  |  |  |  |  |  |
| DH-E-ELECTRONUPDATER-1 | 58.2 | -- | later |  |  | pending |  |  |  |  |  |  |
| DH-E-HOST-5 | 58.3 | -- | later |  |  | pending |  |  |  |  |  |  |
| DH-E-UISIDE-4 | 58.3 | -- | later |  |  | pending |  |  |  |  |  |  |
| DH-E-UICHAT-6 | 58.3 | -- | later |  |  | pending |  |  |  |  |  |  |
| DH-E-HOST-10 | 58.18 | -- | later |  |  | pending |  |  |  |  |  |  |
| DH-E-HOST-12 | 58.18 | -- | later |  |  | pending |  |  |  |  |  |  |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 50.3 | Sender off, session menu "Upload" entry point. Built `dsh` (`go build ./cmd/dsh`, windows/amd64). Started `dsh web --port 0 --no-open` on a fresh private home whose user layer inserts `host.otlplog` and `session.upload` and points the `session-upload` kind at a local listener that counts every request (`http://127.0.0.1:18931/session-upload`). The kind was left off (boot audit: `session-upload=off`). Signed in with the launch link, created a workspace and a session, opened the session page, loaded the upload preview (`GET /sessions/{sid}/panel/upload`) and confirmed it (`POST /sessions/{sid}/panel/upload` with the preview's through, fingerprint, digest and destination). | The page shows the lazy upload link `a#sp-upload.sp-upload-open`. The preview shows `data-count=1`, the identity row and the cancel link. The confirmation answers `409 sharing/disabled`. The listener recorded 0 requests: nothing left the machine. Checked at: 940ced23 plus the iteration-7 worktree (`dsh version`: 940ced23…-modified) | Forge Engineer agent (Copilot), Stage 3.2 iteration 7 | 82360d4117832f93bea0905c04a1178ff05c46ac | manual |
| 50.8 | Sender off, feedback "attach session" entry point, on the same host and home. Opened the feedback form in `#header` (`#feedback-open`, `#feedback-text`, `#feedback-attach`, `#feedback-submit`). Submitted a remark with "attach session" (`POST /sessions/{sid}/feedback/report`, `attach=on`), exported (`GET …/feedback/export`) and confirmed the drawn preview (`POST …/feedback/upload`). | The report answers `#feedback-result[data-sent=false]` with the upload preview, whose form posts to `…/feedback/upload`. The export is the redacted records, one canonical line each (2 lines). The confirmation answers `409 sharing/disabled`. The listener recorded 0 requests: nothing left the machine. Control run with the kind turned on (`enabled: true`; audit `session-upload=on`): the panel confirmation answered 204 and the listener got one `POST /session-upload` (603 bytes). The feedback confirmation that immediately followed answered `409 upload/busy`, because that session's upload was still running. Checked at: 940ced23 plus the iteration-7 worktree | Forge Engineer agent (Copilot), Stage 3.2 iteration 7 | 82360d4117832f93bea0905c04a1178ff05c46ac | manual |
| 50.6 | "Open in" (steps 50.6 and 50.8), owner at the machine. The shared browser lane (`internal/testkit/web`) built `dsh` (windows/amd64), started it on a private home with a scripted provider, and drove installed Google Chrome, headless. The user layer added one application to `host.openpath`: a small Go program that writes its arguments and environment to a file. The host was started with a canary `ANTHROPIC_API_KEY`. One turn was run, the work directory was added as a workspace, then `POST /workspaces/{wid}/open-in/{app}` was sent from the page for the root, for `nested dir`, for the folder above the workspace, and for an unknown application. | `GET /open-in` listed Visual Studio Code, Windows Terminal, File Explorer and the added application, and the session panel drew them. Root and `nested dir` answered 200 "opened on the machine that runs dsh"; the program received exactly one argument each time, the resolved directory, with the space intact. Its environment held 17 names, all from the fixed list, and not the canary. The folder above answered 422, the unknown application 404. In an earlier run a program that exits with a non-zero code answered 503 "did not start". Not checked: opening a visible desktop application (Visual Studio Code, Terminal and Explorer were listed, not started), a second machine, macOS, Linux. Checked at: 39befff9 plus the iteration-2 worktree | Forge Engineer agent (Copilot), Stage 3.5 iteration 2 | 19c7a710d0ea00e48fcfdc8b474a8ac7dc073b36 | manual |
| 50.7 | `dsh update --yes` replaces the program while a host runs from it; the running host keeps its version until restarted | windows/amd64, 2026-12-08. Two `-tags dsh_testupdatekey` builds of `./cmd/dsh`: 0.50.7 (sha256 5D3A7E52…) and 0.50.8 (DD7F0891…). A loopback feed was signed with the testdata key and served 0.50.8. A copy of 0.50.7 ran `--home <tmp> web --port 0 --no-open` (pid 44348, `status --json` live). `DSH_UPDATE_FEED_URL=<feed> dsh update --yes` exited 0 and printed "updated … from 0.50.7 to 0.50.8 … A running host keeps 0.50.7 until it is restarted". The feed saw `update.json`, `update.json.sig`, `SHA256SUMS`, `SHA256SUMS.sig` and the archive, in that order. Afterwards `dsh.exe` hashed DD7F0891… and `--version` printed 0.50.8. `dsh.exe.previous` hashed 5D3A7E52…; deleting it was refused (access denied) because pid 44348 was still live with the same `startedAt`, running the 0.50.7 image. After the host was stopped and restarted, the new pid 54268 was live and ran `dsh.exe` (0.50.8): deleting `dsh.exe` was refused and deleting `.previous` succeeded. This run predates the Windows signer requirement: at later commits two unsigned builds are refused with `update/signature`, so a re-run on Windows needs Authenticode-signed builds (open signing-fixture gap). | Forge engineer agent (Bao Er) | fed0beb7 | manual |
| 50.7 | Repeat on Linux (WSL): `dsh update --yes` replaces the program while a host runs from it; the running host keeps its version until restarted | linux/amd64 (WSL2, kernel 6.18.58.1-microsoft-standard-WSL2), 2026-12-09. The product code is that of 0328a3d9: `src/harness` was unchanged from that commit at the time of the run. Two `-tags dsh_testupdatekey -buildvcs=false` builds of `./cmd/dsh`: 0.50.7 (sha256 45cbdde6…) and 0.50.8 (5ed2a955…), unsigned (P-5: no platform signature off macOS and Windows). A loopback feed built with `updatefeed.Build` (signed with the testdata key) served 0.50.8. A copy of 0.50.7 at `bin/dsh` ran `--home <tmp> web --port 0 --no-open` on a pty (`script`), pid 399840. Its launch link was exchanged (303), and `/about` showed release 0.50.7 with no restart row. `DSH_UPDATE_FEED_URL=<feed> bin/dsh update --yes` exited 0, printing "updated … from 0.50.7 to 0.50.8; the old program is at …/dsh.previous. A running host keeps 0.50.7 until it is restarted." The feed saw `update.json`, `update.json.sig`, `SHA256SUMS`, `SHA256SUMS.sig` and `dsh_0.50.8_linux_amd64.tar.gz`, in that order. Afterwards `bin/dsh` hashed 5ed2a955… and `--version` printed 0.50.8, while `bin/dsh.previous` hashed 45cbdde6…. Pid 399840 was still live: `/proc/399840/exe` named `bin/dsh.previous` and hashed 45cbdde6…, and `/about` still showed 0.50.7, now with the `update-restart` (RestartPending) row. After SIGTERM the host ended. Restarted on the same home as pid 400379, it ran `bin/dsh` (`/proc/400379/exe` hashed 5ed2a955…), and `/about` showed 0.50.8 with no restart row. | Forge engineer agent (Bao Er) | 0328a3d9 | manual |
| 50.7 | Signed repeat on Windows on the merged code (P-252): `dsh update --yes` replaces the program while a host runs from it; the running host keeps its version until restarted | windows/amd64, GitHub-hosted `windows-latest`, 2026-12-29 (UTC). Run 52468683327 of `harness-testsign.yml` (job `testsign`, attempt 1), dispatched on c38824892d50da4a72dad203f9e3a7bf4b72d494; its steps `Run actions/checkout@v4` and `Signed swap (win.ps1 -TestSign)` both ended `success`. Its record `runs/testsign-win-c388248-20261229T0659Z.txt` (artifact 18122004395) shows that commit, `tree: clean`, `--- PASS: TestWindowsSignedSwapKeepsTheHostImage (24.94s)` and `exit: 0`. The test built 0.50.7 and 0.50.8 of `dsh` with `-tags dsh_testupdatekey`, signed copies of both with `testkit/authsign` under the job's P-27 test certificate and verified them (one subject), started a host from a copy of signed 0.50.7, and ran `dsh update --yes` from that copy against a loopback feed serving 0.50.8. The update exited 0. Build ids the host reported: before the update 0.50.7 (restart pending false, program sha256 5ac79ecb…); after the update still 0.50.7 (restart pending true, program sha256 ea0014e0…, equal to signed 0.50.8); after the restart 0.50.8 (restart pending false). The `.previous` file beside the program was the signed 0.50.7. This is the Authenticode-signed Windows re-run that the note in the fed0beb7 row asks for. | Forge engineer agent (Yao Gan) | c3882489 | manual |
| 50.7 | Repeat on Linux (WSL) on the merged code (P-252): `dsh update --yes` replaces the program while a host runs from it; the running host keeps its version until restarted | linux/amd64 (WSL2, kernel 6.18.64.2-microsoft-standard-WSL2), 2026-12-29 (UTC). Source: `git archive` of c38824892d50da4a72dad203f9e3a7bf4b72d494. Two `-tags dsh_testupdatekey -buildvcs=false` builds of `./cmd/dsh`: 0.50.7 (sha256 08a14057…) and 0.50.8 (45c9e59d…), unsigned (P-5: no platform signature off macOS and Windows). A loopback feed built with `updatefeed.Build` (signed with the testdata key) served 0.50.8 on `stable`. A copy of 0.50.7 at `bin/dsh` ran `--home <tmp> web --port 0 --no-open` on a pty (`script`), pid 2687365. Its launch link was exchanged (303), and `/about` showed release 0.50.7 with no restart row. `DSH_UPDATE_FEED_URL=<feed> bin/dsh --home <tmp> update --yes` exited 0, printing "updated … from 0.50.7 to 0.50.8; the old program is at …/dsh.previous. A running host keeps 0.50.7 until it is restarted." The feed saw `update.json`, `update.json.sig`, `SHA256SUMS`, `SHA256SUMS.sig` and `dsh_0.50.8_linux_amd64.tar.gz`, in that order. Afterwards `bin/dsh` hashed 45c9e59d… and `--version` printed 0.50.8, while `bin/dsh.previous` hashed 08a14057…. Pid 2687365 was still live: `/proc/2687365/exe` named `bin/dsh.previous` and hashed 08a14057…, and `/about` still showed 0.50.7, now with the `update-restart` (RestartPending) row. After SIGTERM the host ended. Restarted on the same home as pid 2687477, it ran `bin/dsh` (`/proc/2687477/exe` hashed 45c9e59d…), and `/about` showed 0.50.8 with no restart row. | Forge engineer agent (Yao Gan) | c3882489 | manual |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## Evidence record (impl.md sec. 7.3)

### Exact tests and commands

Gate test timing of `tools/harness-gate` (implementation-plan Stage 3.9; P-41 (3), (6), (7); P-52).

P-41 (6) check, on this stage's branch from `main` at `0ae247097a05a344853cc3a89de9717be9196940`:

- `git merge-base --is-ancestor b5ac8439 HEAD` exits 0: Stage 1.4's squash commit
  `b5ac84396f3245633546cd3ba1b2888e7f41f247` ("[impl] Main Catalogue and Persisted Notes Repair (#680)") is an ancestor.
- P-41 (1) is present: `tools/harness-gate/gates.go` declares `SelfGateEnv = "DSH_GATE_SELF"`, and the `self` gate's
  `go test` runs with `c.env(SelfGateEnv+"=1")`.
- P-41 (2) is present: `tools/harness-gate/selfgate_test.go` declares `requireSelfGate(t *testing.T)`, which calls
  `t.Skipf` naming `DSH_GATE_SELF` unless that variable is `1`.
- This stage edits neither. The `selfTimeout` Stage 1.4 left is `110 * time.Minute`, from T = 4108.394 s at `e1da8767`.

Measurement commands. Each run under "Results" used the shared Windows lane machine, a fresh clean `git worktree` of
the commit it names, the lane lock (`harness-gate lanerun --lock C:\ProgramData\dsh-lanes\lanes.lock`) and
`GOTOOLCHAIN=go1.27.5` (the floor of `src/harness/go.mod`, as `win.ps1` selects it):

1. P-41 (3) listing, `DSH_GATE_SELF` unset:
   `GOWORK=off go -C tools/harness-gate test -count=1 -json -timeout 120m -skip '^TestRepositoryPassesEveryGate$' .`
2. Forge's per-iteration command (P-52), `DSH_GATE_SELF` unset:
   `GOWORK=off go -C tools/harness-gate test -count=1 -timeout 30m -p=8 -skip '^(TestBudget|TestStageFailureBeforeReadyReprobesOnce$|TestRepositoryPassesEveryGate$)' ./...`
3. P-41 (7) self-gate time T:
   `DSH_GATE_SELF=1 GOWORK=off go -C tools/harness-gate test -tags= -count=1 -timeout 120m -skip '^TestRepositoryPassesEveryGate$' ./...`
4. Guarded-test contract, run as two commands, where `<guarded>` is the anchored alternation
   `^(<name>|<name>|...)$` of the guarded tests below:
   - 4a, `DSH_GATE_SELF` unset (each test must report `--- SKIP` naming `DSH_GATE_SELF`):
     `GOWORK=off go -C tools/harness-gate test -count=1 -v -timeout <t> -run '<guarded>' .`
   - 4b, `DSH_GATE_SELF=1` (each must report `--- PASS`, none `--- SKIP`, no `panic: test timed out`, and the `ok`
     line at most `selfTimeout` in seconds):
     `DSH_GATE_SELF=1 GOWORK=off go -C tools/harness-gate test -count=1 -v -timeout <t> -run '<guarded>' .`

   `<t>` is at least the `selfTimeout` in `tools/harness-gate/gates.go` on the commit run (P-63). Without it, `go test`
   uses its 600 s default. That is too short for 4b: run C's 15 Stage 1.4 guarded tests alone took 830.86 s.
   Before P-63 the runners did not pass `<t>` to both commands. Every earlier 4b run (`s39-0ae2470-guarded.ps1`,
   `s39-b5d95a4-remeasure.ps1`, `s39-976c73e-final.ps1`) used `-timeout 120m`, which meets P-63 while `selfTimeout`
   is at most 120 minutes. Every earlier 4a run used no `-timeout` at all, so it ran under the 600 s default. Those 4a
   runs are observations only: each finished in under a second, all 18 tests skipped, and none of them meets P-63.
   The runs on the scenario commit X (P-65) pass `-timeout <selfTimeout>` read from `gates.go` (`110m`) to both 4a and
   4b (`s39-411e4cf-scen-runner.ps1`). The flag changes only the package deadline, not any test or assertion.

Tests that call `requireSelfGate(t)` as their first line at `0ae24709`, all guarded by Stage 1.4 (P-41 (3)); found by
listing the call sites in the root package's `_test.go` files. `TestRequireSelfGateSkipsOutsideTheSelfGate`
(`selfgate_test.go`) calls it only inside its subtests to test the helper, so it is not a guarded test.

| Test | File | Guarded by |
| --- | --- | --- |
| `TestSeededViolationFailsNamedGate` | `gates_test.go` | Stage 1.4 |
| `TestCoverageMergesChildProcesses` | `gates_test.go` | Stage 1.4 |
| `TestNoExemptionFileIsHonoured` | `gates_test.go` | Stage 1.4 |
| `TestLayerTaggedTestsAreExcludedFromDefaultGate` | `gates_test.go` | Stage 1.4 |
| `TestCrossCompileBuildsSixTargets` | `gates_test.go` | Stage 1.4 |
| `TestCrossCompileRejectsAHiddenCgoDependency` | `gates_test.go` | Stage 1.4 |
| `TestModulesGatePassesOnRepository` | `modules_gate_test.go` | Stage 1.4 |
| `TestModulesGateNamesRM4` | `modules_gate_test.go` | Stage 1.4 |
| `TestRehearseSnapshotSixArchives` | `rehearse_test.go` | Stage 1.4 |
| `TestS48RunnerAdmitsItsOwnStageRequirement` | `s48run_test.go` | Stage 1.4 |
| `TestScenarioGatesRunThePlan` | `scenariorun_test.go` | Stage 1.4 |
| `TestScenarioGatesS17OrderAndRecordedLeg` | `scenariorun_test.go` | Stage 1.4 |
| `TestVariantRunS18Handoff` | `scenariorun_test.go` | Stage 1.4 |
| `TestTraceGateRunsTraceTests` | `tracetests_test.go` | Stage 1.4 |
| `TestVetGateHonoursTheBaselineOnlyForKnownFindings` | `vetbaseline_test.go` | Stage 1.4 |

Tests this stage guards, by adding `requireSelfGate(t)` as their first line and changing nothing else (P-41 (3)): the
24 slowest tests of listing B that spawn `go`, the built gate or a scratch module and are not guarded by Stage 1.4,
except the lanediag test named under "Guarding decision". The first three were guarded in iteration 13, six more in
iteration 19 and 14 more in iteration 20. Each of those three batches followed a P-52 run whose root package took more
than 1200 s. Iteration 21 added one more guard, rank 26 `TestS17InputsValueShapes`. That guard followed no overrun:
Forge's P-52 run on the iteration 20 head had passed, root `ok` 821.290 s. Iteration 21 guarded the test because
iteration 20 had wrongly listed it as not eligible, which corrected the selection of ranks 12 to 30 (see "Guarding
decision").
On X = `ec9b36ea`, commands 4a and 4b used the 39 names guarded through iteration 21. Iteration 25 guarded ten
more, and iteration 26 took two of them back off (see "Iteration 26: one cut for both listings"). The eight left are
the last rows of the second table, so on the next scenario commit X' commands 4a and 4b use all 47 names of the two tables.

| Test | File | Guarded by |
| --- | --- | --- |
| `TestFuzzCheckRunsInVetGate` | `gates_test.go` | Stage 3.9 |
| `TestAuthoredScenariosAreIndexedAndCompileButDoNotRun` | `scenarios_test.go` | Stage 3.9 |
| `TestCrossCompileNamesFailingTarget` | `gates_test.go` | Stage 3.9 |
| `TestCrossCompileRejectsACloudImportBehindNotCgo` | `gates_test.go` | Stage 3.9 (iteration 19) |
| `TestScenarioGatesS18RehearsalHandoff` | `scenariorun_test.go` | Stage 3.9 (iteration 19) |
| `TestGuardedBuildLoadsReplay` | `guardedrun_test.go` | Stage 3.9 (iteration 19) |
| `TestS32ScenariosRunTheSelectedRoute` | `s32run_test.go` | Stage 3.9 (iteration 19) |
| `TestOwnAnalyzersRunInVetGate` | `gates_test.go` | Stage 3.9 (iteration 19) |
| `TestScenarioGatesS17RecordedLegNeverRan` | `scenariorun_test.go` | Stage 3.9 (iteration 19) |
| `TestBrokenBenchFileFailsVet` | `linters_test.go` | Stage 3.9 (iteration 20) |
| `TestStaticcheckFindingStopsTheGate` | `linters_test.go` | Stage 3.9 (iteration 20) |
| `TestStaticcheckChecksBenchFiles` | `linters_test.go` | Stage 3.9 (iteration 20) |
| `TestModulesGateNamesUnreasonedPin` | `modules_gate_test.go` | Stage 3.9 (iteration 20) |
| `TestBrokenE2EFileFailsVet` | `linters_test.go` | Stage 3.9 (iteration 20) |
| `TestCoverageBinaryIsBounded` | `gates_test.go` | Stage 3.9 (iteration 20) |
| `TestVulncheckGateUsesTheDatabase` | `linters_test.go` | Stage 3.9 (iteration 20) |
| `TestVetGatePrintsExceptions` | `linters_test.go` | Stage 3.9 (iteration 20) |
| `TestSelfGateRunsTheGateTests` | `modules_gate_test.go` | Stage 3.9 (iteration 20) |
| `TestScenarioGatesS17ParentFailureWithRecordedLeg` | `scenariorun_test.go` | Stage 3.9 (iteration 20) |
| `TestReplayGateRunsTheReplayLayer` | `replaygate_test.go` | Stage 3.9 (iteration 20) |
| `TestThroughVetStopsBeforeStaticcheck` | `through_test.go` | Stage 3.9 (iteration 20) |
| `TestStaticcheckGateNamesTheCheck` | `linters_test.go` | Stage 3.9 (iteration 20) |
| `TestToolPinsResolveOffline` | `modules_gate_test.go` | Stage 3.9 (iteration 20) |
| `TestS17InputsValueShapes` | `s17shapes_test.go` | Stage 3.9 (iteration 21) |
| `TestChangedCoverageHoldsADebtPin` | `changedcov_test.go` | Stage 3.9 (iteration 25) |
| `TestChangedCoveragePartialAndCompleteFigures` | `changedcov_test.go` | Stage 3.9 (iteration 25) |
| `TestChangedCoverageCountsOtherTestBinaries` | `changedcov_test.go` | Stage 3.9 (iteration 25) |
| `TestChangedCoverageFailsAPackageUnderItsFloor` | `changedcov_test.go` | Stage 3.9 (iteration 25) |
| `TestChangedCoverageTakesPathsRelativeToARootBelowTheTopLevel` | `changedcov_test.go` | Stage 3.9 (iteration 25) |
| `TestChangedCoverageEndsARunningBinaryAtTheLimit` | `changedcov_test.go` | Stage 3.9 (iteration 25) |
| `TestChangedCoverageMeasuresBothSidesOfAMove` | `changedcov_test.go` | Stage 3.9 (iteration 25) |
| `TestChangedCoverageAgreesWithTheCoverageGate` | `changedcov_test.go` | Stage 3.9 (iteration 25) |

The iteration 25 rows are the tests #758 (`f206fa31`) added to the root package; see "Iteration 25: the tests of
#758" under *Scenario results*. They bring this stage's guards to 32 and the guarded names to 47. Commands 4a and 4b
on the next scenario commit X' use all 47 names.

### Results

Every run below was on the shared Windows lane machine with go1.27.5 (windows/amd64). Each used a fresh `git worktree`
that had no dirty line before or after, and ran under the lane lock. Logs are in `E:\work\lanes\`, outside the
repository.

| Run | Commit | Window (UTC) | Commands, in order | Logs | lanerun |
| --- | --- | --- | --- | --- | --- |
| D, the scenario runs on the first X `ec9b36ea` (superseded, P-92 (3)) | `ec9b36eaec22084479e5c573aeb7e15bcb90e070`, the 24 guards of this stage (39 names) | 2026-12-16 03:26:47 to 04:40:02, acquired after 0.0 s | 2, 4a, 4b, 3 (4a, 4b and 3 with `-timeout 110m`) | `s39-ec9b36e-watch.log`, `-scenarios.out`, `-forge.log`, `-guarded-unset.log`, `-guarded-self.log`, `-self.log` | `s39-ec9b36e-lanerun-20261216T0326Z.txt`: `hold 2h55m0s`, `exit 0`, `sha256: 18499ba8...` |
| X, the scenario runs on X = `1be07108` (P-65, P-101 (3); see "Iteration 33: the results on X") | `1be07108b0f1a7b63a893f3094dd5df4789c73f4`, F and the 47 names | 2026-12-16 22:58:16 to 2026-12-17 01:01:13, acquired after 0.0 s | 2, 4a, 4b, 3 (4a, 4b and 3 with `-timeout 110m`) | `s39-1be0710-launch.log`, `-scenarios.out`, `-forge.log`, `-guarded-unset.log`, `-guarded-self.log`, `-self.log` | `lanerun-s39-1be0710-20261216T2258Z.txt`: `hold 3h55m0s`, `exit 0`, `sha256: 2d389b23...` |
| A | `0ae247097a05a344853cc3a89de9717be9196940`, no guard of this stage | 2026-12-13 19:48 to 20:49 | 2, 1, 3 (3 with `-json`) | `dhs39m5-0ae2470-plain.log`, `-list.json`, `-list.log`, `-self.json`, `-self.log`, `-watch.log` | `dhs39m5-0ae2470-lanerun.txt`: `exit 0` |
| B | `0ae24709`, no guard of this stage | 2026-12-13 20:54 to 22:07 | 1, 2; command 3 stopped, see below | `s39-0ae2470-measure.out`, `-plain-json.log`, `-forge.log`, `-cutself2.out` | `s39-0ae2470-lanerun.log`: `exit 4294967295`, see below |
| C | `b5d95a4961ba52a54b92419dc2eb75c758f75871`, guards `TestFuzzCheckRunsInVetGate`, `TestCrossCompileNamesFailingTarget`, `TestCrossCompileRejectsACloudImportBehindNotCgo` | 2026-12-13 22:08 to 22:47, after 2190.1 s in the lock queue | 2, 4a, 4b, 3 | `s39-b5d95a4-remeasure.out`, `-forge.log`, `-guarded-unset.log`, `-guarded-self.log`, `-self.log` | `s39-b5d95a4-lanerun.log`: `exit 0` |

| Command | Run | Root package line | Exit | Wall |
| --- | --- | --- | --- | --- |
| 1, listing, `DSH_GATE_SELF` unset | A | `ok` 660.427 s (289 tests: 270 pass, 19 skip) | 0 | 666.0 s |
| 1, listing, `DSH_GATE_SELF` unset | B | `FAIL` 3707.313 s (289 tests: 269 pass, 19 skip, 1 fail) | 1 | 3787 s |
| 2, P-52, `DSH_GATE_SELF` unset | A | `FAIL` 1800.562 s after `panic: test timed out after 30m0s`, while `TestReplayCheckRunsTheRehearsalKeyless` had run 1 s | 1 | 1821.7 s |
| 2, P-52, `DSH_GATE_SELF` unset | B | `FAIL` 582.442 s | 1 | 611 s |
| 2, P-52, `DSH_GATE_SELF` unset | C | `ok` 450.410 s | 0 | 460 s |
| 3, self gate, `-timeout 120m` | A | `ok` 1124.967 s | 0 | 1127.7 s |
| 3, self gate, `-timeout 120m` | C | `ok` 988.009 s | 0 | 991 s |
| 4a, 18 names of run C, unset, no `-timeout` (600 s default) | C | `ok`; 18 `--- SKIP` naming `DSH_GATE_SELF` | 0 | 3 s |
| 4b, 18 names of run C, `DSH_GATE_SELF=1` | C | `ok` 869.135 s; 18 `--- PASS`, no `--- SKIP` | 0 | 873 s |
| 2, P-52, `DSH_GATE_SELF` unset | D (first X) | `ok` 388.136 s | 0 | 413 s |
| 4a, the 39 names, unset, `-timeout 110m` | D (first X) | `ok` 0.258 s; 39 `=== RUN`, 39 `--- SKIP` naming `DSH_GATE_SELF`, no `--- PASS` or `--- FAIL` | 0 | 9 s |
| 4b, the 39 names, `DSH_GATE_SELF=1`, `-timeout 110m` | D (first X) | `ok` 2671.193 s; 39 `--- PASS`, no `--- SKIP`, no `--- FAIL`, no `panic: test timed out` | 0 | 2677 s |
| 3, self gate, `-timeout 110m` | D (first X) | `ok` 1288.209 s, no `panic: test timed out` | 0 | 1291 s |
| 2, P-52, `DSH_GATE_SELF` unset | X `1be07108` | `ok` 398.510 s | 0 | 402 s |
| 4a, the 47 names, unset, `-timeout 110m` | X `1be07108` | `ok` 0.086 s; 47 `--- SKIP` naming `DSH_GATE_SELF`, no `--- PASS` or `--- FAIL` | 0 | 1 s |
| 4b, the 47 names, `DSH_GATE_SELF=1`, `-timeout 110m` | X `1be07108` | `ok` 3344.464 s; 47 `--- PASS`, no `--- SKIP`, no `--- FAIL`, no `panic: test timed out` | 0 | 3346 s |
| 3, self gate, `-timeout 110m` | X `1be07108` | `ok` 3601.335 s, no `panic: test timed out` | 0 | 3621 s |

- Run D is the run of all three scenarios on the first scenario commit X = `ec9b36ea` (P-65), superseded by P-92 (3) after iteration 25's guards; the qualifying X is `1be07108`. Its runner
  (`E:\work\lanes\s39-i21-scen-runner.ps1`, pid 87888, affinity `0xFFFF`, `GOFLAGS=-p=16`, `GOMAXPROCS=16`) was
  started by the waiter `s39-i22-waiter.ps1` at 03:26:28Z, once no `lanerun` held the lock. Its `-scenarios.out`
  records `commit: ec9b36ea...`, `go version go1.27.5 windows/amd64`, `selfTimeout from gates.go: 110m` and
  `worktree dirty lines` 0 before and 0 after. `lanerun` held the lock for the whole run and exited 0 after 4395 s.
- In run D the module's other 11 packages report `ok` in commands 2 and 3, and `TestLanediagKeepsAnOrderDependentDeadlockOwn`
  passed in command 2: the root package has no `--- FAIL` line.

- In every run of commands 2 and 3, the module's other 11 packages report `ok`.
- The failing test in command 1 of run B, and in command 2 of runs A and B, is `TestLanediagKeepsAnOrderDependentDeadlockOwn`
  (see the last paragraph). The test passed in command 1 of run A and command 2 of run C.
- Run A's command 2 timed out in the root package after 30 minutes. The running test had started 1 s earlier, so no
  single test hung: the package's tests, run one after another, did not finish in 30 minutes.
- The 19 skips of command 1 are the 15 Stage 1.4 guards and four tests that skip for other reasons, named in the table
  below. Neither listing has a `pause` or `cont` event, so the root package's tests ran one after another.
- Run B's command 3 was cut by the watcher `s39-0ae2470-cutself2.ps1`. Its log `s39-0ae2470-cutself2.out` ends
  `S39 CUTSELF END status=ok`:
  - It saw `start self` and stopped pid 14672, the `measure.ps1` pwsh, at 22:07:58.14Z, 1.6 s after `start self`.
  - It then checked that pid 14672 and lanerun 95100 were gone.
  - It checked that `s39-0ae2470-self.log` was 0 bytes, with no result line.
  - lanerun's log ends `lanerun: exit 4294967295`, the stopped pwsh's exit code, and has no `tree not emptied`.
  - lanerun had emptied its tree and released the lock; run C acquired it at 22:08:28Z.
- All three runs and the watcher have ended. Their worktrees (`dhs39m5-0ae2470-meas`, `s39-measure-0ae2470`,
  `s39-measure-b5d95a4`) were removed with `git worktree remove` at 2026-12-13T23:42Z, and no job of this stage is
  registered as running.

#### P-41 (3): P-52 and the guards

- Before this stage's guards (`0ae24709`), P-52's root package took 1800.562 s and timed out in run A, and 582.442 s in
  run B. Run A is above 1200 s, so P-41 (3) applies.
- Run A is the only measurement above 1200 s, and the two runs differ by more than a factor of three. Command 1 varied
  the same way, from 660.427 s (A) to 3707.313 s (B). About 20 other workstreams' gate processes were running at the
  start of run B. These are load observations, not a cause this stage measured.
- With three guards (`b5d95a49`, run C), P-52 exits 0 and its root package takes 450.410 s, at most 1200 s.
- On the scenario commit X = `ec9b36ea` (run D), with this stage's 24 guards, P-52 exits 0 and its root package takes
  388.136 s (wall 413 s), at most 1200 s. That is the result that counts (P-65), so no further test is guarded.

Guarding decision:

- The rule is to guard the next slowest tests that spawn `go`, the built gate or a scratch module, longest first, until
  P-52 takes at most 1200 s.
- The guards at `b5d95a49` were chosen at 21:27Z from run B's listing while it was still running. At that point
  `TestAuthoredScenariosAreIndexedAndCompileButDoNotRun` had not finished.
- The complete listing B ranks the eligible unguarded tests like this:
  1. `TestFuzzCheckRunsInVetGate`, 358.27 s
  2. `TestAuthoredScenariosAreIndexedAndCompileButDoNotRun`, 276.46 s. It runs `go vet -tags scenario ./...` on
     `src/harness` (`scenarios_test.go:101`).
  3. `TestCrossCompileNamesFailingTarget`, 260.39 s
  4. `TestCrossCompileRejectsACloudImportBehindNotCgo`, 256.79 s
- Taking each test's larger time of listings A and B gives the same four in the same order.
- Iteration 13 guarded ranks 1 to 3, the count P-52 measured within the limit in run C. It guarded
  `TestAuthoredScenariosAreIndexedAndCompileButDoNotRun` and gave back `TestCrossCompileRejectsACloudImportBehindNotCgo`,
  which `b5d95a49` had guarded.
- Historical, bound to `8273ae3a` (iteration 16): `git diff 0ae24709 8273ae3a -- tools/` was those three added lines
  and nothing else, and `src/` on `8273ae3a` equalled `src/` on `24264557`, the `main` commit its merge `c714e41b`
  brought in (`git diff 24264557 8273ae3a -- src/` is empty). `src/` there differs from `src/` at `0ae24709` and at
  `976c73ee` by `main`'s later merges, which change 53 files under `src/`, among them #723's browser and computer-use
  code and tests (`git diff --stat 976c73ee 8273ae3a -- src`). Results measured on earlier commits hold for those
  commits only.
- Since then `main` has changed `tools/` too, so `0ae24709` is no longer a baseline for this stage's change:
  `git diff --shortstat 0ae24709 07c88e0c -- tools/` is 11 files changed, 634 insertions and 29 deletions, mostly
  `main`'s. This stage's own source change is measured against the `main` parent of the branch's latest Forge merge:
  `git diff --shortstat 07c88e0c^2 07c88e0c -- tools/` is 2 files, 3 insertions, and on this iteration's tree
  `git diff --shortstat 121713ff^2 -- tools/` is 5 files, 9 insertions, the nine `requireSelfGate(t)` lines. On the
  iteration 21 tree, that diff is 10 files, 24 insertions: the 24 `requireSelfGate(t)` lines of this stage.
- Iteration 19: Forge's P-52 runs on the iteration 18 head on this machine (`.forge/logs/test-18-*.log` and
  `test-retry-18-*.log`, 2026-12-15, while Stage 5.11's locked Windows lane ran) did not fit 1200 s:
  - first run: root `FAIL` 1295.046 s, `TestLanediagKeepsAnOrderDependentDeadlockOwn` failing (103.57 s);
  - retry: root `FAIL` 1800.600 s after `panic: test timed out after 30m0s`, while
    `TestM5CountedBatchesApplyTheEvidenceLint` had run 1 s, so no single test hung; the lanediag test failed again
    (195.12 s).
  - So P-41 (3) applies again, and this head guards the next eligible tests of listing B, longest first:
    rank 4 `TestCrossCompileRejectsACloudImportBehindNotCgo` (256.79 s, runs the cross-compile gate on a scratch
    module), rank 5 `TestScenarioGatesS18RehearsalHandoff` (168.66 s, `go test` on a scratch module), rank 6
    `TestGuardedBuildLoadsReplay` (143.03 s, `go build` of `dsh`), rank 8 `TestS32ScenariosRunTheSelectedRoute`
    (123.81 s, scratch module), rank 9 `TestOwnAnalyzersRunInVetGate` (109.42 s, the built gate) and rank 10
    `TestScenarioGatesS17RecordedLegNeverRan` (105.77 s, scratch module).
  - Rank 7 `TestM3S21ReadyNamesEachBlocker` is not eligible: it runs the closure commands in-process
    (`runClosureGate` calls `run`) over copied fixtures and spawns nothing.
  - Rank 11 `TestLanediagKeepsAnOrderDependentDeadlockOwn` is the failure listed below, settled by F under P-101. It
    stays unguarded so that its failure stays visible to Forge's gate; guarding it would hide a red test. The guards
    stop before it.
  - Together the six took 907.48 s of listing B and 181.11 s of listing A. Whether that is enough under the machine's
    load is decided by P-52 on X, not estimated here.
- Iteration 20: Forge's P-52 run on the iteration 19 head (`.forge/logs/test-19-*.log`, 2026-12-15) still did not fit:
  root `FAIL` 1805.538 s after `panic: test timed out after 30m0s`, with the lanediag test failing again
  (`lanediag_test.go:1148`, 110.53 s); the module's other packages were `ok`. So P-41 (3) applies again, and this head
  guards the next eligible tests of listing B after rank 11, longest first:
  - ranks 12 to 16: `TestBrokenBenchFileFailsVet` (96.87 s, `runGate` on `benchModule`),
    `TestStaticcheckFindingStopsTheGate` (89.53 s, `runGate` on a scratch module), `TestStaticcheckChecksBenchFiles`
    (77.56 s, staticcheck on `benchModule`), `TestModulesGateNamesUnreasonedPin` (75.39 s, the modules gate runs `go`
    on a temporary module) and `TestBrokenE2EFileFailsVet` (64.18 s, `runGate`);
  - ranks 19 to 22: `TestCoverageBinaryIsBounded` (62.60 s, scratch module), `TestVulncheckGateUsesTheDatabase`
    (60.54 s, scratch module), `TestVetGatePrintsExceptions` (55.27 s, `buildGate`) and `TestSelfGateRunsTheGateTests`
    (51.76 s, `go test` on a scratch root);
  - rank 25 `TestScenarioGatesS17ParentFailureWithRecordedLeg` (38.65 s, `scenarioRoot`), rank 28
    `TestReplayGateRunsTheReplayLayer` (33.75 s, `go test -tags=replay` on a scratch module), rank 29
    `TestThroughVetStopsBeforeStaticcheck` (29.45 s, `runGateArgs`), rank 30 `TestStaticcheckGateNamesTheCheck`
    (27.20 s, scratch module) and rank 33 `TestToolPinsResolveOffline` (24.82 s, `go tool staticcheck`, `go build`
    and `go list` with `GOPROXY=off`).
  - Not guarded: ranks 17, 18, 27, 31 and 32 run closure code in-process; their files (`m3close_test.go`,
    `m3s22close_test.go`, `m3entry_test.go`) call no `exec.Command`, `runGate`, `buildGate` or `scratch`. Ranks 23 and
    24 (`TestLanediagCheckRecomputesEveryClass`, `TestLanediagClassesEveryTimeout`) spawn only `git`: `diagRepo`
    runs `git` in a temporary directory, and `fakeDiag` (`lanediag_test.go:109`) replaces every `go` run with a queue,
    while only the real constructor sets `d.toolchain = d.selectToolchain` (`lanediag.go:663`).
  - Forge's P-52 run on the iteration 20 head `feeb769b` (`.forge/logs/test-20-*.log`) reported root `ok` 821.290 s.
    That is an observation of Forge's gate, not the scenario run on X, which P-65 requires.
  - Iteration 20 listed rank 26 `TestS17InputsValueShapes` with the in-process tests. That was wrong: its
    `shapeCheck.findings` calls `decodeLayers` (`s17shapes_test.go:569`), which runs
    `go -C src/harness run ./internal/testkit/layercheck` (`s17shapes_test.go:507`). Iteration 21 guards it, so the
    selection after rank 11 is every eligible test of ranks 12 to 30 plus rank 33.
  - Together the 14 took 787.57 s of listing B and 63.49 s of listing A. Whether that is enough is decided by P-52 on
    X, not estimated here; no deadline is changed and the lanediag test stays unguarded. Rank 26 adds 38.05 s of
    listing B and 2.41 s of listing A.
- P-52 on the scenario commit X (P-65) decides that the head fits 1200 s (scenario "Plain go test fits the
  per-iteration limit", below). If it does not, the next eligible tests after rank 33 are guarded the same way.
- With `DSH_GATE_SELF` unset, `go test -run '^TestAuthoredScenariosAreIndexedAndCompileButDoNotRun$' .`, which older
  M1 and M4 records cite as a check, now reports `--- SKIP` naming `DSH_GATE_SELF`. To run it, set `DSH_GATE_SELF=1`.
- The full gate still checks what that test checks:
  - its `scenario-index` gate runs `scenarioIndexGate`;
  - its `vet` gate runs `go vet` with `-tags=replay,scenario,bench` (`vetTagSets`, `gates.go:72`);
  - its `self` gate, and so both lanes, run the test itself.
- Where the gate build runs:
  - `buildGate` (`gates_test.go:37`) builds the gate once per test binary, and the first `runGate` caller that runs
    pays for it. In run B that was `TestOwnAnalyzersRunInVetGate`, from 12:57:45 to 12:59:34 Pacific (log lines 191 to
    194).
  - `TestFuzzCheckRunsInVetGate` ran after it, from 12:59:34 to 13:05:32 (lines 200 to 203).
  - `buildGate` has three kinds of caller: `runGate` (`gates_test.go:91`), `runGateArgs` (`through_test.go:16`) and
    tests that set `cfg.VetTool = buildGate(t)` directly. Iteration 19 guarded `TestOwnAnalyzersRunInVetGate`. On the
    iteration 19 head, with `DSH_GATE_SELF` unset and P-52's `-skip` of `TestRepositoryPassesEveryGate`, the first
    unguarded caller in run order was `TestVetGatePrintsExceptions`. Its direct `buildGate(t)` at `linters_test.go:98`
    ran before `TestStaticcheckFindingStopsTheGate`'s `runGate` at `:135`, and listing B has them in that order (log
    lines 730 and 738). So `TestVetGatePrintsExceptions` paid for the build on that head.
  - Iteration 20 guards both. On this head the remaining unguarded callers, listed from the test files, are
    `TestRepositoryPassesEveryGate` (`gates_test.go:644`, which P-52 skips), `TestThroughVetStillFailsOnGofmt`
    (`through_test.go:105`, `runGateArgs`), `TestOffFloorToolchainFailsSetup` (`toolchain_test.go:33`, `buildGate`)
    and `TestGateRunsChildrenOnTheFloor` (`toolchain_test.go:92`, `runGate`). Go runs a package's files in name order,
    so under P-52 `TestThroughVetStillFailsOnGofmt` now pays for the build once. Under the self gate nothing moves,
    because every test runs.

#### P-41 (7): T and `selfTimeout`

- T at `0ae24709` (run A) is 1124.967 s. T at `b5d95a49` (run C) is 988.009 s. T on the scenario commit X =
  `ec9b36ea` (run D, `-timeout 110m`) is 1288.209 s, and that is the T that counts (P-65).
- On X: 1.5 x T = 1932.31 s = 32.21 min, so the smallest whole multiple of 10 minutes at least that is 40 min. That
  does not exceed `selfTimeout` on X, `110 * time.Minute` (`gates.go:261`), so `selfTimeout` stays 110 min, and no
  commit changes it. Two thirds of 110 min is 4400 s, and 1288.209 s is below it.
- The guards do not change what the self gate runs. With `DSH_GATE_SELF=1`, `requireSelfGate` returns at once, so the
  self gate runs every test, at either commit and at this stage's head.
- The larger T is 1124.967 s. 1.5 x T = 1687.45 s = 28.12 min, and the smallest whole multiple of 10 minutes at
  least that is 30 min. For 988.009 s it is also 30 min (1482.01 s = 24.70 min).
- 30 min does not exceed `selfTimeout` at `0ae24709`, `110 * time.Minute` (`gates.go:261`), so `selfTimeout` stays
  110 min. P-41 (7) never lowers it, so no commit changes it.
- The bound Stage 1.4 left:
  - Stage 1.4's T was 4108.394 s at `e1da8767`, so 1.5 x T = 6162.591 s = 102.71 min, which rounds up to 110 min.
  - `selfTimeout` is 110 min, so it is at least that bound.
- Scenario bound: two thirds of 110 min is 4400 s. Both measured T are below it, with `-timeout 120m`. The scenario
  itself runs with `-timeout 110m` on the scenario commit X (P-65).

#### Guarded-test contract (command 4)

- Run C, the 18 names of `b5d95a49`:
  - 4a, run with no `-timeout` (600 s default): 18 `--- SKIP` lines naming `DSH_GATE_SELF`.
  - 4b, run with `-timeout 120m`: 18 `--- PASS` lines, no `--- SKIP`, `ok` 869.135 s.
  - 15 of those names are Stage 1.4's. The other three are this stage's guards at `b5d95a49`:
    `TestFuzzCheckRunsInVetGate`, `TestCrossCompileNamesFailingTarget` and
    `TestCrossCompileRejectsACloudImportBehindNotCgo`. All three are guarded on this head too; the third was given back
    in iteration 13 and guarded again in iteration 19.
  - Run C's 4b times, from `s39-b5d95a4-guarded-self.log` at `b5d95a49`. They are not the full listing's
    "Self gate A" column, which is command 3 of run A at `0ae24709`:

    | Test | 4b, run C, s | Guarded by |
    | --- | --- | --- |
    | `TestModulesGatePassesOnRepository` | 441.60 | Stage 1.4 |
    | `TestCrossCompileBuildsSixTargets` | 132.14 | Stage 1.4 |
    | `TestSeededViolationFailsNamedGate` | 73.86 | Stage 1.4 |
    | `TestRehearseSnapshotSixArchives` | 31.59 | Stage 1.4 |
    | `TestCoverageMergesChildProcesses` | 28.46 | Stage 1.4 |
    | `TestModulesGateNamesRM4` | 24.00 | Stage 1.4 |
    | `TestNoExemptionFileIsHonoured` | 22.03 | Stage 1.4 |
    | `TestLayerTaggedTestsAreExcludedFromDefaultGate` | 17.17 | Stage 1.4 |
    | `TestCrossCompileNamesFailingTarget` | 15.74 | Stage 3.9 |
    | `TestVariantRunS18Handoff` | 15.49 | Stage 1.4 |
    | `TestVetGateHonoursTheBaselineOnlyForKnownFindings` | 12.61 | Stage 1.4 |
    | `TestCrossCompileRejectsACloudImportBehindNotCgo` | 11.71 | Stage 3.9 |
    | `TestCrossCompileRejectsAHiddenCgoDependency` | 11.51 | Stage 1.4 |
    | `TestFuzzCheckRunsInVetGate` | 10.66 | Stage 3.9 |
    | `TestScenarioGatesS17OrderAndRecordedLeg` | 9.24 | Stage 1.4 |
    | `TestScenarioGatesRunThePlan` | 5.01 | Stage 1.4 |
    | `TestTraceGateRunsTraceTests` | 3.79 | Stage 1.4 |
    | `TestS48RunnerAdmitsItsOwnStageRequirement` | 2.36 | Stage 1.4 |
- 4a on the iteration 13 head, the 18 names it guarded then (15 of Stage 1.4, three of this stage):
  - Run in this stage's worktree, go1.27.5, at 2026-12-13T23:39Z. It starts no gate, `go` subprocess or scratch
    module, because each test skips at its first line.
  - It exits 0 with `ok ... 0.150s`. There are 18 `=== RUN` and 18 `--- SKIP` lines and no `--- PASS` or `--- FAIL`.
    Each skip prints `slow gate test: runs only under the self gate (DSH_GATE_SELF=1)`.
  - The new guard skips at `scenarios_test.go:25`. Log: `s39-wt-guarded-unset.log`. The log does not record the
    command or its `-timeout`, so this run is an observation, not the P-63 run, which is 4a on X.
- The two tests the head changes, run with `DSH_GATE_SELF=1` in this stage's worktree:
  `GOWORK=off go -C tools/harness-gate test -count=1 -v -timeout 20m -run '^(TestAuthoredScenariosAreIndexedAndCompileButDoNotRun|TestCrossCompileRejectsACloudImportBehindNotCgo)$' .`
  It exits 0 with `ok ... 100.913s`: `--- PASS` for `TestAuthoredScenariosAreIndexedAndCompileButDoNotRun` (83.72 s) and
  `TestCrossCompileRejectsACloudImportBehindNotCgo` (16.99 s), and no `--- SKIP`.
  Log: `s39-wt-changed-self.log`.
- The six tests iteration 19 guards, in this stage's worktree (go1.27.5, 2026-12-15), as observations, not P-63 runs:
  - unset, `GOWORK=off go -C tools/harness-gate test -count=1 -v -timeout 10m -run '<six names>' .`: exit 0,
    `ok ... 0.453s`, six `--- SKIP` and no `--- PASS` or `--- FAIL`. Log: `E:\work\lanes\s39-wt-new6-unset.log`.
  - `DSH_GATE_SELF=1`, the same `-run` with `-timeout 30m`: exit 0, `ok ... 681.958s`, six `--- PASS` (`TestOwnAnalyzersRunInVetGate` 200.02 s, `TestCrossCompileRejectsACloudImportBehindNotCgo` 184.79 s, `TestScenarioGatesS18RehearsalHandoff` 122.30 s, `TestS32ScenariosRunTheSelectedRoute` 94.95 s, `TestGuardedBuildLoadsReplay` 45.03 s, `TestScenarioGatesS17RecordedLegNeverRan` 32.78 s), no `--- SKIP` or `--- FAIL`; it ran beside Stage 5.11's locked Windows lane, so the times are not a measurement. Log: `E:\work\lanes\s39-wt-new6-self.log`.
  - The tree holds 25 `requireSelfGate(t)` call lines in the root package's `_test.go` files: the 24 first lines of
    the two tables and the one inside `TestRequireSelfGateSkipsOutsideTheSelfGate`'s subtest.
- The 14 tests iteration 20 guards, in this stage's worktree (go1.27.5, 2026-12-15), as observations, not P-63 runs:
  - unset, `GOWORK=off go -C tools/harness-gate test -count=1 -v -timeout 10m -run '<14 names>' .`: exit 0,
    `ok ... 1.211s`, 14 `--- SKIP` and no `--- PASS` or `--- FAIL`. Log: `E:\work\lanes\s39-wt-new14-unset.log`.
  - `DSH_GATE_SELF=1`, the same `-run` with `-timeout 30m`: exit 0, `ok ... 556.659s`, 14 `--- PASS`, no `--- SKIP`
    or `--- FAIL`. It ran beside the WSL lane of `f96998b` and the unset run, so the times are not a measurement.
    Log: `E:\work\lanes\s39-wt-new14-self.log`. P-63's 4b on X is the run that counts.
  - That tree held 39 `requireSelfGate(t)` call lines: the 38 first lines of the two tables and the subtest's.
- `TestS17InputsValueShapes`, guarded in iteration 21, in this stage's worktree (go1.27.5, 2026-12-16), as
  observations, not P-63 runs:
  - unset, `GOWORK=off go -C tools/harness-gate test -count=1 -v -timeout 10m -run '^TestS17InputsValueShapes$' .`:
    `ok ... 0.684s`, `--- SKIP` at `s17shapes_test.go:612` naming `DSH_GATE_SELF`. Log:
    `E:\work\lanes\s39-wt-s17shapes-unset.log`.
  - `DSH_GATE_SELF=1`, the same `-run` with `-timeout 30m`: exit 0, `ok ... 15.046s`, `--- PASS` (13.29 s). Log:
    `E:\work\lanes\s39-wt-s17shapes-self.log`.
  - The tree now holds 40 `requireSelfGate(t)` call lines: the 39 first lines of the two tables and the subtest's.
- 4b with this head's 39 names ran on P-65's scenario commit X = `ec9b36ea` (run D), with `-timeout 110m`, which is
  `selfTimeout` on X (P-63):
  - 4a, `DSH_GATE_SELF` unset (`s39-ec9b36e-guarded-unset.log`): exit 0, `ok ... 0.258s`, 39 `=== RUN` and 39
    `--- SKIP`. Each skip prints `slow gate test: runs only under the self gate (DSH_GATE_SELF=1)`. There is no
    `--- PASS` or `--- FAIL`.
  - 4b, `DSH_GATE_SELF=1` (`s39-ec9b36e-guarded-self.log`): exit 0, `ok ... 2671.193s`, which is at most 6600 s
    (`selfTimeout`). There are 39 `--- PASS`, no `--- SKIP`, no `--- FAIL` and no `panic: test timed out`. The times,
    longest first, sum to 2670.90 s:

    | Test | 4b on X, s | Guarded by |
    | --- | --- | --- |
    | `TestModulesGatePassesOnRepository` | 856.40 | Stage 1.4 |
    | `TestModulesGateNamesRM4` | 300.96 | Stage 1.4 |
    | `TestCrossCompileBuildsSixTargets` | 260.19 | Stage 1.4 |
    | `TestSeededViolationFailsNamedGate` | 145.80 | Stage 1.4 |
    | `TestRehearseSnapshotSixArchives` | 109.66 | Stage 1.4 |
    | `TestCrossCompileRejectsACloudImportBehindNotCgo` | 103.40 | Stage 3.9 |
    | `TestCrossCompileNamesFailingTarget` | 100.52 | Stage 3.9 |
    | `TestCrossCompileRejectsAHiddenCgoDependency` | 80.33 | Stage 1.4 |
    | `TestAuthoredScenariosAreIndexedAndCompileButDoNotRun` | 68.78 | Stage 3.9 |
    | `TestCoverageMergesChildProcesses` | 50.21 | Stage 1.4 |
    | `TestVetGatePrintsExceptions` | 43.73 | Stage 3.9 |
    | `TestGuardedBuildLoadsReplay` | 42.03 | Stage 3.9 |
    | `TestBrokenE2EFileFailsVet` | 39.97 | Stage 3.9 |
    | `TestStaticcheckFindingStopsTheGate` | 38.78 | Stage 3.9 |
    | `TestVulncheckGateUsesTheDatabase` | 37.15 | Stage 3.9 |
    | `TestBrokenBenchFileFailsVet` | 34.29 | Stage 3.9 |
    | `TestNoExemptionFileIsHonoured` | 32.46 | Stage 1.4 |
    | `TestVariantRunS18Handoff` | 32.41 | Stage 1.4 |
    | `TestStaticcheckChecksBenchFiles` | 24.93 | Stage 3.9 |
    | `TestModulesGateNamesUnreasonedPin` | 23.63 | Stage 3.9 |
    | `TestThroughVetStopsBeforeStaticcheck` | 23.16 | Stage 3.9 |
    | `TestLayerTaggedTestsAreExcludedFromDefaultGate` | 23.07 | Stage 1.4 |
    | `TestSelfGateRunsTheGateTests` | 21.22 | Stage 3.9 |
    | `TestStaticcheckGateNamesTheCheck` | 20.19 | Stage 3.9 |
    | `TestTraceGateRunsTraceTests` | 18.29 | Stage 1.4 |
    | `TestS32ScenariosRunTheSelectedRoute` | 16.97 | Stage 3.9 |
    | `TestFuzzCheckRunsInVetGate` | 16.77 | Stage 3.9 |
    | `TestScenarioGatesS17OrderAndRecordedLeg` | 16.34 | Stage 1.4 |
    | `TestVetGateHonoursTheBaselineOnlyForKnownFindings` | 14.33 | Stage 1.4 |
    | `TestToolPinsResolveOffline` | 13.92 | Stage 3.9 |
    | `TestScenarioGatesS18RehearsalHandoff` | 13.57 | Stage 3.9 |
    | `TestScenarioGatesS17ParentFailureWithRecordedLeg` | 8.86 | Stage 3.9 |
    | `TestScenarioGatesS17RecordedLegNeverRan` | 7.71 | Stage 3.9 |
    | `TestCoverageBinaryIsBounded` | 6.98 | Stage 3.9 |
    | `TestScenarioGatesRunThePlan` | 6.07 | Stage 1.4 |
    | `TestOwnAnalyzersRunInVetGate` | 5.20 | Stage 3.9 |
    | `TestReplayGateRunsTheReplayLayer` | 4.85 | Stage 3.9 |
    | `TestS17InputsValueShapes` | 4.73 | Stage 3.9 |
    | `TestS48RunnerAdmitsItsOwnStageRequirement` | 3.04 | Stage 1.4 |

#### Full listing of the root package's tests

Sorted by listing B's seconds, longest first. Listing A and listing B are command 1 of runs A and B, with
`DSH_GATE_SELF` unset. "Self gate A" is command 3 of run A, with `DSH_GATE_SELF=1`, where every test runs. All three
are at `0ae24709`, where no test is guarded by this stage. The seconds are `Elapsed` of each top-level test's
`pass`/`skip`/`fail` event; subtests are inside their parent's time. Only tests that spawn `go`, the built gate or a
scratch module may be guarded (P-41 (3)). "Guarded" is the state at this stage's head.

| # | Test | File | Listing A s | Listing B s | Self gate A s | Guarded |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | `TestFuzzCheckRunsInVetGate` | `gates_test.go` | 101.06 | 358.27 | 12.77 | Stage 3.9 |
| 2 | `TestAuthoredScenariosAreIndexedAndCompileButDoNotRun` | `scenarios_test.go` | 58.83 | 276.46 | 13.62 | Stage 3.9 |
| 3 | `TestCrossCompileNamesFailingTarget` | `gates_test.go` | 43.66 | 260.39 | 9.23 | Stage 3.9 |
| 4 | `TestCrossCompileRejectsACloudImportBehindNotCgo` | `gates_test.go` | 95.38 | 256.79 | 11.21 | Stage 3.9 (iteration 19); also guarded at `b5d95a49`, then removed |
| 5 | `TestScenarioGatesS18RehearsalHandoff` | `scenariorun_test.go` | 7.58 | 168.66 | 5.25 | Stage 3.9 (iteration 19) |
| 6 | `TestGuardedBuildLoadsReplay` | `guardedrun_test.go` | 10.38 | 143.03 | 6.70 | Stage 3.9 (iteration 19) |
| 7 | `TestM3S21ReadyNamesEachBlocker` | `m3s21close_test.go` | 3.74 | 133.18 | 2.93 | no; not eligible, spawns nothing |
| 8 | `TestS32ScenariosRunTheSelectedRoute` | `s32run_test.go` | 2.86 | 123.81 | 5.69 | Stage 3.9 (iteration 19) |
| 9 | `TestOwnAnalyzersRunInVetGate` | `gates_test.go` | 62.04 | 109.42 | 4.35 | Stage 3.9 (iteration 19) |
| 10 | `TestScenarioGatesS17RecordedLegNeverRan` | `scenariorun_test.go` | 2.87 | 105.77 | 2.54 | Stage 3.9 (iteration 19) |
| 11 | `TestLanediagKeepsAnOrderDependentDeadlockOwn` | `lanediag_test.go` | 34.54 | 104.42 FAIL | 34.14 | no; open failure, left visible |
| 12 | `TestBrokenBenchFileFailsVet` | `linters_test.go` | 3.33 | 96.87 | 4.60 | Stage 3.9 (iteration 20) |
| 13 | `TestStaticcheckFindingStopsTheGate` | `linters_test.go` | 4.71 | 89.53 | 5.63 | Stage 3.9 (iteration 20) |
| 14 | `TestStaticcheckChecksBenchFiles` | `linters_test.go` | 3.74 | 77.56 | 3.63 | Stage 3.9 (iteration 20) |
| 15 | `TestModulesGateNamesUnreasonedPin` | `modules_gate_test.go` | 5.41 | 75.39 | 3.74 | Stage 3.9 (iteration 20) |
| 16 | `TestBrokenE2EFileFailsVet` | `linters_test.go` | 3.73 | 64.18 | 4.54 | Stage 3.9 (iteration 20) |
| 17 | `TestM3S20ReadyNamesEachBlocker` | `m3close_test.go` | 1.36 | 64.02 | 0.86 | no; not eligible, spawns nothing |
| 18 | `TestM3ClosureGolden` | `m3close_test.go` | 2.54 | 63.98 | 5.30 | no; not eligible, spawns nothing |
| 19 | `TestCoverageBinaryIsBounded` | `gates_test.go` | 10.93 | 62.60 | 6.06 | Stage 3.9 (iteration 20) |
| 20 | `TestVulncheckGateUsesTheDatabase` | `linters_test.go` | 4.89 | 60.54 | 6.88 | Stage 3.9 (iteration 20) |
| 21 | `TestVetGatePrintsExceptions` | `linters_test.go` | 7.77 | 55.27 | 6.78 | Stage 3.9 (iteration 20) |
| 22 | `TestSelfGateRunsTheGateTests` | `modules_gate_test.go` | 2.73 | 51.76 | 2.65 | Stage 3.9 (iteration 20) |
| 23 | `TestLanediagCheckRecomputesEveryClass` | `lanediag_test.go` | 14.93 | 42.91 | 15.36 | no; not eligible, spawns only `git` |
| 24 | `TestLanediagClassesEveryTimeout` | `lanediag_test.go` | 10.61 | 39.80 | 9.46 | no; not eligible, spawns only `git` |
| 25 | `TestScenarioGatesS17ParentFailureWithRecordedLeg` | `scenariorun_test.go` | 3.69 | 38.65 | 3.15 | Stage 3.9 (iteration 20) |
| 26 | `TestS17InputsValueShapes` | `s17shapes_test.go` | 2.41 | 38.05 | 2.05 | Stage 3.9 (iteration 21) |
| 27 | `TestM3ClosureExitCodes` | `m3close_test.go` | 0.93 | 33.81 | 0.79 | no; not eligible, spawns nothing |
| 28 | `TestReplayGateRunsTheReplayLayer` | `replaygate_test.go` | 2.80 | 33.75 | 2.30 | Stage 3.9 (iteration 20) |
| 29 | `TestThroughVetStopsBeforeStaticcheck` | `through_test.go` | 3.90 | 29.45 | 5.35 | Stage 3.9 (iteration 20) |
| 30 | `TestStaticcheckGateNamesTheCheck` | `linters_test.go` | 3.68 | 27.20 | 6.02 | Stage 3.9 (iteration 20) |
| 31 | `TestM3S22OpenStepsFollowEvidenceRules` | `m3s22close_test.go` | 0.73 | 26.78 | 0.27 | no; not eligible, spawns nothing |
| 32 | `TestM3EntryOracleOverFixtures` | `m3entry_test.go` | 0.32 | 24.88 | 0.26 | no; not eligible, spawns nothing |
| 33 | `TestToolPinsResolveOffline` | `modules_gate_test.go` | 2.18 | 24.82 | 2.63 | Stage 3.9 (iteration 20) |
| 34 | `TestM3S22IndexNotAheadOfEvidence` | `m3s22close_test.go` | 0.26 | 23.68 | 0.29 | no |
| 35 | `TestReleaseCheckRefuses` | `release_test.go` | 5.87 | 21.73 | 6.40 | no |
| 36 | `TestM3EntryOracleOverDamagedMilestone` | `m3entry_test.go` | 0.47 | 21.70 | 0.35 | no |
| 37 | `TestM3ReadyBuiltOracleOverFixtures` | `m3close_test.go` | 1.39 | 20.38 | 1.35 | no |
| 38 | `TestM3S21OracleOverFixtures` | `m3s21close_test.go` | 0.96 | 20.24 | 0.95 | no |
| 39 | `TestM3S22Webapp5NeedsBothOSRows` | `m3s22webapp5_test.go` | 0.63 | 19.80 | 0.26 | no |
| 40 | `TestM3S22Step12StaysOpen` | `m3s22step12_test.go` | 0.39 | 19.30 | 0.26 | no |
| 41 | `TestLanediagClassesTheCommittedTwoTimeoutRecord` | `lanediag_test.go` | 6.05 | 14.87 | 5.53 | no |
| 42 | `TestOffFloorToolchainFailsSetup` | `toolchain_test.go` | 2.51 | 14.04 | 1.09 | no |
| 43 | `TestWorkflowsLint` | `workflow_lint_test.go` | 4.28 | 12.97 | 3.41 | no |
| 44 | `TestReplayCheckStopsTheTree` | `replaycheck_test.go` | 12.01 | 12.06 | 12.12 | no |
| 45 | `TestEntryOracleOverOtherStates` | `entry_test.go` | 1.28 | 11.35 | 0.99 | no |
| 46 | `TestLanediagStopsOnALockOrTreeError` | `lanediag_test.go` | 6.48 | 10.57 | 6.04 | no |
| 47 | `TestM5RecordsRefuseLateStageRunsWhileDHS48Open` | `m5stage_test.go` | 0.15 | 10.34 | 0.19 | no |
| 48 | `TestLanediagChecksItsWorktrees` | `lanediag_test.go` | 5.05 | 10.24 | 6.02 | no |
| 49 | `TestVerifySnapshotRefusesATestHookBinary` | `rehearse_test.go` | 3.23 | 10.07 | 1.30 | no |
| 50 | `TestSandbox7RecordReadsShardReports` | `policytext_test.go` | 3.82 | 9.68 | 3.42 | no |
| 51 | `TestM3S22Boot1NeedsBothLegs` | `m3s22boot1_test.go` | 0.49 | 9.36 | 0.35 | no |
| 52 | `TestGateRunsChildrenOnTheFloor` | `toolchain_test.go` | 2.66 | 9.29 | 2.59 | no |
| 53 | `TestM3EntryNamesAMissingIndex` | `m3entry_test.go` | 0.32 | 8.65 | 0.14 | no |
| 54 | `TestPolicyTextRunProvenance` | `policytext_test.go` | 2.87 | 8.46 | 3.07 | no |
| 55 | `TestVerifySnapshotNamesEachBadArchive` | `rehearse_test.go` | 0.24 | 8.23 | 0.25 | no |
| 56 | `TestM5CountedBatchesApplyTheEvidenceLint` | `m5stage_test.go` | 0.14 | 7.86 | 0.11 | no |
| 57 | `TestGuardedM3RefusesBeforeEntry` | `guardedrun_test.go` | 1.15 | 7.59 | 0.73 | no |
| 58 | `TestM5UnmappedExcludedRowIsJudgedAlike` | `m5stage_test.go` | 0.16 | 7.49 | 0.17 | no |
| 59 | `TestSandbox7RecordFlows` | `policytext_test.go` | 4.37 | 7.39 | 4.17 | no |
| 60 | `TestBudgetGateClearsOverrides` | `gates_test.go` | 4.51 | 7.35 | 1.26 | no |
| 61 | `TestM3S22EntryRefusalProblem` | `m3s22webapp5_test.go` | 0.14 | 7.17 | 0.04 | no |
| 62 | `TestS32RunnerSecretScanFailsALeakedKey` | `s32run_test.go` | 2.08 | 7.11 | 2.38 | no |
| 63 | `TestPublishReleaseKind` | `publishcmd_test.go` | 3.24 | 6.92 | 2.99 | no |
| 64 | `TestLanediagRunsEachDiagnosisUnderLanerun` | `lanediag_test.go` | 3.39 | 6.65 | 2.46 | no |
| 65 | `TestHoldTreeOwnsAnImmediateGrandchild` | `tree_windows_test.go` | 5.86 | 6.43 | 5.81 | no |
| 66 | `TestEntryGolden` | `entry_test.go` | 0.43 | 6.36 | 0.84 | no |
| 67 | `TestM5MilestoneAppliesTheEvidenceLint` | `m5stage_test.go` | 0.06 | 5.90 | 0.06 | no |
| 68 | `TestLanediagNumbersAttemptsAndKeepsItsBound` | `lanediag_test.go` | 2.84 | 5.69 | 3.77 | no |
| 69 | `TestAckProbeJoinsTheSender` | `ackprobe_test.go` | 4.20 | 5.55 | 4.82 | no |
| 70 | `TestEvidenceRecordsHeaderOutputAndDigest` | `evidence_test.go` | 5.66 | 5.31 | 1.58 | no |
| 71 | `TestM3S20CloseProtocol` | `m3close_test.go` | 0.10 | 5.31 | 0.11 | no |
| 72 | `TestM4EntryRefusesScoredRunBeforeM3Closes` | `m4entry_test.go` | 0.06 | 5.28 | 0.05 | no |
| 73 | `TestM3S21CloseProtocol` | `m3s21close_test.go` | 0.19 | 5.25 | 0.09 | no |
| 74 | `TestEntryUsage` | `entry_test.go` | 0.23 | 5.01 | 0.21 | no |
| 75 | `TestM3S22MilestoneNamesOpenSteps` | `m3s22close_test.go` | 0.54 | 4.91 | 0.14 | no |
| 76 | `TestPolicyTextGolden` | `policytext_test.go` | 3.29 | 4.91 | 2.95 | no |
| 77 | `TestLanediagRunsOnTheGatesEnvironment` | `lanediag_test.go` | 1.85 | 4.27 | 2.53 | no |
| 78 | `TestEvidenceKeepGoingRecordsEveryGate` | `evidence_test.go` | 2.68 | 4.26 | 1.47 | no |
| 79 | `TestEvidenceChildrenRunWithCI` | `evidence_test.go` | 2.94 | 4.13 | 1.44 | no |
| 80 | `TestM5RecordsRefuseCountedWhileDHS48Open` | `m5stage_test.go` | 0.06 | 4.13 | 0.09 | no |
| 81 | `TestLanerunKillsTheWholeTreeBeforeReleasingTheLock` | `lanerun_test.go` | 3.51 | 4.01 | 3.81 | no |
| 82 | `TestPolicyTextRefusals` | `policytext_test.go` | 1.47 | 3.24 | 1.57 | no |
| 83 | `TestM5EntryInfersBuiltFromOpenRecords` | `m5stage_test.go` | 0.05 | 2.72 | 0.04 | no |
| 84 | `TestLanerunFailsWhenItsLogCannotBeWritten` | `lanerun_test.go` | 2.47 | 2.60 | 2.34 | no |
| 85 | `TestM5EntryDHS59NeedsDHS58ClosedByClose` | `m5stage_test.go` | 0.05 | 2.58 | 0.06 | no |
| 86 | `TestM3StageEntryGolden` | `m3entry_test.go` | 0.24 | 2.50 | 0.27 | no |
| 87 | `TestM3S22ClosureLineFollowsRecord` | `m3s22close_test.go` | 0.20 | 2.39 | 0.10 | no |
| 88 | `TestS32LoggingProxyPreflight` | `s32run_test.go` | 0.14 | 2.36 | 0.39 | no |
| 89 | `TestLanerunGivesUpABusyLockAtTheWait` | `lanerun_test.go` | 2.03 | 2.28 | 2.02 | no |
| 90 | `TestM4ScenarioGatesRefuseBeforeM3Closes` | `m4entry_test.go` | 0.02 | 2.25 | 0.03 | no |
| 91 | `TestScenariosRefusesDirtyTree` | `scenariorun_test.go` | 0.79 | 2.06 | 0.76 | no |
| 92 | `TestCloseCommandDHS48` | `s48close_test.go` | 0.02 | 2.04 | 0.20 | no |
| 93 | `TestNothingPublished` | `release_test.go` | 0.87 | 2.02 | 0.85 | no |
| 94 | `TestM3EntryUsage` | `m3entry_test.go` | 0.06 | 1.83 | 0.02 | no |
| 95 | `TestS17InputsLoadBeforeFirstReader` | `s17inputs_test.go` | 0.47 | 1.74 | 0.34 | no |
| 96 | `TestLanediagCountsAPropagatedExit122` | `lanediag_test.go` | 1.05 | 1.73 | 0.97 | no |
| 97 | `TestM3RecordsRefusedBeforeEntry` | `m3entry_test.go` | 0.18 | 1.73 | 0.06 | no |
| 98 | `TestS48RunnerRecordsCleanVMPreflightFailure` | `s48run_test.go` | 0.03 | 1.42 | 0.12 | no |
| 99 | `TestEvidenceRefusesDirtyTree` | `evidence_test.go` | 2.20 | 1.34 | 0.87 | no |
| 100 | `TestRCPreflightCleanVM` | `rcpreflight_test.go` | 0.04 | 1.28 | 0.05 | no |
| 101 | `TestScenarioGatesStopWhenSignedOut` | `scenariorun_test.go` | 0.02 | 1.26 | 0.03 | no |
| 102 | `TestReplayCheckRunsTheRehearsalKeyless` | `replaycheck_test.go` | 0.53 | 1.23 | 0.66 | no |
| 103 | `TestSelfGateFailsWithoutModule` | `modules_gate_test.go` | 0.22 | 1.23 | 0.30 | no |
| 104 | `TestM3S22Step12LiveRecord` | `m3s22step12_test.go` | 0.04 | 1.22 | 0.01 | no |
| 105 | `TestS32Util4RecordsTheMacOSHalf` | `s32run_test.go` | 0.01 | 1.17 | 0.02 | no |
| 106 | `TestRCPreflight` | `rcpreflight_test.go` | 0.19 | 1.16 | 0.06 | no |
| 107 | `TestModcheckCommandPassesOnRepository` | `modcheckcmd_test.go` | 0.07 | 1.14 | 0.04 | no |
| 108 | `TestM3S22Boot1RunFiles` | `m3s22boot1_test.go` | 0.09 | 1.13 | 0.05 | no |
| 109 | `TestLanerunSetsUpTheLockInAFreshDirectory` | `lanerun_test.go` | 0.44 | 1.11 | 0.50 | no |
| 110 | `TestTestGateGivesEachPackage30Minutes` | `gates_test.go` | 0.23 | 1.10 | 0.06 | no |
| 111 | `TestS17CopilotLegKept` | `stageclose_test.go` | 0.29 | 1.04 | 0.16 | no |
| 112 | `TestScenarioIndexGateFailsWithoutIndex` | `scenarios_test.go` | 0.32 | 1.01 | 0.25 | no |
| 113 | `TestTraceGateFailsWithoutTool` | `gates_test.go` | 0.47 | 1.01 | 0.18 | no |
| 114 | `TestGuardedInputsResolveTheCommittedEditorWithoutAHostInstall` | `guardedrun_test.go` | 0.01 | 0.99 | 0.05 | no |
| 115 | `TestM4EntryCitesClosureCommits` | `m4entry_test.go` | 0.01 | 0.98 | 0.03 | no |
| 116 | `TestM3CloseAfterStatusLineCloses` | `m3close_test.go` | 0.18 | 0.95 | 0.20 | no |
| 117 | `TestPublishCommands` | `publishcmd_test.go` | 0.79 | 0.94 | 0.84 | no |
| 118 | `TestS32RunnerEntryRefusesBeforeAnyScenario` | `s32run_test.go` | 0.07 | 0.92 | 0.06 | no |
| 119 | `TestThroughVetStillFailsOnGofmt` | `through_test.go` | 0.56 | 0.92 | 0.39 | no |
| 120 | `TestTraceTestsSubcommand` | `tracetests_test.go` | 0.06 | 0.90 | 0.13 | no |
| 121 | `TestRCPreflightTempDirCleanup` | `rcpreflight_test.go` | 0.02 | 0.86 | 0.04 | no |
| 122 | `TestStageClosureExitCodes` | `stageclose_test.go` | 0.30 | 0.84 | 0.09 | no |
| 123 | `TestRehearseWithoutDshModuleFails` | `rehearse_test.go` | 0.25 | 0.83 | 0.35 | no |
| 124 | `TestStageClosureS18ExitCodes` | `stageclose_test.go` | 0.33 | 0.83 | 0.19 | no |
| 125 | `TestStageClosureS17ExitCodes` | `stageclose_test.go` | 0.19 | 0.81 | 0.08 | no |
| 126 | `TestScenarioIndexGateNamesUnindexedScenario` | `scenarios_test.go` | 0.43 | 0.78 | 0.40 | no |
| 127 | `TestM3EntryStatusOnlyGolden` | `m3entry_test.go` | 0.09 | 0.74 | 0.05 | no |
| 128 | `TestRehearseRefusesConfigWithDist` | `rehearse_test.go` | 0.96 | 0.73 | 0.41 | no |
| 129 | `TestAckProbeRecordsAndReadsBack` | `ackprobe_test.go` | 0.38 | 0.72 | 0.31 | no |
| 130 | `TestExecRunner` | `scenariorun_test.go` | 0.33 | 0.72 | 0.14 | no |
| 131 | `TestStageClosureS17Golden` | `stageclose_test.go` | 0.16 | 0.71 | 0.10 | no |
| 132 | `TestGuardedBatch357KeychainPreflightAndSecretScan` | `guardedrun_test.go` | 0.07 | 0.70 | 0.02 | no |
| 133 | `TestS48RunnerRecordsCandidateAndReferenceRunner` | `s48run_test.go` | 0.01 | 0.63 | 0.09 | no |
| 134 | `TestM5EvidenceLint` | `m5stage_test.go` | 0.03 | 0.61 | 0.01 | no |
| 135 | `TestPreflightSubcommand` | `scenarios_test.go` | 0.72 | 0.59 | 0.65 | no |
| 136 | `TestLanediagCountsASupervisorExit122OncePerRun` | `lanediag_test.go` | 0.02 | 0.58 | 0.01 | no |
| 137 | `TestEntryLiveAgreesWithRecords` | `entry_test.go` | 0.08 | 0.57 | 0.06 | no |
| 138 | `TestStageClosureS18Golden` | `stageclose_test.go` | 0.43 | 0.56 | 1.08 | no |
| 139 | `TestGuardedBuildInstallsTheEditorScript` | `guardedrun_test.go` | 0.00 | 0.53 | 0.01 | no |
| 140 | `TestInputsGitHubEnvKeepsRunnerOverrides` | `s17inputs_test.go` | 0.07 | 0.53 | 0.06 | no |
| 141 | `TestRCPreflightRunsInstalledCandidate` | `rcpreflight_test.go` | 0.01 | 0.52 | 0.01 | no |
| 142 | `TestStageClosureGolden` | `stageclose_test.go` | 0.27 | 0.51 | 0.07 | no |
| 143 | `TestS39RunnerRecordsPreflightFailure` | `s39run_test.go` | 0.01 | 0.50 | 0.10 | no |
| 144 | `TestGuardedRowNamesLegsNotRun` | `guardedrun_test.go` | 0.01 | 0.49 | 0.01 | no |
| 145 | `TestModcheckCommandNamesUnjustifiedCloudModule` | `modcheckcmd_test.go` | 0.03 | 0.48 | 0.02 | no |
| 146 | `TestS48ChatRowsRunOnlyTheReleaseCandidate` | `s48candidate_test.go` | 0.01 | 0.46 | 0.02 | no |
| 147 | `TestCCompilerPreflightNamesMissingCompiler` | `gates_test.go` | 0.55 | 0.45 | 0.25 | no |
| 148 | `TestS32RunnerMissingOwnerKeyFailsTheRow` | `s32run_test.go` | 0.01 | 0.44 | 0.02 | no |
| 149 | `TestGuardedM4EntryReadsTheStep` | `guardedrun_test.go` | 0.03 | 0.43 | 0.04 | no |
| 150 | `TestGuardedRows` | `guardedrun_test.go` | 0.01 | 0.43 | 0.01 | no |
| 151 | `TestGuardedStorage2RefusesReplayInputs` | `guarded_storage2_test.go` | 0.10 | 0.38 | 0.02 | no |
| 152 | `TestM4EntryUsage` | `m4entry_test.go` | 0.00 | 0.36 | 0.00 | no |
| 153 | `TestLaneLockBusyGivesUpAtTheWait` | `lanelock_test.go` | 0.31 | 0.35 | 0.37 | no |
| 154 | `TestSnapshotVersion` | `rehearse_test.go` | 0.07 | 0.34 | 0.13 | no |
| 155 | `TestAckProbeReleasesAnOpenConnection` | `ackprobe_test.go` | 0.30 | 0.33 | 0.30 | no |
| 156 | `TestVetBaselineRoundTrip` | `vetbaseline_test.go` | 0.06 | 0.32 | 0.07 | no |
| 157 | `TestS32ChromeFloorIsTheBrowserFloor` | `s32run_test.go` | 0.01 | 0.29 | 0.02 | no |
| 158 | `TestM5ReadyReportsBuiltNotDone` | `m5stage_test.go` | 0.00 | 0.27 | 0.00 | no |
| 159 | `TestM3S22Webapp5LiveRows` | `m3s22webapp5_test.go` | 0.09 | 0.26 | 0.01 | no |
| 160 | `TestFloorErrorsNameBothVersions` | `toolchain_test.go` | 0.09 | 0.25 | 0.08 | no |
| 161 | `TestM5RecordsAndReadyOnSkeletons` | `m5stage_test.go` | 0.02 | 0.25 | 0.02 | no |
| 162 | `TestSandbox7RecordReadsTheScenarioDetailReport` | `policytext_test.go` | 0.00 | 0.24 | 0.00 | no |
| 163 | `TestRecordsCreated` | `stageclose_test.go` | 0.15 | 0.23 | 0.13 | no |
| 164 | `TestS18JobRunsVariantsThroughVariantRun` | `scenariorun_test.go` | 0.02 | 0.20 | 0.00 | no |
| 165 | `TestInputsFilesNameNoModelKey` | `s17inputs_test.go` | 0.03 | 0.15 | 0.01 | no |
| 166 | `TestS17JobIsDispatchOnly` | `s17inputs_test.go` | 0.00 | 0.14 | 0.00 | no |
| 167 | `TestReadChecksumsRejectsMalformedLines` | `rehearse_test.go` | 0.12 | 0.11 | 0.08 | no |
| 168 | `TestSelfGateSetsItsVariableForItsGoTestOnly` | `selfgate_test.go` | 0.02 | 0.10 | 0.02 | no |
| 169 | `TestGoReleaserDshConfig` | `rehearse_test.go` | 0.02 | 0.09 | 0.08 | no |
| 170 | `TestLaneLockSetsItselfUpInAFreshDirectory` | `lanelock_test.go` | 0.00 | 0.09 | 0.02 | no |
| 171 | `TestS18EveryVariantHasARow` | `stageclose_test.go` | 0.10 | 0.09 | 0.04 | no |
| 172 | `TestRehearsalBinary` | `scenariorun_test.go` | 0.03 | 0.08 | 0.03 | no |
| 173 | `TestStageClosureUsage` | `stageclose_test.go` | 0.01 | 0.08 | 0.01 | no |
| 174 | `TestLanerunLockSetUpFailureStartsNothing` | `lanerun_test.go` | 0.02 | 0.07 | 0.03 | no |
| 175 | `TestM3EntryLiveAgreesWithRecords` | `m3entry_test.go` | 0.10 | 0.06 | 0.02 | no |
| 176 | `TestM5EntryWaitsForDHS48` | `m5stage_test.go` | 0.02 | 0.06 | 0.03 | no |
| 177 | `TestScenariosSubcommandUsage` | `scenariorun_test.go` | 0.06 | 0.06 | 0.06 | no |
| 178 | `TestGuardedPreflightGatesStorage1` | `guardedrun_test.go` | 0.05 | 0.05 | 0.08 | no |
| 179 | `TestLaneLockSetUpErrorsAreNotRetried` | `lanelock_test.go` | 0.00 | 0.05 | 0.00 | no |
| 180 | `TestS48RecordShellRowsAndChecklist` | `s48run_test.go` | 0.00 | 0.05 | 0.00 | no |
| 181 | `TestM3S22ClosureLiveRecord` | `m3s22close_test.go` | 0.01 SKIP | 0.03 SKIP | 0.01 SKIP | no; skips: Stage 5.12 open |
| 182 | `TestS39AcceptanceCommandSelectsRows` | `s39run_test.go` | 0.00 | 0.03 | 0.00 | no |
| 183 | `TestS39WorkflowRows` | `s39run_test.go` | 0.00 | 0.03 | 0.00 | no |
| 184 | `TestGuardedScenariosFindTheDriverOnPath` | `guardedrun_test.go` | 0.00 | 0.02 | 0.00 | no |
| 185 | `TestM3ReadyBuiltLiveRecordS21` | `m3s21close_test.go` | 0.00 | 0.02 | 0.00 | no |
| 186 | `TestM3S22Boot1LiveRows` | `m3s22boot1_test.go` | 0.05 | 0.02 | 0.01 | no |
| 187 | `TestSubcommandUsageErrors` | `scenarios_test.go` | 0.00 | 0.02 | 0.00 | no |
| 188 | `TestGuardedBatch279PreflightAndACL` | `guardedrun_test.go` | 0.01 | 0.01 | 0.01 | no |
| 189 | `TestGuardedBatch283PreflightAndRemoteListing` | `guardedrun_test.go` | 0.00 | 0.01 | 0.00 | no |
| 190 | `TestHarnessJobRunsTheGateOnTwoSystems` | `scenarios_test.go` | 0.01 | 0.01 | 0.01 | no |
| 191 | `TestM3ReadyBuiltLiveRecordS20` | `m3close_test.go` | 0.00 | 0.01 | 0.00 | no |
| 192 | `TestPolicyTextFixtureRecordIsProduced` | `policytext_test.go` | 0.00 | 0.01 | 0.00 | no |
| 193 | `TestRecordLiveS17` | `stageclose_test.go` | 0.00 | 0.01 | 0.02 | no |
| 194 | `TestRecordLiveS18` | `stageclose_test.go` | 0.01 | 0.01 | 0.01 | no |
| 195 | `TestRecordsLive` | `stageclose_test.go` | 0.01 | 0.01 | 0.01 | no |
| 196 | `TestRequireSubcommand` | `scenarios_test.go` | 0.01 | 0.01 | 0.01 | no |
| 197 | `TestS17JobIsKeylessAndSelfHosted` | `scenarios_test.go` | 0.04 | 0.01 | 0.01 | no |
| 198 | `TestS32ServiceProbe` | `s32run_test.go` | 0.01 | 0.01 | 0.01 | no |
| 199 | `TestThroughRefusedWithEvidence` | `through_test.go` | 0.00 | 0.01 | 0.00 | no |
| 200 | `TestThroughUnknownGateExits2` | `through_test.go` | 0.00 | 0.01 | 0.00 | no |
| 201 | `TestAcceptanceIndexLiveM2Keys` | `stageclose_test.go` | 0.00 | 0.00 | 0.00 | no |
| 202 | `TestAckProbeHelperProcess` | `ackprobe_test.go` | 0.00 | 0.00 | 0.00 | no |
| 203 | `TestAckProbeUsage` | `ackprobe_test.go` | 0.00 | 0.00 | 0.00 | no |
| 204 | `TestBudgetEnv` | `gates_test.go` | 0.00 | 0.00 | 0.00 | no |
| 205 | `TestBudgetEnvMeasuresOnTheRunnerTemp` | `gates_test.go` | 0.00 | 0.00 | 0.00 | no |
| 206 | `TestCgoPackagesNamesThePackage` | `gates_test.go` | 0.00 | 0.00 | 0.00 | no |
| 207 | `TestCheckFloorEdges` | `coverage_test.go` | 0.00 | 0.00 | 0.00 | no |
| 208 | `TestCloudPackagesNamesVendorPaths` | `gates_test.go` | 0.00 | 0.00 | 0.00 | no |
| 209 | `TestCoverageDebt` | `coverage_test.go` | 0.00 | 0.00 | 0.00 | no |
| 210 | `TestCoverageDebtEntriesArePinsUnderTheFloor` | `coverage_test.go` | 0.00 | 0.00 | 0.00 | no |
| 211 | `TestCoverageDebtPerPlatform` | `coverage_test.go` | 0.00 | 0.00 | 0.00 | no |
| 212 | `TestCoverageDeduplicatesAcrossPackagesAndKeepsEachPackage` | `coverage_test.go` | 0.00 | 0.00 | 0.00 | no |
| 213 | `TestCoverageFloorOverMergedProfiles` | `coverage_test.go` | 0.00 | 0.00 | 0.00 | no |
| 214 | `TestCoverageMergesChildProcesses` | `gates_test.go` | 0.00 SKIP | 0.00 SKIP | 25.78 | Stage 1.4 |
| 215 | `TestCrossCompileBuildsSixTargets` | `gates_test.go` | 0.00 SKIP | 0.00 SKIP | 141.48 | Stage 1.4 |
| 216 | `TestCrossCompileEnvironments` | `gates_test.go` | 0.00 | 0.00 | 0.00 | no |
| 217 | `TestCrossCompileRejectsAHiddenCgoDependency` | `gates_test.go` | 0.00 SKIP | 0.00 SKIP | 9.65 | Stage 1.4 |
| 218 | `TestEntryNamesEveryMissingInput` | `entry_test.go` | 0.00 | 0.00 | 0.00 | no |
| 219 | `TestFileURL` | `linters_test.go` | 0.00 | 0.00 | 0.00 | no |
| 220 | `TestGateListIsFixed` | `runner_test.go` | 0.00 | 0.00 | 0.00 | no |
| 221 | `TestGatesThroughIsAPrefixOfTheFixedList` | `through_test.go` | 0.00 | 0.00 | 0.00 | no |
| 222 | `TestGofmtSkipsTestdataAndNestedModules` | `gates_test.go` | 0.00 | 0.00 | 0.00 | no |
| 223 | `TestGuardedBatch439RequiresUISET4OnWSLOnly` | `guardedrun_test.go` | 0.00 | 0.00 | 0.00 | no |
| 224 | `TestGuardedBatch467StandardUserCleanMachine` | `guardedrun_test.go` | 0.00 | 0.00 | 0.00 | no |
| 225 | `TestGuardedBatchRowsExcludeMacOS` | `guardedrun_test.go` | 0.00 | 0.00 | 0.00 | no |
| 226 | `TestGuardedBatchUsage` | `guardedrun_test.go` | 0.00 | 0.00 | 0.00 | no |
| 227 | `TestGuardedEntryGateReadsStory` | `guardedrun_test.go` | 0.00 | 0.00 | 0.00 | no |
| 228 | `TestGuardedEvidenceLines` | `guardedrun_test.go` | 0.00 | 0.00 | 0.00 | no |
| 229 | `TestGuardedUsage` | `guardedrun_test.go` | 0.00 | 0.00 | 0.00 | no |
| 230 | `TestLanediagEnvHelperProcess` | `lanediag_test.go` | 0.00 SKIP | 0.00 SKIP | 0.00 SKIP | no; skips as a helper process |
| 231 | `TestLanediagMergesBothLanerunLogs` | `lanediag_test.go` | 0.00 | 0.00 | 0.00 | no |
| 232 | `TestLanediagRunsAWSLDiagnosisUnderBothLanerun` | `lanediag_test.go` | 0.00 SKIP | 0.00 SKIP | 0.00 SKIP | no; skips: runs on the WSL lane |
| 233 | `TestLanediagWSLDiagnosisCommand` | `lanediag_test.go` | 0.00 | 0.00 | 0.00 | no |
| 234 | `TestLanediagWSLDiagnosisNeedsBothLogs` | `lanediag_test.go` | 0.00 | 0.00 | 0.00 | no |
| 235 | `TestLanerunHelperProcess` | `lanerun_test.go` | 0.00 SKIP | 0.00 SKIP | 0.00 SKIP | no; skips as a helper process |
| 236 | `TestLayerTaggedTestsAreExcludedFromDefaultGate` | `gates_test.go` | 0.00 SKIP | 0.00 SKIP | 16.96 | Stage 1.4 |
| 237 | `TestM3ReadyBuiltLiveRecordS19` | `m3close_test.go` | 0.00 | 0.00 | 0.00 | no |
| 238 | `TestM3S20RecordOracleOverFixture` | `m3close_test.go` | 0.00 | 0.00 | 0.00 | no |
| 239 | `TestM3S22Boot1RowOracle` | `m3s22boot1_test.go` | 0.00 | 0.00 | 0.00 | no |
| 240 | `TestM3S22Step12RowOracle` | `m3s22step12_test.go` | 0.00 | 0.00 | 0.00 | no |
| 241 | `TestM3S22Webapp5RowOracle` | `m3s22webapp5_test.go` | 0.00 | 0.00 | 0.00 | no |
| 242 | `TestM5StoryEntryIsDHS48Closed` | `m5stage_test.go` | 0.00 | 0.00 | 0.00 | no |
| 243 | `TestModelKeyRefsFindsSeededKeys` | `scenarios_test.go` | 0.00 | 0.00 | 0.00 | no |
| 244 | `TestModulesGateNamesRM4` | `modules_gate_test.go` | 0.00 SKIP | 0.00 SKIP | 23.68 | Stage 1.4 |
| 245 | `TestModulesGatePassesOnRepository` | `modules_gate_test.go` | 0.00 SKIP | 0.00 SKIP | 418.70 | Stage 1.4 |
| 246 | `TestNoExemptionFileIsHonoured` | `gates_test.go` | 0.00 SKIP | 0.00 SKIP | 17.95 | Stage 1.4 |
| 247 | `TestOfPackagesKeepsTheListedPackages` | `coverage_test.go` | 0.00 | 0.00 | 0.00 | no |
| 248 | `TestParsePackageResultsTakesTheSeedAndTimeoutOfEachPackage` | `lanediag_test.go` | 0.00 | 0.00 | 0.00 | no |
| 249 | `TestParseProfileRejectsGarbage` | `coverage_test.go` | 0.00 | 0.00 | 0.00 | no |
| 250 | `TestParseVetOutput` | `vetbaseline_test.go` | 0.00 | 0.00 | 0.00 | no |
| 251 | `TestPhasesOrderDHS17` | `scenariorun_test.go` | 0.00 | 0.00 | 0.00 | no |
| 252 | `TestPhasesOrderDHS18` | `scenariorun_test.go` | 0.00 | 0.00 | 0.00 | no |
| 253 | `TestProbeEnvRemovesCredentials` | `scenariorun_test.go` | 0.00 | 0.00 | 0.00 | no |
| 254 | `TestRaceUnavailableFailsTheTestGate` | `gates_test.go` | 0.00 | 0.00 | 0.00 | no |
| 255 | `TestRecordedLegs` | `scenariorun_test.go` | 0.00 | 0.00 | 0.00 | no |
| 256 | `TestRehearseReplaySeam` | `rehearse_test.go` | 0.00 | 0.00 | 0.00 | no |
| 257 | `TestRehearseSnapshotSixArchives` | `rehearse_test.go` | 0.00 SKIP | 0.00 SKIP | 32.11 | Stage 1.4 |
| 258 | `TestRequireDHS17Golden` | `scenarios_test.go` | 0.00 | 0.00 | 0.00 | no |
| 259 | `TestRequireM5Unauthored` | `scenarios_test.go` | 0.00 | 0.00 | 0.00 | no |
| 260 | `TestRequireSelfGateSkipsOutsideTheSelfGate` | `selfgate_test.go` | 0.00 | 0.00 | 0.00 | no |
| 261 | `TestRunDoesNotStartAGateAfterCancellation` | `runner_test.go` | 0.00 | 0.00 | 0.00 | no |
| 262 | `TestRunKeepGoingPassesLikeRun` | `runner_test.go` | 0.00 | 0.00 | 0.00 | no |
| 263 | `TestRunKeepGoingRunsEveryGateAfterAFailure` | `runner_test.go` | 0.00 | 0.00 | 0.00 | no |
| 264 | `TestRunKeepGoingStopsWhenCancelled` | `runner_test.go` | 0.00 | 0.00 | 0.00 | no |
| 265 | `TestRunPassesEveryGateInOrder` | `runner_test.go` | 0.00 | 0.00 | 0.00 | no |
| 266 | `TestRunStopsAtFirstFailingGate` | `runner_test.go` | 0.00 | 0.00 | 0.00 | no |
| 267 | `TestS32SystemProxyPreflight` | `s32run_test.go` | 0.00 | 0.00 | 0.00 | no |
| 268 | `TestS32WorkflowRows` | `s32run_test.go` | 0.00 | 0.00 | 0.00 | no |
| 269 | `TestS39CleanVMTargetBesideControllerGo` | `s39run_test.go` | 0.00 | 0.00 | 0.01 | no |
| 270 | `TestS39RecordShapeAndRows` | `s39run_test.go` | 0.00 | 0.00 | 0.00 | no |
| 271 | `TestS48AcceptanceCommandSelectsChatRows` | `s48run_test.go` | 0.00 | 0.00 | 0.00 | no |
| 272 | `TestS48AcceptanceCommandSelectsStep` | `s48run_test.go` | 0.00 | 0.00 | 0.01 | no |
| 273 | `TestS48IdentityComesFromThePassingCheck` | `s48run_test.go` | 0.00 | 0.00 | 0.00 | no |
| 274 | `TestS48RecordHasChatRunnerRows` | `s48run_test.go` | 0.00 | 0.00 | 0.00 | no |
| 275 | `TestS48RowResult` | `s48run_test.go` | 0.00 | 0.00 | 0.00 | no |
| 276 | `TestS48RunnerAdmitsItsOwnStageRequirement` | `s48run_test.go` | 0.00 SKIP | 0.00 SKIP | 2.82 | Stage 1.4 |
| 277 | `TestS48RunnerRecordsPreflightFailure` | `s48run_test.go` | 0.00 | 0.00 | 0.00 | no |
| 278 | `TestScenarioGatesRunThePlan` | `scenariorun_test.go` | 0.00 SKIP | 0.00 SKIP | 3.94 | Stage 1.4 |
| 279 | `TestScenarioGatesS17OrderAndRecordedLeg` | `scenariorun_test.go` | 0.00 SKIP | 0.00 SKIP | 5.66 | Stage 1.4 |
| 280 | `TestScenarioVerdict` | `scenariorun_test.go` | 0.00 | 0.00 | 0.00 | no |
| 281 | `TestSeededViolationFailsNamedGate` | `gates_test.go` | 0.00 SKIP | 0.00 SKIP | 59.67 | Stage 1.4 |
| 282 | `TestSynctestTimerFinishesWithoutRealWaiting` | `virtualtime_test.go` | 0.00 | 0.00 | 0.00 | no |
| 283 | `TestTestGatePrintsPassingPackageDurations` | `gates_test.go` | 0.00 | 0.00 | 0.00 | no |
| 284 | `TestTraceGateRunsTraceTests` | `tracetests_test.go` | 0.00 SKIP | 0.00 SKIP | 3.87 | Stage 1.4 |
| 285 | `TestVariantRunS18Handoff` | `scenariorun_test.go` | 0.00 SKIP | 0.00 SKIP | 9.18 | Stage 1.4 |
| 286 | `TestVariantRunUsage` | `scenariorun_test.go` | 0.00 | 0.00 | 0.00 | no |
| 287 | `TestVetBaselineCheck` | `vetbaseline_test.go` | 0.00 | 0.00 | 0.00 | no |
| 288 | `TestVetBaselineShrinkNeverGrows` | `vetbaseline_test.go` | 0.00 | 0.00 | 0.00 | no |
| 289 | `TestVetGateHonoursTheBaselineOnlyForKnownFindings` | `vetbaseline_test.go` | 0.00 SKIP | 0.00 SKIP | 24.41 | Stage 1.4 |

#### Scenarios on the final evidence commit

P-65 says which commit the scenarios prove. Iteration 15 reported the gap, and plan revision #725 settled it:

- **Scenario commit X.** All three scenarios (P-52, 4a/4b and the self gate) run on one commit X, the pushed branch
  head when a try gets the lane lock. Results from different commits are never combined. This file names X as
  "the commit measured".
- **Results commits.** The results go into commits that change only this file. The first of them that holds all three
  results is the **final evidence commit** Z (P-1). The lanes run on Z, and their records go into a records-only commit
  after it (P-1, P-57).
- **Chain.** Every commit of `git rev-list --first-parent X..Z` is one of two cases:
  - (i) a single-parent commit whose `git diff --name-only <c>~1 <c>` lists exactly this file;
  - (ii) a clean Forge merge of `main` whose tree equals `git merge-tree --write-tree <parent 1> <parent 2>` (P-57).

  The PR description lists each commit with its case. For a merge it gives both parents, its tree and the
  `merge-tree` output. Any other commit in X..Z voids the runs, and all three are taken again on a new X. The PR is the
  draft #757, which this stage's agent opened in iteration 22 under P-87 (1). Its body holds the *Scenario commit and
  chain X..Z (P-65)* and *Lock refusals (P-64)* blocks, checked with `gh pr view` (P-87 (2)).
- **Applied.** The `976c73ee` runs below are not passing runs of all three scenarios: P-52 and 4b failed. So
  `6f3549ee` is not Z, and all three runs are taken again on a new X.
- **X is `ec9b36eaec22084479e5c573aeb7e15bcb90e070`** (Forge's iteration 22 commit, the pushed head when run D's waiter
  found the lock free at 03:26:25Z on 2026-12-16). It is the commit measured for all three scenarios. Both checks hold:
  - since P-70 (3), X holds Stage 3.12's squash commit: `git merge-base --is-ancestor 3c1706b6 ec9b36ea` exits 0.
    `3c1706b6` is `[impl] Operator Test Gate Commit on Main (#746)`, found with
    `git log origin/main --fixed-strings --grep '[impl] Operator Test Gate Commit on Main'`;
  - X's tested source is `main`'s plus this stage's guards. For the `main` parent M = `976ff580` of the branch's latest
    Forge merge at or before X (`9fd553fb`), `git diff --shortstat 976ff580 ec9b36ea -- tools src` is 10 files,
    24 insertions, and every line is `+	requireSelfGate(t)`. `0ae24709` is not a baseline for this check, because
    `main` changed `tools/` after it.
  - `ec9b36ea` has the single parent `9fd553fb`, and `git diff --name-only 9fd553fb ec9b36ea` prints only this file.
- **Z is `8f5b58ff7c1219bac5aabdc4bc4686dfdb8b81b1`**, the commit after X that first holds all three results of run D
  (Forge's second commit of iteration 22). It has the single parent `24c932c0`, `git diff --name-only 24c932c0 8f5b58ff`
  prints only this file, and `git merge-base --is-ancestor 3c1706b6 8f5b58ff` exits 0.
  `git rev-list --first-parent ec9b36ea..8f5b58ff` is:
  - `24c932c0ac9fcdc4cb513f554b510e8d30902306`, case (ii). It is Forge's merge of `main` `f911eb56` (#765, which
    changes only `implementation-plan.md`), with parent 1 `ec9b36ea` and parent 2 `f911eb56`, which is on
    `origin/main`. Its tree is `f4234c2356ab86996a7949a05eb338128ddb4ad2`, and
    `git merge-tree --write-tree ec9b36ea f911eb56` prints the same tree;
  - `8f5b58ff`, Z itself, case (i).

  The PR description lists both. The lanes ran on Z (*Lanes on Z* below).
- Earlier tries: `411e4cfc` and `c714e41b` do not hold `3c1706b6`, so under P-70 (3) they are not X's.
  `07c88e0c`, Forge's merge of `main` that brought `3c1706b6` in, met both checks with the three guards of that time:
  `git diff --shortstat 07c88e0c^2 07c88e0c -- tools src` is 2 files, 3 insertions, and the two helper files are
  renamed to `media_computer_use_dsh_test.go` and `media_computer_use_grant_test.go`. The further guards of
  iterations 19 (six), 20 (14) and 21 (one) change `tools/`, so the next X is a head after them.
- Each refused try adds a `lockbusy` log under `runs/` (P-64 (1)). That commit is not case (i), so the refused head
  cannot be X, and the next try uses the pushed head after that commit.

Attempts that do not count:

- `27c4c7ae`: the runner (pid 99460) ended while `lanerun` was still waiting for the lock, before any command ran. Its
  worktree was removed, and `s39-27c4c7a-final.done` marks it as superseded.
- `976c73ee` (runner `E:\work\lanes\s39-976c73e-final.ps1`, logs `s39-976c73e-*`): these runs do not count, for two
  reasons:
  - P-52 and 4b failed on `976c73ee` (table below), so under P-65 they are not passing runs of all three scenarios,
    and `6f3549ee` is not the final evidence commit. All three are taken again on a new X.
  - Nothing ran under the lane lock, so neither lane is a P-1 record (P-62 (B1)). The scenario commands ran
    at the same time as this stage's own WSL lane.

  The results are recorded as observations:

  | Command on `976c73ee` | Root package line | Exit | Wall |
  | --- | --- | --- | --- |
  | 2, P-52 | `FAIL` 1628.434 s: `TestLanediagKeepsAnOrderDependentDeadlockOwn` (148.10 s), `lanediag_test.go:927`; the other 11 packages `ok` | 1 | 1673 s |
  | 4a, 18 names, unset, no `-timeout` (600 s default) | `ok` 0.124 s; 18 `--- SKIP` naming `DSH_GATE_SELF` | 0 | 5.5 s |
  | 4b, 18 names, `DSH_GATE_SELF=1`, `-timeout 120m` | `FAIL` 3639.688 s; 17 `--- PASS`, no `--- SKIP`, no timeout panic; `TestModulesGatePassesOnRepository` `--- FAIL` (1235.45 s) on `FAIL tools/hugo: go mod verify`, `read C:\Users\...\go\pkg\mod\...: Insufficient system resources exist to complete the requested service.` | 1 | 3649 s |
  | 3, self gate, `-timeout 110m` | `ok` 1940.925 s, at most 4400 s; the other 11 packages `ok` | 0 | 1970 s |

  - The WSL lane, `lanerun` without `--lock`, ended `exit: 120`:
    - That is lanerun's set-up exit, after `tree-state error: rename /home/dsh/.cache/dsh-lanes/tree-state.tmp ...: no such file or directory`.
    - Gates 1 to 5 passed: gofmt, vet in 53.299 s, staticcheck, modules and test.
    - The record stops inside gate 6 (coverage), with no `exit:` or `sha256:` line.
  - The Windows lane ran `win.ps1` directly, without `lanerun`:
    - It passed gofmt in 1.383 s, vet in 6m34.274s, staticcheck and modules.
    - Its `test` gate failed with `TestPreflightVersionFloorAndStartTimeout` (`src/harness/internal/testkit/browser`)
      only (record line 482).
    - Its `coverage` gate (gate 6/14) then failed `TestLogOnlyChangesSurviveHolderKilledMidApply`
      (`src/harness/internal/session`) in the coverage build's test run (record lines 483 and 911 to 913). Both are
      outside this stage's diff.
    - It was running without the lock next to another stage's locked lane, so iteration 14 stopped its process tree
      at gate 6/14 (2026-12-14T09:12Z). The record has no `exit:` or `sha256:` line.
  - An earlier Windows try on `976c73ee` (runner pid 54508, 05:32Z) used `lanerun` without `--lock`. It stopped at
    set-up with `lanerun without --lock runs only inside a Linux distribution` (exit 120) before `win.ps1` started.
    It wrote no gate record, so it is not a run.
  - Both runs are interrupted: neither ran under the lock (P-62 (B1)), and neither record is sealed. Each is attempt 1
    of 3 of its lane on `976c73ee` (P-62 (B3)). There is no second attempt, because `976c73ee` is not this stage's
    final evidence commit (P-65).
  - P-62 (B1) and (B6) require each interrupted run's files to be committed together, byte for byte, under their own
    names, in `docs/stories/harness-DSH-M1/evidence/runs/interrupted/`:

    | File in `runs/interrupted/` | Run | Bytes | sha256 (first 16) |
    | --- | --- | --- | --- |
    | `win-976c73e-20261214T0736Z.txt` | Windows gate record, cut at gate 6/14 | 115288 | `CCF2709FC40DCC11` |
    | `wsl-976c73e-20261214T0532Z.txt` | WSL gate record, cut inside gate 6 | 155800 | `FF7D6C30E0CFB180` |
    | `lanerun-wsl-s39-976c73e.txt` | WSL `lanerun` log (`exit 120`, its own `sha256:` `8c257c6a...`) | 439 | `010C64E5D769CBEF` |

  - The two gate records are the copies kept when their worktree and WSL clone were removed; each copy has the
    original's last write time. The `lanerun` log is copied from its original in the WSL home (`~/src`). Its runner
    gave it this name, which carries no stamp.
  - The Windows run had no `lanerun` log, and the WSL run reached no rehearsal record. Neither run left any other
    file.

Forge's build gate (`go -C tools/harness-gate run . --root ../.. --through vet`) was stopped at its 20-minute limit in
iterations 12 and 13. Neither run reported a compile error or a vet finding. The iteration 13 gate ended at
09:04Z, while the unlocked Windows lane above was running on the same machine. This is historical and bound to its
commits:

- The Windows and the WSL lane records of `976c73ee` both pass gofmt and vet. That holds for `976c73ee` only.
- At `411e4cfc` (iteration 14), `tools/` was unchanged since `976c73ee`, and `src/` differed only in `main`'s e2e
  importer test from #717 (`git diff --stat 976c73ee 411e4cfc -- src tools`: 1 file). That no longer holds at
  `8273ae3a`: `main`'s later merges, #723 among them, change 53 files under `src/`. So the `976c73ee` records are not
  evidence for any later commit.
- Forge's own build gate passed in iteration 14 and in iteration 16, where the test stage failed. The scenario runner
  declares `holdsMachine`, so Forge's gates for the next commit wait for it and do not share the machine with it.

Scenario runs. The runner is `E:\work\lanes\s39-<sha7>-scen-runner.ps1` and its progress log `s39-<sha7>-watch.log`.
The results go to `s39-<sha7>-forge.log`, `-guarded-unset.log`, `-guarded-self.log` and `-self.log`.

- The runner uses a fresh clean worktree, 16 cores and go1.27.5. It runs everything inside one
  `harness-gate lanerun --lock C:\ProgramData\dsh-lanes\lanes.lock --wait 0s --hold 175m`.
- A busy lock starts nothing. The runner names the log `s39-<sha7>-lockbusy-<stamp>.txt`, and it is committed byte for
  byte as `docs/stories/harness-DSH-M1/evidence/runs/lockbusy-scenarios-<sha7>-<stamp>.txt` (P-62 (B2)). The name does
  not match the `lanediag` and `laneAttempts` file patterns, so it is never counted as a lane attempt. After a refusal,
  the runner finds the holder and declares its pid in `.forge/waiting.json` (P-64 (1), (2)).
- First try, 2026-12-14T09:18Z (runner pid 65876, head `411e4cfc`): refused. `lanerun` exited 121 at once. Its log
  `s39-411e4cf-lockbusy-20261214T0918Z.txt` reads `not acquired within 0s` (trailer sha256 `a07b4e00...`). Another
  stage's Windows lane held the lock (`lanerun-win-b153d09-20261214T0839Z.txt`, pid 99972, `--hold 240m`). No command
  ran, and the runner removed its worktree and `lanerun` binary. This refusal predates P-64, so it starts no span and
  counts for nothing (P-64 (4)).
- Second try, 2026-12-14T13:08:20Z (runner pid 74864, head `c714e41b`): refused, exit 121, nothing ran, and the
  worktree was removed. It is a held refusal (P-64 (2)), 1 of 6, and its stamp starts the 1440-minute span.
  The holder was found as P-64 (1) says.

  | Log in `runs/` | Holder pid | Holder `--log` | Created (UTC) | Acquired | `--hold` | Hold end (UTC) | Kind |
  | --- | --- | --- | --- | --- | --- | --- | --- |
  | `lockbusy-scenarios-411e4cf-20261214T0918Z.txt` | 99972 | `E:\work\lanes\lanerun-win-b153d09-20261214T0839Z.txt` | 08:39Z | -- | 240m | about 12:39Z | before P-64, not counted |
  | `lockbusy-scenarios-c714e41-20261214T1308Z.txt` | 59532 | `E:\work\lanes\lanerun-win-c66ec89-20261214T1307Z.txt` (Stage 5.11's Windows lane) | 13:07:58Z | after 0.0 s | 240m | 17:07:58Z | held (P-64 (2)), declared |
  | `lockbusy-scenarios-07c88e0-20261215T1841Z.txt` | 81836 | `E:\work\lanes\lanerun-win-e6e2c95-20261215T1841Z.txt` (Stage 5.11's Windows lane of `e6e2c95`) | 18:41:39Z | after 0.0 s | 240m (`hold 4h0m0s`) | 22:41:39Z | held (P-64 (2)), declared; 1 of 6 for `07c88e0c` |

  All three logs are 155 bytes, LF only, with file sha256 `DCB9E003AF7F6214...`. They are identical, because a
  refusal writes the same three lines each time.
- The holder declared for the second try, pid 59532, ended at 14:24:33Z (`lanerun: exit 1`, its `sha256:` line
  `b978433a...`), before its hold end. The lock was free at 18:02Z.
- Iteration 17 (18:02Z) started no try, because P-52 could not pass on any head that carried `main`'s `src/` as of
  `8f6d14f6` (#723). Forge's test gate on `8273ae3a` (iteration 16) and a focused run in this stage's worktree both
  failed the same way, outside this stage's diff:
  - Root package: `TestPreflightSubcommand`'s three cases exit 2 with `harness-gate preflight:
    src/harness/internal/testkit/scenarios/media_computer_use_dsh_scenario_test.go: no //dsh:scenario directive names
    the scenario this file authors`, and the same error for `media_computer_use_grant_scenario_test.go`.
  - `./variants`: `TestWorkflowBindsEveryVariantInput`, `TestVariantInputsPinned` and `TestInputsCoverTheTestBodies`
    fail on the same error (`inputs_test.go:72`, `:155`, `:207`).
  - #723 added both files. They hold only helpers (`media5Host`, `media5Grants` and others) and no `//dsh:scenario`
    test, and `acceptance.ScanScenarios` reads every `*_scenario_test.go` as a scenario file. That is the defect P-40
    describes for `browser_scenario_test.go`. Iteration 17 reported it as a plan gap. P-70 (plan revision #730,
    2026-12-14) settled it: Stage 3.12 renames both files, and Stage 3.9 takes X on a head holding Stage
    3.12's squash commit. This stage changed no file under `src/harness/internal/testkit/scenarios/` or
    `tools/harness-gate/acceptance/`.
- Third try, 2026-12-15T18:41:49Z (runner pid 40304, affinity `0xFFFF`, head `07c88e0c`, which holds `3c1706b6`):
  refused, exit 121, nothing ran, and the runner removed its worktree and `lanerun` binary. The holder is Stage 5.11's
  Windows lane, which took the lock 10 s earlier. It was found as P-64 (1) says: the only live `lanerun` with
  `dsh-lanes\lanes.lock`, whose `--log` holds `acquired after 0.0 s`, `hold 4h0m0s` and no `lanerun: exit`. It is
  declared in `.forge/waiting.json` (P-64 (2)). This is the first held refusal of `07c88e0c`, so its stamp starts that
  commit's 1440-minute span (P-64 (4)). The `c714e41b` span is closed, because `c714e41b` is not an X under P-70 (3).
- The holder declared for the third try, pid 81836, has ended: its log ends `lanerun: killed at hold deadline 4h0m0s`
  (its `sha256:` line `7fd347f1...`), last written 22:41:39Z. Its refusal no longer explains a hold.
- Iteration 20 (2026-12-15, from 22:59Z) started no try. Its head changes `tools/` (the 14 guards above), so it
  cannot be X. The lock was held again at 22:43:03Z by pid 55960, a WSL lane of `f96998b`
  (`E:\work\lanes\lanerun-wsl-f96998b-20261215T2243Z.txt`: `acquired after 0.0 s`, `hold 4h0m0s`, no `lanerun:` end
  line at 23:05Z), so its hold ends at about 02:43Z on 2026-12-16. It is declared in `.forge/waiting.json` so that the
  next try starts after it. No try was refused, so no `lockbusy` log was written.
- Pid 55960 has ended: its log ends `lanerun: exit 1` (its `sha256:` line `84272beb...`), so it no longer holds the
  lock. Iteration 21 (2026-12-16, from 00:00Z) found the lock held again: pid 43112 took it at 23:41:05Z on
  2026-12-15, a Windows lane of `f96998b` (`E:\work\lanes\lanerun-win-f96998b-20261215T2341Z.txt`: `acquired after
  0.0 s`, `hold 4h0m0s`, no `lanerun:` end line), so its hold ends at about 03:41Z. Iteration 21 guards rank 26, so its
  head changes `tools/` and cannot be X. It started no try, wrote no `lockbusy` log, and declares pid 43112 in
  `.forge/waiting.json`.
- Iteration 22 (2026-12-16, from 03:05Z). Forge merged `main` (`976ff580`) into the branch as `9fd553fb`, and that is
  the pushed head. It meets both X checks:
  - `git merge-base --is-ancestor 3c1706b6 9fd553fb` exits 0;
  - `git diff --shortstat 9fd553fb^2 9fd553fb -- tools src` is 10 files, 24 insertions, and every one is a
    `requireSelfGate(t)` line;
  - it is a clean Forge merge: `git merge-tree --write-tree 9fd553fb^1 9fd553fb^2` prints `5f96961c...`, which is its
    tree.

  Pid 43112 still held the lock at 03:05Z, with no `lanerun:` end line. So no try was made, and no `lockbusy` log was
  written. Instead, a detached waiter starts the scenario runner once the lock is free:
  - The waiter is `E:\work\lanes\s39-i22-waiter.ps1`, pid 86216, logging to `s39-i22-waiter.log`.
  - It polls every 30 s until no `lanerun` process names `dsh-lanes\lanes.lock`, with a start deadline of 04:45Z.
  - It then picks X:
    - the pushed head, if it descends from `9fd553fb`, has the same `tools/` and `src/`, and every first-parent commit
      after `9fd553fb` is case (i) or (ii);
    - otherwise `9fd553fb`.
  - It starts `s39-i21-scen-runner.ps1 -Sha <X>` (39 names) with affinity `0xFFFF`. The runner runs every command
    under `lanerun --lock --wait 0s --hold 175m`.
  - The waiter, with `holdsMachine`, and pid 43112 are declared in `.forge/waiting.json`. This iteration changes no
    tracked file except this one.
- Outcome of iteration 22's waiter (`s39-i22-waiter.log`). At 03:26:25Z no `lanerun` named the lock, because pid
  43112's log ends `lanerun: exit 1` (its `sha256:` line `11594d53...`). The pushed head was `ec9b36ea`, Forge's commit
  of iteration 22, and it passed every check, so X = `ec9b36ea`. Runner pid 87888 ran run D. Its `lanerun` log
  (`s39-ec9b36e-lanerun-20261216T0326Z.txt`) holds `acquired after 0.0 s`, `hold 2h55m0s` and `lanerun: exit 0`. The
  runner ended `runner-exit: 0` at 04:40:03Z. No try was refused, so no `lockbusy` log was written.
- Iteration 23 (2026-12-16, from 05:14Z). Pid 77696 now holds the lock: a Windows lane of `f0d5b19` from another
  stage (`E:\work\lanes\lanerun-win-f0d5b19-20261216T0513Z.txt`, `--hold 240m`), so it ends by about 09:13Z. The
  lanes on Z are started by a detached waiter, `E:\work\lanes\s39-z-lanes.ps1` (pid 67296, log `s39-z-lanes.log`):
  - Z is the first commit after `24c932c0` on the pushed head's first-parent chain that is case (i). The waiter
    checks every commit of `X..Z` for case (i) or (ii).
  - It waits 60 minutes after it first sees Z, so that Forge's gates for Z have finished (P-1).
  - It then runs `win.ps1`, and after that `lanerun` has ended, `wsl.sh`. Each lane runs once:
    - in a fresh worktree of Z (Windows: `E:\work\lanes\s39-<Z7>-win`, affinity `0xFFFF`, `GOFLAGS=-p=16`,
      `GOMAXPROCS=16`; WSL: `~/src/s39-<Z7>` through `/home/dsh/src/s39-lane.sh`);
    - after no `lanerun` names the lock;
    - under `lanerun --lock C:\ProgramData\dsh-lanes\lanes.lock --wait 0s --hold 240m`.
  - Exit 121 starts nothing. The log is kept as `lockbusy-<lane>-<Z7>-<stamp>.txt` with its holder, and the lane is
    tried again after that holder has ended, with at most six refusals (P-64).
  - The waiter is declared in `.forge/waiting.json`.
- Outcome of the waiter (`s39-z-lanes.log`, `waiter-exit: 0` at 09:22:38Z): Z = `8f5b58ff`, chain `24c932c0` case
  (ii) and `8f5b58ff` case (i). Both lanes ran once and each acquired the lock after 0.0 s, so no `lockbusy` log was
  written. See *Lanes on Z*.

#### Lanes on Z

Each lane ran once on Z in a fresh worktree (Windows `E:\work\lanes\s39-8f5b58f-win`; WSL `~/src/s39-8f5b58f`),
after Forge's gates for Z, under `lanerun --lock C:\ProgramData\dsh-lanes\lanes.lock --wait 0s --hold 240m`. Both runs
are complete: every file ends with its `sha256:` line, the gate records name `commit: 8f5b58ff7c12...` and
`tree: clean`, and both were made with `--keep-going`. The records commit is
`d898cc9385a9435015e9b252ecb7e51cbd9ccc66`, which adds only these three files, byte for byte:

| Record in `docs/stories/harness-DSH-M1/evidence/runs/` | Bytes | sha256 (first 16) | `exit:` | `self` gate | `lanerun` log |
| --- | --- | --- | --- | --- | --- |
| `win-8f5b58f-20261216T0659Z.txt` | 185199 | `6092689E807726E5` | 1 | `PASS self (14m44.209s)` | `E:\work\lanes\lanerun-win-8f5b58f-20261216T0659Z.txt`: `acquired after 0.0 s`, `hold 4h0m0s`, `lanerun: exit 1` |
| `wsl-8f5b58f-20261216T0841Z.txt` | 174396 | `A64F5C11D4B71E2F` | 1 | `PASS self (6m49.333s)` | `E:\work\lanes\lanerun-wsl-8f5b58f-20261216T0840Z.txt`: `acquired after 0.0 s`, `hold 4h0m0s`, `lanerun: exit 1` |
| `wsl-8f5b58f-20261216T0841Z-rehearse.txt` | 2563 | `3CA9A898B7838132` | 0 | -- | (same run) |

On both lanes the `self` gate line is `ok   tools/harness-gate: go test -tags= -count=1 -timeout=1h50m0s -skip
^TestRepositoryPassesEveryGate$ ./...`, so every guarded test ran and passed there. The failing gates are all in
packages outside this stage's diff (`git diff --name-only f911eb56 8f5b58ff -- src tools` lists only the ten
`tools/harness-gate` test files of the 24 guards). They are recorded, not rerun or investigated (open question):

- Windows: `ran 14 of 14 gates, failed 2: coverage budget`, last line `harness-gate: FAILED at gate coverage`.
  - `coverage`: `--- FAIL: TestThreeConcurrentStreams (0.61s)` in `src/harness/internal/world/ssh`
    (`conn_test.go:123: ... coverage meta-data emit failed: writing ...covmeta...: rename from ...`).
  - `budget`: `--- FAIL: TestBudgetDirSourceFirstMatches (230.80s)`,
    `FAIL	github.com/smartpcr/agent-plugin/src/harness/internal/util/search	234.705s`.
- WSL: `ran 14 of 14 gates, failed 3: test coverage budget`, last line `harness-gate: FAILED at gate test`; rehearsal
  `exit: 0`.
  - `test`: `--- FAIL: TestHostUnloadDuringAStartEndsTheAttachment (0.81s)` (`attach_test.go:648`),
    `FAIL	github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host	39.456s`.
  - `coverage`: `--- FAIL: TestRecheckFollowsAccess (0.00s)` (`src/harness/internal/host/stream`,
    `peer_test.go:358: opens = 5, want 4`) and `--- FAIL: TestWithdrawnConsentDropsTheField/in_flight (0.03s)`
    (`src/harness/internal/session/logupload`, `logupload_test.go:580`).
  - `budget`: `--- FAIL: TestBudgetStoreAppend (7.50s)`, `budget_test.go:129: append p95 = 10.475123ms, over its
    budget of 10ms`.
- Neither record meets P-45 (2) (a), because each failed `coverage` and `budget` besides or instead of `test`, and
  P-33 (4) gives a non-`test` gate failure no same-commit rerun. Iteration 24 reported this as a plan gap. Revision
  #769 settled it with P-92: the records of Z are superseded, neither accepted nor rerun, and count toward no attempt
  on E. This stage removes the stale `soffice` entry (P-92 (2)) and runs both lanes again on E (P-92 (3) to (5)).

Between Z and the records commit lie only clean Forge merges of `main` (P-57): author `Forge <forge-merger@local>`,
parent 2 on `origin/main`, and `git rev-parse <merge>^{tree}` equal to `git merge-tree --write-tree <parent 1>
<parent 2>`:

| Merge | Parent 1 | Parent 2 (`origin/main`) | Tree |
| --- | --- | --- | --- |
| `1c7f1b404f9ac982ee9f8486c0b4901a98089ff8` | `8f5b58ff` | `d56d67d4` (#767, `implementation-plan.md` only) | `6acdf6fb71a2cdbecf958e26de5e12415a0c90c4` |
| `517bb7dda97ed2ffe00fd3c8f35792aded62d934` | `1c7f1b40` | `f206fa31` (#758, changed-package coverage check) | `da75edc54d307eaa1f243152270f0e80d30d150b` |

#758 changes `tools/harness-gate/gates.go`, but not `selfTimeout`, which stays `110 * time.Minute` (`gates.go:267`).

#### Iteration 25: the tests of #758

- Forge's P-52 run on the iteration 24 head `9704e694` failed: `panic: test timed out after 30m0s`,
  `FAIL	github.com/smartpcr/agent-plugin/tools/harness-gate	1802.901s` (Forge's test gate, 1808.09 s). Its tree under
  `tools/` and `src/` equals X's except for #758 (`f206fa31`), which merge `517bb7dd` brought in. #758 adds
  `tools/harness-gate/changedcov_test.go` to the root package. None of its tests calls `t.Parallel`. Each builds or
  runs the `go` test binaries of a scratch module (`newChgRepo`), or runs a fake `go` there, so each is eligible under
  P-41 (3).
- Listing of those tests on this machine at `16336ebe`: go1.27.5, `DSH_GATE_SELF` unset, before the guards,
  `GOWORK=off go -C tools/harness-gate test -count=1 -json -timeout 20m -run '^(TestChangedCoverage|TestSleeps)' .`
  (`E:\work\lanes\s39-16336eb-changedcov.json`; `TestSleeps` is only the fixture's inner test name). This is the
  agent's worktree, not a lane run under the lock, so it ranks the tests and is not a scenario run:

  | Test | Seconds | Guarded |
  | --- | --- | --- |
  | `TestChangedCoverageAgreesWithTheCoverageGate` | over 459 (see below) | Stage 3.9 (iteration 25) |
  | `TestChangedCoverageHoldsADebtPin` | 268.58 | Stage 3.9 (iteration 25) |
  | `TestChangedCoveragePartialAndCompleteFigures` | 172.65 | Stage 3.9 (iteration 25) |
  | `TestChangedCoverageCountsOtherTestBinaries` | 107.97 | Stage 3.9 (iteration 25) |
  | `TestChangedCoverageFailsAPackageUnderItsFloor` | 52.42 | Stage 3.9 (iteration 25) |
  | `TestChangedCoverageTakesPathsRelativeToARootBelowTheTopLevel` | 42.09 | Stage 3.9 (iteration 25) |
  | `TestChangedCoverageEndsARunningBinaryAtTheLimit` | 40.21 | Stage 3.9 (iteration 25) |
  | `TestChangedCoverageMeasuresBothSidesOfAMove` | 30.08 | Stage 3.9 (iteration 25) |
  | `TestChangedCoverageBoundsDiscoveryWithAHeldPipe` | 14.14 | no (guarded in iteration 25, taken off in iteration 26) |
  | `TestChangedCoverageRunsNothingWithoutAChange` | 8.94 | no (guarded in iteration 25, taken off in iteration 26) |
  | `TestChangedCoverageLeavesAPackageUnjudgedAtTheLimit` | 3.37 | no |
  | `TestChangedCoverageStopsDuringDiscovery` | 0.92 | no |

- The listing ended at its own `-timeout 20m` (`panic: test timed out after 20m0s`, exit 1) while
  `TestChangedCoverageAgreesWithTheCoverageGate` was still running, 7m39s in, in subtest `/n`, inside
  `mergeCoverData`. That is the listing's deadline, not a failed assertion, and the test is the slowest of the twelve.
- Iteration 25 guarded ten of the twelve (commit `c4605d79`, 10 insertions). Iteration 26 took two of them back off;
  see "Iteration 26: one cut for both listings" below. The seven guarded tests other than
  `TestChangedCoverageAgreesWithTheCoverageGate` take 714.00 s of this listing, run one after another, against the
  388.136 s that P-52's root package took on X.
- Withdrawn: iteration 25 cited `E:\work\lanes\s39-guard10-unset.log` (ten `--- SKIP`, `ok` 2.316 s) as the unset
  check of its ten guards. That log was taken from an earlier worktree state. It skips
  `TestChangedCoverageLeavesAPackageUnjudgedAtTheLimit` (`changedcov_test.go:399: slow gate test: runs only under the
  self gate`) and does not run `TestChangedCoverageBoundsDiscoveryWithAHeldPipe`, so it never checked the set that
  `c4605d79` committed. It is not evidence for any guard set; iteration 26's run below replaces it.

#### Iteration 26: one cut for both listings

- Longest first (P-41 (3)) means the guarded tests are a prefix of one ranking: no eligible unguarded test may be
  slower than a guarded one. In listing B the cut lies between rank 33 `TestToolPinsResolveOffline`, the fastest
  guarded test (24.82 s), and the rows below it: every eligible unguarded test took at most 21.73 s (rank 35 and below;
  rank 34 `TestM3S22IndexNotAheadOfEvidence` spawns nothing). X's P-52 run (root `ok` 388.136 s, at most 1200 s) shows that cut is enough without #758.
- Iteration 25 placed the #758 tests against that cut wrongly. It guarded `TestChangedCoverageBoundsDiscoveryWithAHeldPipe`
  (14.14 s) and `TestChangedCoverageRunsNothingWithoutAChange` (8.94 s), below rank 35 and below eligible unguarded
  tests such as rank 42 `TestOffFloorToolchainFailsSetup` (14.04 s, `toolchain_test.go`, `buildGate`) and rank 52
  `TestGateRunsChildrenOnTheFloor` (9.29 s, `runGate`).
- Iteration 26 removes the `requireSelfGate(t)` first line from those two tests and changes nothing else
  (`changedcov_test.go`, 2 deletions). Now every guarded #758 test (30.08 s and slower, plus
  `TestChangedCoverageAgreesWithTheCoverageGate`) is above the cut, and every unguarded one (14.14 s and faster) is
  below it, as are listing B's unguarded eligible tests. The cut is not raised: adding #758's tests only adds time to
  P-52, so X's measurement gives no ground for guarding fewer of listing B.
- The four unguarded #758 tests now run in P-52. Unset, `go test -count=1 -v -timeout 20m -run
  '^TestChangedCoverage(BoundsDiscoveryWithAHeldPipe|RunsNothingWithoutAChange|LeavesAPackageUnjudgedAtTheLimit|StopsDuringDiscovery)$' .`
  exits 0 with four `--- PASS` (13.39 s, 3.29 s, 1.97 s, 0.91 s), `ok` 19.770 s
  (`E:\work\lanes\s39-iter26-unguarded4.log`). Estimate for P-52 on X': 388.136 s plus about 27 s. The scenario run
  on X' decides it.
- The guard set is now 47 names (15 Stage 1.4, 32 Stage 3.9). They were checked three ways on the iteration 26 tree,
  and all three name the same 47 tests:
  - the first line of each test function in the root package's `_test.go` files;
  - the two tables under "Measurement commands";
  - command 4a with `DSH_GATE_SELF` unset and `-timeout 110m`, the `-run` alternation built from those tables
    (`E:\work\lanes\s39-iter26-guarded47-names.txt`). It exits 0 with 47 `--- SKIP` lines, each naming `DSH_GATE_SELF`,
    no `--- PASS` and no `--- FAIL`, `ok` 1.476 s (`E:\work\lanes\s39-iter26-guarded47-unset.log`).

  This is the agent's worktree, not X', so it shows the contract on this tree and is not a scenario result.
- With the guards off, seven of the eight passed in the listing above, which is how they run under the variable.
  Command 4b on X' checks `TestChangedCoverageAgreesWithTheCoverageGate`, which that listing cut off.
- **The runs on X no longer stand.** Iteration 25's commit `c4605d79` changes `tools/`, so P-92 (3) voids the
  measurements on X `ec9b36ea` and Z `8f5b58ff`. Iteration 26's commit changes `tools/` too. All three scenario runs
  are taken again on one new X', at or after iteration 26's commit, holding
  `3c1706b6`, with the 47 names. Their results are recorded on X' as the record step says, and E is searched again from
  Z_X'. The records of Z stay superseded (P-92 (1)).

#### Iteration 29: Forge's P-52 timeout on (m), and the runs on X'

- Forge's P-52 run on iteration 28's commit (m) `e91ef51a` timed out: `panic: test timed out after 30m0s`, root
  `FAIL github.com/smartpcr/agent-plugin/tools/harness-gate 1800.342s`, wall 1865.57 s
  (`.forge/logs/test-28-639330342053974698.log`). The test running at the deadline was
  `TestGateRunsChildrenOnTheFloor` (18 s in). The only failing test before it was
  `TestLanediagKeepsAnOrderDependentDeadlockOwn` (149.64 s, `lanediag_test.go:1148: seed 1: class file:`; see below).
- The root package's tests did not change between that run and Forge's passing run on iteration 26's commit `747759b4`
  (`.forge/logs/test-retry-26-639330314593614619.log`, root `ok` 413.391 s). `git diff --stat 747759b4 e91ef51a --
  tools/ src/` lists three files (1977 insertions, 1 deletion): `tools/harness-gate/coverage.go | 1 -`, the deleted
  CoverageDebt entry, and the two changed-package-coverage E2E files that `main` added under
  `tools/harness-gate/test/e2e/harness-DSH-M5/` (a `.feature` file and its `_test.go`), which are in a package of their
  own, not the root package. Restricted to the root directory, `git diff --name-only 747759b4 e91ef51a --
  'tools/harness-gate/*_test.go'` lists no file there, so no root-package test changed. Every package of the module
  slowed in the same run, including those with no change since iteration 26:

  | Package | Iteration 26 retry (s) | Iteration 28 (s) | Ratio |
  | --- | --- | --- | --- |
  | `tools/harness-gate` (root) | 413.391 | 1800.342 (timed out) | at least 4.36 |
  | `modcheck` | 251.669 | 1175.547 | 4.67 |
  | `closure` | 20.097 | 84.239 | 4.19 |
  | `variants` | 72.027 | 179.719 | 2.50 |
  | `surface` | 76.241 | 185.656 | 2.44 |
  | `analyzers` | 139.380 | 332.487 | 2.39 |
  | `publish` | 83.869 | 183.115 | 2.18 |
  | `candidate` | 28.317 | 57.731 | 2.04 |
  | `acceptance` | 28.507 | 48.025 | 1.68 |
  | `inputs` | 29.572 | 47.584 | 1.61 |

  The slowdown was observed in every package, changed or not. That points to the machine's load rather than a slower
  set of root tests, but it is an observation, not a proven cause. Forge runs its gates at below-normal priority
  beside other stages' lanes; a Stage 5.11 Windows lane (`lanerun` pid 44144, lock acquired 12:55Z) held the lane lock
  for the whole of that run.
- P-41 (3) guards the next slowest tests only when P-52 on the lane machine takes more than 20 minutes for the root
  package, and scenario 1 takes that measurement in a fresh clean worktree of the scenario commit. This run is not
  that measurement (P-65): it ran in the agent's worktree under the load above. So this iteration adds no guard and
  changes no test. Command 2 on X' below is the measurement. If its root `ok` is over 1200 s, or it times out, the
  next slowest eligible tests are guarded longest first from a `-json` listing of X' (listing B's rank 35 onward:
  rank 35 at 21.73 s and below), and all three runs are taken again on a new X''.

**The runs on X'.** X' = `50cf7e7a794aaabfbc5e2841d1360fb361e4329f`, Forge's clean merge of `main` `a54bd10d`
into (m). It holds `3c1706b6` (`git merge-base --is-ancestor 3c1706b6 50cf7e7a` exits 0), (m) and the 47 guards,
and `git grep -F 'testkit/fakesoffice/cmd/soffice' 50cf7e7a -- tools/harness-gate/coverage.go` prints nothing.
The merge changes only `docs/stories/harness-DSH-M5/implementation-plan.md` against (m). The runs are:

- in the fresh worktree `E:\work\lanes\s39-final-50cf7e7`, at `50cf7e7a` with no dirty lines;
- under `go1.27.5`, `GOFLAGS=-p=16`, `GOMAXPROCS=16` and affinity `0xFFFF`;
- commands 2, 4a, 4b and 3 in that order, with the 47 names and `-timeout 110m` (`selfTimeout`);
- under one `lanerun --lock C:\ProgramData\dsh-lanes\lanes.lock --wait 0s --hold 235m`, started outside the agent
  session (P-44 (3a)), as shown below.

| Launch item (P-44 (3a)) | Value |
| --- | --- |
| Detached launch method | `Invoke-CimMethod -ClassName Win32_Process -MethodName Create` (WMI), so the parent is `WmiPrvSE.exe` (pid 83600), not the agent session; `ReturnValue` 0 |
| Outer `lanerun` | pid 48732, created `2026-12-16T16:55:35.7165250Z`, launcher `E:\work\lanes\lanerun-s39-50cf7e7.exe` built from X' (sha256 `09D3D687AC6BB18258400BE5C0C5AA84F0D2443EFB9FFCB25A42CE355CE536D0`), affinity `0xFFFF` set on it |
| `lanerun` log | `E:\work\lanes\lanerun-s39-50cf7e7-20261216T1655Z.txt`: `lanerun: acquired after 0.1 s`, `hold 3h55m0s` |
| Command | `pwsh -NoProfile -NonInteractive -File E:\work\lanes\s39-50cf7e7-scenarios.ps1` (pid 54392); its stamps are in `E:\work\lanes\s39-50cf7e7-scenarios.out`, and each command's output is in `s39-50cf7e7-{forge,guarded-unset,guarded-self,self}.log` |
| Started after | the previous holder, `lanerun` pid 44144 (Stage 5.11's Windows lane, hold 240m), had exited; no refusal |
| Result | ended: `lanerun: exit 0` and `sha256: b5c955fc956f1e5d4e40af1d41f6555895380005ddf4cc1d1cb47fb73f17de08` in its log. `lanerun`'s exit 0 only says the scenario script ran to its end; each scenario's result is read from its own log below |

#### Iteration 30: the results on X', and the lanediag plan gap

The scenario stamps `E:\work\lanes\s39-50cf7e7-scenarios.out` end with `S39 SCENARIOS DONE`. They record commit
`50cf7e7a794aaabfbc5e2841d1360fb361e4329f`, `go version go1.27.5 windows/amd64`, `selfTimeout from gates.go: 110m;
guarded names: 47`, and `worktree dirty lines before: 0` and `after: 0`. Each figure below was read from its own log:

| Run on X' | Stamp (`scenarios.out`) | Log | Result against its threshold |
| --- | --- | --- | --- |
| Command 2 (P-52), unset | `end forge exit=1 wall=946s` | `s39-50cf7e7-forge.log` | **fail**: `--- FAIL: TestLanediagKeepsAnOrderDependentDeadlockOwn (124.24s)`, `lanediag_test.go:1148: seed 1: class file:` ... `run not-load-interrupted`, want `class github.com/smartpcr/agent-plugin/src/m/p load` and `run load-interrupted`; root `FAIL github.com/smartpcr/agent-plugin/tools/harness-gate 922.293s` (under 1200 s, no timeout); the other 11 packages `ok`. Exit 1, so the threshold (exit 0, root `ok`) is not met |
| 4a, `DSH_GATE_SELF` unset, 47 names | `end guarded-unset exit=0 wall=6s` | `s39-50cf7e7-guarded-unset.log` | pass: 47 `--- SKIP` naming `DSH_GATE_SELF`, no `--- PASS`, no `--- FAIL`; `ok` 0.092 s |
| 4b, `DSH_GATE_SELF=1`, 47 names, `-timeout 110m` | `end guarded-self exit=0 wall=5016s` | `s39-50cf7e7-guarded-self.log` | pass: 47 `--- PASS`, no `--- SKIP`, no `--- FAIL`, no `panic:`; `ok` 4976.415 s, at most 6600 s |
| Command 3 (self gate), `-timeout 110m` | `end self exit=0 wall=3160s` | `s39-50cf7e7-self.log` | pass: exit 0, no `--- FAIL`, no `panic:`; root `ok` 3156.777 s, at most 4400 s |

**X' does not qualify.** All three scenarios must pass on the same X (P-92 (3), P-65), and command 2 exited 1. Its
only failing test is `TestLanediagKeepsAnOrderDependentDeadlockOwn`, in `lanediag_test.go`, which was outside this
stage's diff on X' and on every commit before F `1be07108` (P-101). At iteration 30's head `c7fd2211`, `git diff
--shortstat 747759b4 c7fd2211 -- tools/harness-gate/lanediag_test.go tools/harness-gate/lanediag.go
tools/harness-gate/testdata/lanediag` is empty, and the stage diff against `main` was the 24 first-line guards in ten
root test files plus (m)'s one deleted line in `coverage.go`. From F on, the same comparison against `HEAD` prints `1
file changed, 1 insertion(+), 1 deletion(-)`: F's line (see "Iteration 32").

**Forge on iteration 29's commit `f11279e1`.** Both of Forge's P-52 runs failed the same test and only that test,
with the same `seed 1: class file:` ... `run not-load-interrupted` output:

| Forge log | Test time | Root package line |
| --- | --- | --- |
| `.forge/logs/test-29-639330464614094327.log` | 64.31 s | `FAIL` 612.615 s |
| `.forge/logs/test-retry-29-639330477503799312.log` (Forge's normal retry) | 56.24 s | `FAIL` 350.799 s |

Neither run timed out. `f11279e1` changes only this file against X' `50cf7e7a` (`git diff --stat 50cf7e7a f11279e1
-- tools/ src/` is empty), and the current head `c7fd2211`, Forge's merge of `main` `d612661c`, changes only
`implementation-plan.md` against `f11279e1`.

**What follows (P-93 (3)).** P-93 (3) settles a red Forge gate that recurs after Forge's normal retry in code outside
the stage's permitted edits: report the failing SHA, command, output and file diff as a plan gap, without extending
the timeout, changing the tests or making an empty retry commit. This failure meets that rule: it recurred on
`e91ef51a` (iteration 28), on `f11279e1` (iteration 29, run and retry) and in command 2 on X'. So this iteration:

- reports it as a plan gap in the iteration summary and the PR description, with the SHAs, the command, the output and
  the empty file diff above;
- does not guard, edit or investigate the test, and changes no timeout;
- starts no new X'' runs. Command 2 on any X'' runs the same unchanged test, and P-93 (3) asks for the gap, not
  another try;
- starts no lane, because no E exists: E needs a Z_X whose three results pass (P-92 (3)).

P-93 (1)'s check on (m) was run this iteration (see the PR description's *Main repairs (P-92)* block): exit 0, six
`--- PASS`, root `ok` 1.748 s.

That plan gap holds for the commits before F only. The plan's revision settled it as P-101, so it is no longer open:
see "Iteration 32".

#### Iteration 32: P-101's bound fix F, its check, and the new X

**F (P-101 (1)).** `git log --first-parent --no-merges --format=%H -S '"--pass-within", "15s"' d612661c..HEAD --
tools/harness-gate/lanediag_test.go` prints exactly one hash, `1be07108b0f1a7b63a893f3094dd5df4789c73f4` (iteration
31; single parent `649eaaed`). `git diff --numstat 1be07108^ 1be07108` prints exactly `1 1
tools/harness-gate/lanediag_test.go`. Its only hunk, `@@ -1142 +1142 @@`, removes `, "--pass-within", "15s"` from the
`run` call, which now ends `"--timeout", "20s"}, &stdout, &stderr)`. No assertion, timeout, skip, guard, other test or
`lanediag.go` changed. F is the one test edit of this stage besides the 24 guards (P-97 (1), P-101 (1)): against
`main`, `git diff --numstat $(git merge-base origin/main HEAD) HEAD -- tools/ src/` lists the 24 guard lines in ten
root test files, (m)'s `0 1 tools/harness-gate/coverage.go` and F's `1 1 tools/harness-gate/lanediag_test.go`.

**F's check (P-101 (2)), iteration 32, before any scenario run.** This ran in a fresh clean worktree
`E:\work\lanes\s39-F-1be0710` of F (`git worktree add --detach`; `HEAD` `1be07108…`, 0 dirty lines before and
after; removed afterwards) on the shared Windows lane machine, with `go version go1.27.5 windows/amd64`. The command
was `GOWORK=off go -C tools/harness-gate test -count=3 -v -run '^TestLanediagKeepsAnOrderDependentDeadlockOwn$' .`.
It exited 0 in 141 s wall, and the output is saved in `E:\work\lanes\s39-iter32-F-count3.log`:

```text
--- PASS: TestLanediagKeepsAnOrderDependentDeadlockOwn (44.56s)
--- PASS: TestLanediagKeepsAnOrderDependentDeadlockOwn (42.50s)
--- PASS: TestLanediagKeepsAnOrderDependentDeadlockOwn (40.49s)
PASS
ok  	github.com/smartpcr/agent-plugin/tools/harness-gate	129.990s
```

**The red runs count for nothing (P-101 (4)).** The failures of this test on `e91ef51a` (Forge, iteration 28), on
`f11279e1` (Forge, iteration 29, run and retry) and in command 2 on X' `50cf7e7a` are listed in the PR description's
*Test bound (P-101)* block. They are not accepted. They are not lane attempts or refusals, and they leave every P-92
count unchanged. The earlier failures listed under "Scenario results" are on commits before F too.

**The new X (P-101 (3), P-65, P-70 (3)).** X is `1be07108b0f1a7b63a893f3094dd5df4789c73f4`, the current head, as P-65
says ("the current head as the new X"). It holds F: `git merge-base --is-ancestor 1be07108 1be07108` exits 0.
Because X is F itself, F is not one of the commits of `X..E`. It also holds Stage 3.12's squash `3c1706b6`
(`git log origin/main --fixed-strings --grep '[impl] Operator Test Gate Commit on Main'` prints
`3c1706b6dd2d59b9b7443ae37ea68cbc5bab8511`, and `git merge-base --is-ancestor 3c1706b6 1be07108` exits 0) and (m)
`e91ef51a` (exits 0). `git grep -F 'testkit/fakesoffice/cmd/soffice' 1be07108 -- tools/harness-gate/coverage.go`
prints nothing, and `git log 1be07108..origin/main` is empty. The 47 guarded names are unchanged from X'
(`E:\work\lanes\s39-iter26-guarded47-names.txt`, 47 lines, and the same list as the X' script's), because F
touches no guard.

All three runs are taken again on X: commands 2, 4a, 4b and 3 in that order, with the 47 names and `-timeout 110m`
(`selfTimeout`), under one `lanerun --lock C:\ProgramData\dsh-lanes\lanes.lock --wait 0s --hold 235m` started outside
the agent session (P-44 (3a)). No `--ticket` is used: Stage 3.15's `Lane Run Ticket Queue` is not on `origin/main`.

| Launch item (P-44 (3a)) | Value |
| --- | --- |
| Worktree | `E:\work\lanes\s39-final-1be0710`, `git worktree add --detach` at `1be07108b0f1a7b63a893f3094dd5df4789c73f4`, 0 dirty lines |
| Launcher | `E:\work\lanes\lanerun-s39-1be0710.exe`, built from that worktree (`GOWORK=off GOTOOLCHAIN=go1.27.5 go -C tools/harness-gate build`) |
| Detached launch method | `Invoke-CimMethod -ClassName Win32_Process -MethodName Create` (WMI) of `pwsh -File E:\work\lanes\s39-1be0710-launch.ps1`: pid 55300, created `2026-12-16T22:07:20.2190050Z`, parent `WmiPrvSE.exe` (pid 83600), `ReturnValue` 0. It waits for the current lock holder to exit, then starts the outer `lanerun` through WMI, sets affinity `0xFFFF` on it, and waits for it to end. It records each step in `E:\work\lanes\s39-1be0710-launch.log` and ends with `S39 LAUNCHER DONE` |
| Holder waited for | `lanerun` pid 15284, Stage 3.2's Windows lane of `a825f82` (`--hold 240m`, log `E:\work\lanes\lanerun-win-a825f82-20261216T1944Z.txt`, `acquired after 0.0 s`). No try was made while it holds the lock, so there is no refusal |
| Command | `pwsh -NoProfile -NonInteractive -File E:\work\lanes\s39-1be0710-scenarios.ps1`. Its stamps go to `E:\work\lanes\s39-1be0710-scenarios.out`, and each command's output to `s39-1be0710-{forge,guarded-unset,guarded-self,self}.log` |
| Result | all runs ended and passed; read in iteration 33 and recorded below in "Iteration 33: the results on X" |

#### Iteration 33: the results on X

Iteration 33 read these results from the logs and did not rerun anything. Each figure below was checked against
its log in `E:\work\lanes\`.

| Item | Value (log) |
| --- | --- |
| Lock wait | holder 15284 exited at `2026-12-16T22:58:16Z`; no try was made while it held the lock, so there is no refusal (`s39-1be0710-launch.log`) |
| Outer `lanerun` | pid 22672, created `2026-12-16T22:58:16.5371080Z`, parent `WmiPrvSE.exe` (pid 83600), affinity `0xFFFF`; exited `2026-12-17T01:01:13Z`. The launch log ends `S39 LAUNCHER DONE` |
| `lanerun` log | `E:\work\lanes\lanerun-s39-1be0710-20261216T2258Z.txt`: `acquired after 0.0 s`, `hold 3h55m0s`, `lanerun: exit 0`, `sha256: 2d389b23e271d3de9cc325e58519d358c8caa1c368f953834d9a69b22a794d63`. It is a scenario launch, not a lane record. Its stamp `20261216T2258Z` is earlier than Q `975f3c46`'s committer time `2026-12-16T15:09:24-08:00` (23:09:24Z), so it is pre-rollout (P-90 (C4)) and holds no `build` line |
| Stamps | `s39-1be0710-scenarios.out`: scenario pid 27528 under `lanerun`, `GOFLAGS=-p=16 GOMAXPROCS=16`; `commit: 1be07108b0f1a7b63a893f3094dd5df4789c73f4`; `go version go1.27.5 windows/amd64`; `worktree dirty lines before: 0` and `after: 0`; `selfTimeout from gates.go: 110m; guarded names: 47`; ends `S39 SCENARIOS DONE` |
| Command 2 (P-52), unset | `end forge exit=0 wall=402s`; `s39-1be0710-forge.log`: root `ok` 398.510 s, and all 12 packages `ok` (acceptance 24.446, analyzers 55.587, candidate 18.667, closure 7.252, guarded 0.093, inputs 18.535, modcheck 247.842, publish 37.653, sandboxstatus 0.263, surface 90.352, variants 20.685) |
| Command 4a, unset | `end guarded-unset exit=0 wall=1s`; `s39-1be0710-guarded-unset.log`: 47 top-level `--- SKIP`, one for each of the 47 names, each naming `DSH_GATE_SELF` (for example `changedcov_test.go:209: slow gate test: runs only under the self gate (DSH_GATE_SELF=1)`); no `--- PASS`, no `--- FAIL`; `ok` 0.086 s |
| Command 4b, `DSH_GATE_SELF=1`, `-timeout 110m` | `end guarded-self exit=0 wall=3346s`; `s39-1be0710-guarded-self.log`: 47 top-level `--- PASS`, one for each of the 47 names (plus 30 subtest `--- PASS` lines); no `--- SKIP`, no `--- FAIL`, no `panic:`; `ok` 3344.464 s, at most 6600 s (`selfTimeout`) |
| Command 3 (self gate), `-timeout 110m` | `end self exit=0 wall=3621s`; `s39-1be0710-self.log`: no `--- FAIL`, no `panic: test timed out`; root `ok` 3601.335 s, at most 4400 s (two thirds of `selfTimeout`); every other package `ok` |
| `selfTimeout` | `const selfTimeout = 110 * time.Minute` in `tools/harness-gate/gates.go` on X, at least Stage 1.4's 110 minutes (P-41 (7)) |

**Z_X and E (P-65, P-92 (3)).** All three results pass on X `1be07108`. `git rev-list --first-parent 1be07108..HEAD`
at the start of iteration 33 lists:

| Commit | Kind | Check |
| --- | --- | --- |
| `cbbb457616e8a948feed45c3f01f68ab51e3b0ca` | P-65 (i) | one parent `1be07108`; `git diff --name-only 1be07108 cbbb4576` prints only this file (iteration 32) |
| `be84d0b000113063fc1af92d707c211c2abbdccb` | P-65 (ii), ungated (P-57) | Forge's clean merge of `main` (`forge-merger@local`); parent 1 `cbbb4576`, parent 2 `b3ac73a3` on `origin/main`; `git merge-tree --write-tree cbbb4576 b3ac73a3` prints `ac5724f41709e28f1d0875463891a321747ae77a`, which is its tree. It brings Stage 3.15's squash Q `975f3c46` and plan revision #782 |

This iteration's commit changes only this file (P-65 (i)). It is the first results-only commit that holds all three
results of X, so it is Z_X. (L) `96a4f605` comes before Z_X, so E is the first commit without the `soffice` entry,
starting at Z_X and counting Z_X itself (P-92 (3)). The entry is absent at the start of this iteration:
`git grep -F 'testkit/fakesoffice/cmd/soffice' HEAD -- tools/harness-gate/coverage.go` prints nothing, and this
commit does not touch `coverage.go`. So E is Z_X. `3c1706b6` and X are ancestors of it. Its full hash goes into the
PR description once Forge commits it. The Windows lane on E starts in a later iteration, after Forge's gates for E
have finished (P-1). It uses the launcher built from `origin/main` with `--ticket <E's sha7>-win`, because the
rollout is in effect (`git merge-base --is-ancestor 975f3c46ab398502bab7bc90e3af33480b6ef680 origin/main` exits 0,
P-90 (C3), (C7)).

#### Iterations 34 and 35: the Windows lane on E, and a terminal first launch

E = `7dbd9eb4b42ce39ddd64e8f8f914f5542edaabd8` (iteration 33's commit). Forge's gates on E passed on the first run:
build-33 printed `harness-gate: PASSED all 3 gates`, and test-33 printed 12 `ok` lines with root `ok` 486.909 s.
The launcher was built from a fresh detached worktree of `origin/main` `b5aa353fd52bc4849e21bc50669d38490f63b7bd`
(`vcs.modified=false`). Both launches ran in a fresh worktree of E with `--ticket 7dbd9eb-win --wait 0s --hold 240m`.
Their attempt counts are P-110's (2026-12-17; see "Iteration 37"), which replaces the count by P-88 (3) (g4) that
iteration 35 gave.

| Launch | `lanerun` log | Outcome | Attempt on `7dbd9eb` (P-110) |
| --- | --- | --- | --- |
| 1 | `lanerun-win-7dbd9eb-20261217T0149Z.txt` (committed byte for byte in `9011b023`, a record commit of E) | acquired after 0.7 s, then `lanerun: set-up error: start: exec: "C:\\Program": executable file not found in %PATH%`; the launch script did not quote the `pwsh.exe` path, so `win.ps1` never started. Exit 120; the log has no `lanerun: exit` line | none: a launch defect (P-110 (1)), terminal for `lanediag`, so it ends E |
| 2 | `lanerun-win-7dbd9eb-20261217T0150Z.txt` (committed byte for byte under `runs/interrupted/` in R2 `933bf531`) | acquired after 0.0 s, outer pid 3080; `lanerun: killed at hold deadline 4h0m0s` (exit 122, 05:50:35Z). Its record `win-7dbd9eb-20261217T0150Z.txt` (`tree: clean`) stops at gate 14/14 `self`, with no trailer | 1: an interruption (P-33 (1), P-62 (B3)), filed whole (P-62 (B6)), not judged and not diagnosed (P-110 (2)) |

Launch 1 is terminal for `lanediag`: `laneLogOutcome` (`lanediag.go:339-359`, the same on `origin/main`
`8ebbc951`) returns exit 120 for a log with no outcome line, `terminalOutcome` (`:1334`) marks it, and
`checkChronology` (`:1360-1420`) rejects every later file of the lane on E. The built `lanediag --check` (build
`b5aa353f`) exits 0 on the committed files. With a copy of launch 2's log added beside them, it prints
`lanerun-win-7dbd9eb-20261217T0150Z.txt: after lanerun-win-7dbd9eb-20261217T0149Z.txt` and exits 1. P-44 (7) makes
an exit 120 a plan gap at once, so iteration 35 reported it as one and made no further launch, record commit or
diagnosis on E. P-110 settled it (see "Iteration 37").

#### Iteration 37: P-110, R2 and the replacement E'

P-110 (plan revision #788, merged into this branch by `19a02102`) settles the gap. This is what the agent recorded:

- **Launch 1 ends E.** It is a launch defect, not a lock error, and no attempt. It stays where `9011b023` put it
  (`git diff --exit-code 9011b023 HEAD -- docs/stories/harness-DSH-M1/evidence/runs/lanerun-win-7dbd9eb-20261217T0149Z.txt`
  exits 0). Because `lanediag` holds it terminal, no further Windows run or diagnosis is made on `7dbd9eb`.
- **Launch 2 is filed as interrupted, in R2.** R2 = `933bf53176cfac881b2e5ab9774243eee1cf2e09` (Forge's
  iteration 36 commit) adds only these two files, byte for byte, under `docs/stories/harness-DSH-M1/evidence/runs/interrupted/`:
  - `lanerun-win-7dbd9eb-20261217T0150Z.txt`: 540 bytes, blob `494f6b7be1404800419b36cdd0939b4348150387`;
  - `win-7dbd9eb-20261217T0150Z.txt`: 229,642 bytes, blob `cf7019753393f68d0676d6478fa59ef3a163f6b7`.

  The R2 checks:
  - Its one parent is `19a021026da0b26b8d07d46ebf449e8ccea60d31`, and `git show --name-status --format=%P 933bf531` lists exactly those two `A` lines.
  - `git log --first-parent --no-merges --format=%H --diff-filter=A HEAD -- docs/stories/harness-DSH-M1/evidence/runs/interrupted/lanerun-win-7dbd9eb-20261217T0150Z.txt` prints exactly R2.
  - After R2, `harness-gate.exe lanediag --check --out <checkout>\docs\stories\harness-DSH-M1\evidence\runs` exits 0 (`1 records, every class recomputes`). The launcher was built from `origin/main` `9b9216f2cb48c0c826625c49bc7b3ab40ab8bd23` with `vcs.modified=false`.
- **E' replaces E `7dbd9eb4` once (P-110 (3)).** E' is the commit of this iteration (iteration 37), which changes only
  this file. From it on, `7dbd9eb` is an earlier E: its records (launch 1's log and R2's run) are listed in the PR's
  *Superseded runs (P-92)* block and count toward no attempt on E'. On this iteration's base `933bf531`:
  - `git grep -F 'testkit/fakesoffice/cmd/soffice' HEAD -- tools/harness-gate/coverage.go` prints nothing;
  - `git merge-base --is-ancestor 3c1706b6 HEAD` and `git merge-base --is-ancestor 1be07108 HEAD` (X) exit 0.

  E' changes only this file, so the same holds on E'. The next iteration repeats these checks on E' itself.
- **Next steps.** No lane is started in this iteration.
  - The next iteration finds E' by P-110 (3)'s `git rev-list` rule and makes the replacement checks.
  - After those checks and Forge's gates for E', the Windows lane runs on E' with `--ticket <E''s sha7>-win --wait 0s --hold 400m` (P-110 (4)), and then the WSL lane with `--hold 240m` and the inner `235m`.
  - Each lane has its own three attempts on E'.

#### Iteration 38: the replacement check of E'

This iteration ran P-110 (3)'s checks on the committed E' itself, before any lane start. Every check passed, so E' stands.
No lane was started.

- **Finding E'.** The first commit of `git rev-list --first-parent --no-merges --reverse 933bf531..HEAD` whose
  `git diff --name-only <c>^ <c>` prints exactly `docs/stories/harness-DSH-M5/evidence/DH-S-50.md` is
  E' = `9776dc174483d947493da565ec0797a1ff452f9e`: Forge's iteration 37 commit (`forge-engineer@local`), with one parent, R2 `933bf531`.
- **R2.** `git show --name-status --format=%P 933bf531` prints the one parent `19a021026da0b26b8d07d46ebf449e8ccea60d31` and exactly two
  `A` lines: `runs/interrupted/lanerun-win-7dbd9eb-20261217T0150Z.txt` and `runs/interrupted/win-7dbd9eb-20261217T0150Z.txt`.
- **Tree checks on `9776dc17`.**
  - `git grep -F 'testkit/fakesoffice/cmd/soffice' 9776dc17 -- tools/harness-gate/coverage.go` prints nothing (exit 1).
  - `git merge-base --is-ancestor 3c1706b6 9776dc17` and `git merge-base --is-ancestor 1be07108 9776dc17` exit 0.
  - `git diff --exit-code 9011b023 9776dc17 -- docs/stories/harness-DSH-M1/evidence/runs/lanerun-win-7dbd9eb-20261217T0149Z.txt` exits 0.
- **The chain.** `git log --first-parent --format='%h %p %ae' 1be07108..9776dc17` lists exactly the ten commits in the chain row below:
  - the `forge-merger@local` commits `be84d0b0`, `d765d9d3`, `35a2ddb2` and `19a02102`, each a merge with two parents;
  - the single-parent `forge-engineer@local` commits `cbbb4576`, `7dbd9eb4`, `9011b023`, `0767f693`, R2 `933bf531` and E' `9776dc17`.
- **`--check` on E'.** The launcher was rebuilt from a fresh `origin/main` = `9b9216f2cb48c0c826625c49bc7b3ab40ab8bd23`
  (`go1.27.5`, `vcs.modified=false`) as `E:\work\lanes\bin-s39-9b9216f\harness-gate.exe`. With this checkout at
  `9776dc17`, `harness-gate.exe lanediag --check --out <checkout>\docs\stories\harness-DSH-M1\evidence\runs` printed
  `lanediag: check: 1 records, every class recomputes` and exited 0.
- **Why no lane started.** P-1 and P-110 (3) start the Windows lane on E' only after Forge's gates for E' have finished.
  At this iteration's start, `.forge/logs` held no gate log for iteration 37 (only `build-36` and `test-36`, the gates on R2).
  The machine-wide lane lock was also held by another stage's Windows lane (ticket `f1498b8-win`, started 21:52 local).
  The Windows lane on E' (`--ticket 9776dc1-win --wait 0s --hold 400m`) starts in a later iteration, once those gates have finished.
  This file's edit is a DH-S-50-only commit after E' (P-92 (3)), so the lanes still run on E' `9776dc17`.

#### Scenario results

| Scenario | Command | Threshold | Result |
| --- | --- | --- | --- |
| Plain go test fits the per-iteration limit | 2 (P-52), unset | exit 0, root `ok` at most 1200 s | pass on X = `1be07108` (2026-12-16): exit 0, root `ok` 398.510 s (wall 402 s), every package `ok`; X holds `3c1706b6` (P-70), F (P-101 (3)) and all 47 guards; 0 dirty lines before and after |
| Guarded tests run under the self gate | 4a and 4b with `-timeout 110m` (`selfTimeout`, P-63), the 47 names (`E:\work\lanes\s39-iter26-guarded47-names.txt`) | 4b: 47 `--- PASS`, no `--- SKIP`, no `panic: test timed out`, `ok` at most 6600 s; 4a: 47 `--- SKIP` naming `DSH_GATE_SELF` | pass on X = `1be07108`: 4b `ok` 3344.464 s, at most 6600 s, 47 `--- PASS`, no `--- SKIP`, no `--- FAIL`, no `panic: test timed out`; 4a `ok` 0.086 s, 47 `--- SKIP` naming `DSH_GATE_SELF`; `-timeout 110m`, `selfTimeout` 110 minutes |
| The self gate fits its own bound | 3 with `-timeout 110m` read from `gates.go` | exit 0, no `panic: test timed out`, root `ok` at most 4400 s | pass on X = `1be07108`: exit 0, no `panic: test timed out`, root `ok` 3601.335 s, at most 4400 s; `selfTimeout` 110 minutes, at least Stage 1.4's 110 (P-41 (7)) |
| Lanes (P-1, P-38) | `win.ps1` and `wsl.sh` on E, each under `lanerun --lock --wait 0s`, from the rollout with the launcher built from `origin/main` and `--ticket <E's sha7>-<lane>` (P-90 (C3), (C7)) | records byte for byte under `docs/stories/harness-DSH-M1/evidence/runs/` in a commit that adds nothing else | pending on E' = `9776dc17` (this file's iteration 37 commit, replacement check passed in iteration 38), which replaces E `7dbd9eb4` (P-110 (3)). The runs on `7dbd9eb` (launch 1, a launch defect with no attempt; launch 2, interrupted attempt 1 in R2 `933bf531`) are superseded and not judged (see "Iterations 34 and 35" and "Iteration 37"). The Windows lane on E' holds `400m` (P-110 (4)). The earlier runs on Z = `8f5b58ff` (records in `d898cc93`: Windows `exit: 1` (`coverage`, `budget`), WSL `exit: 1` (`test`, `coverage`, `budget`), rehearsal `exit: 0`; `self` passed on both) are superseded by P-92 (1), neither accepted nor rerun, and listed in the PR description's *Superseded runs (P-92)* block |
| Scenario runs stand on the final evidence commit | `git rev-list --first-parent X..E`, each commit checked (P-65, P-92 (3)) | all three results name the same X and pass; every commit is case (i) or (ii); the PR description lists each with its case | X = `1be07108` for all three results; `X..E'` (P-110 (3)) is `cbbb4576` (case (i)), `be84d0b0` (case (ii), ungated, P-57), Z_X = `7dbd9eb4` (iteration 33, case (i), the earlier E), `d765d9d3` (case (ii)), `9011b023` (record commit of `7dbd9eb`), `35a2ddb2` (case (ii)), `0767f693` (case (i)), `19a02102` (case (ii)), R2 `933bf531` (record commit of `7dbd9eb`) and E' `9776dc17`, iteration 37's commit (case (i)); the PR description lists each with its case. Stays open until the lane records of E' are committed |

The three results above are on X `1be07108` (see "Iteration 33: the results on X"). The earlier runs are kept as
measurements only. Run D on X `ec9b36ea` passed all three, but Iteration 25's guards changed `tools/`, so they stand
for no E (P-92 (3)). On X' `50cf7e7a` ("Iteration 30"), 4a, 4b and command 3 passed and command 2 failed, only on
`TestLanediagKeepsAnOrderDependentDeadlockOwn`, so X' did not qualify. P-101 settled that failure with F `1be07108`.
The scenario rows for the lanes and for the chain stay open until E's lane records are committed and settled.

A failure in code this stage does not touch, recorded and not investigated (open question):

- `--- FAIL: TestLanediagKeepsAnOrderDependentDeadlockOwn` in run B's command 1 (104.42 s), run B's command 2 (50.91 s),
  run A's command 2 (108.73 s) and command 2 on `976c73ee` (148.10 s). It passed in run A's command 1 and run C's
  command 2.
- Each failure reads `lanediag_test.go:927: seed 1: class file: ... run not-load-interrupted`, where the test wants
  `class github.com/smartpcr/agent-plugin/src/m/p load` and run `load-interrupted`.
- Forge's two P-52 runs of iteration 18 failed it the same way at `lanediag_test.go:1148` (103.57 s and 195.12 s), and
  Forge's P-52 run of iteration 19 failed it there again (110.53 s, `lanediag_test.go:1148: seed 1: class file:`). The
  line moved because `main` added tests above it; the file was unchanged by this stage at that point
  (`git diff --shortstat 121713ff^2 -- tools/harness-gate/lanediag_test.go` is empty). It stays unguarded.
- Forge's two P-52 runs of iteration 21 (head with the 24 guards) failed it again at `lanediag_test.go:1148`
  (`seed 1: class file:`), and it was the only failing test in both:

  | Forge log | Test time | Root package line |
  | --- | --- | --- |
  | `.forge/logs/test-21-639329768683327077.log` | 106.74 s | `FAIL` 871.530 s |
  | `.forge/logs/test-retry-21-639329778942927504.log` | 175.91 s | `FAIL` 770.145 s |

  Both root times are under 1200 s, but neither run is the scenario run on X (P-65). This stage did not investigate,
  guard or change the test.
- Forge's P-52 run of iteration 28 on (m) `e91ef51a` failed it again: `--- FAIL:
  TestLanediagKeepsAnOrderDependentDeadlockOwn (149.64s)`, `lanediag_test.go:1148: seed 1: class file:`, run
  `not-load-interrupted` where it wants `load-interrupted` (`.forge/logs/test-28-639330342053974698.log`; the root
  package then timed out, see "Iteration 29").
- It failed again in command 2 on X' `50cf7e7a` (124.24 s, root `FAIL` 922.293 s) and in both of Forge's P-52 runs on
  iteration 29's `f11279e1` (64.31 s with root `FAIL` 612.615 s, and 56.24 s with root `FAIL` 350.799 s), each time at
  `lanediag_test.go:1148` with `run not-load-interrupted`. On those commits it made a P-93 (3) plan gap (see
  "Iteration 30").
- On every commit above, all before F, `lanediag_test.go` was outside this stage's diff, and the test was neither
  guarded nor edited. Scenario 1 needs command 2 to exit 0 on the scenario commit X. In run D on X = `ec9b36ea`,
  command 2 exited 0 with root `ok` and no `--- FAIL` line, so this test passed and scenario 1 held on that X. Run D
  is superseded (P-92 (3)), and on X' command 2 failed on this test.
- The plan settled the gap as P-101. F `1be07108` (iteration 31) removes only the test's 15-second `--pass-within`
  override, so the product's 900 s bound applies (`git diff --numstat 1be07108^ 1be07108` is `1 1
  tools/harness-gate/lanediag_test.go`). F's `-count=3` check passed: three `--- PASS` (44.56 s, 42.50 s, 40.49 s)
  and `ok` 129.990 s. The red runs above are not accepted (P-101 (4)). The test is still not guarded, and the new X
  `1be07108` holds F (see "Iteration 32"). In command 2 on X it passed: no `--- FAIL` line, root `ok` 398.510 s
  (see "Iteration 33: the results on X").

#### Batches 50.9 and 50.9u: rehearsals (implementation-plan Stage 3.8)

DH-S-48 is open, so every run here is a rehearsal and closes nothing (D-M5-1).

Batch 50.9u, on commit `a3ddb643643a01b2ed2c5b2c6d504e74ec41faf8` unless another is named:

- **WSL: passed.** `runs/DH-S-50-guarded-50.9u-wsl-a3ddb64.txt`. N 0.5.0 and N+1 0.5.1 were built with
  `-tags dsh_testupdatekey` and served from a loopback feed written by `harness-gate update-metadata`. Archives
  (sha256): N `33f25630…`, N+1 `cb0a4492…`, tampered `4659e199…`.
- **Windows, first run: failed, before any update.** `runs/DH-S-50-guarded-50.9u-windows-a3ddb64.txt`, from run 52712737599 of
  `harness-testsign.yml`, job `updater2-windows` (record artifact 18226345655, feed artifact 18226140817). The job
  signed N and N+1 (one subject, `CN=dsh M5 test signing`) and wrote the feed (archives: N `02da6fcd…`, N+1
  `cdd64b86…`, tampered `25973fb1…`). Host A then printed no launch link: `listen unix …\run\web-6a89ac244bd9.sock:
  bind: invalid argument`. That path is 127 characters and Windows allows 108 bytes. The job now sets a short `TEMP`.
- **Windows, second run: failed, after the update.** `runs/DH-S-50-guarded-50.9u-windows-af91806.txt`,
  from run 52804156569 on commit `af91806aa86d5404b3106d5a08074967258dc543` (record artifact 18263452495, feed artifact
  18261959760). The tampered archive, the foreign-key feed and the read-only copy were refused, and the program was
  replaced by N+1's bytes. Two faults of the test, not of the product, then failed it. Its Windows PowerShell inherited
  the `PSModulePath` of the job's `pwsh` and could not load `Get-AuthenticodeSignature`, so the check that N and N+1 have
  one publisher has no result; the checks after it (the running host asks for a restart, no files left) logged no
  failure. Its cleanup ran `icacls` on a context that had ended. Both are repaired in `updater_swap_scenario_test.go`.
- **Windows, third run: passed.** `runs/DH-S-50-guarded-50.9u-windows-4efca68.txt`, from run 52806421398 on
  commit `4efca68d26f0f4e20bb5b618dd7627efece12483`, which holds the repairs (record artifact 18265135175, feed artifact
  18264806749; archives: N `7090298a…`, N+1 `03278ec8…`, tampered `adbf4b4f…`). The three refusals held, the program was
  replaced and carries N's publisher, the running host asked for a restart and no file of the update was left. On that
  commit the publisher check ran only after the replacement.
- **Windows, fourth run: passed.** `runs/DH-S-50-guarded-50.9u-windows-c51ba80.txt`, from run 52815140244 on
  commit `c51ba809b2e47123adaef0a900280d3f35d71f82` (record artifact 18267593586, feed artifact 18267861593; archives:
  N `66083f7d…`, N+1 `88daf9a8…`, tampered `fd24c7bd…`). The test now also checks, before the host starts, that both
  unpacked programs carry a valid signature of one publisher; it stops there when they do not, so a passed run holds
  that step though the record has no line for it. The rest held as in the third run.
- **Windows, fifth run: passed; the row above.** `runs/DH-S-50-guarded-50.9u-windows-68315be.txt`, from run 52820932603 on
  commit `68315be589014bb943fff64ad1dc6ae5f28f32e6` (record artifact 18270381541, feed artifact 18269183887; archives:
  N `2db15a6e…`, N+1 `9d5c5bab…`, tampered `dece8898…`). The updater test is the fourth run's; the commit adds only the
  VIEW-4 label repair, its test and its note.
- Cells that differ from the records: the WSL and first Windows records print the account class `none`, which the
  evidence lint refuses as a placeholder, so the WSL row reads `no account`, as the second Windows record does. The
  runner now writes `none (keyless)`, as the Windows row does.

Batch 50.9, WSL, same commit: `runs/DH-S-50-guarded-50.9-wsl-a3ddb64.txt`. It started no scenario. The capturing proxy
and the feed were set. The upstream sessions (STORE-3), the vendor upload endpoint (VIEW-4) and the second machine
(WEBAPP-3) were not provided, so those rows are dropped; STORE-4 waits for a vendor credential the policy withholds.

Stand-in runs of the scenario tests on WSL (local proxy and model stub, `vendor.test`, a second Chromium in its own
network namespace). They show what the tests and the product do; none is a result for a provided service, so the
rows above stay `dropped`.

After the P-273 repair (R273, `beef051b5`), on `4efca68d26f0f4e20bb5b618dd7627efece12483` with this stage's next test
files over it (blobs `9275650e` WEBAPP-3, `c19ae8b2` STORE-3); VIEW-4 later, on `4dcaa11535972d24b048fe42598670d89dc275b4`
with blob `1df2a2ca`. VIEW-4 and WEBAPP-3 ran the product of their commit unchanged; STORE-3 ran it with
`upstreamimport.FirstLine` added, which only the test calls:

- **DH-E-VIEW-4: passed** (163 s; log sha256 `3b39e76e2e89aded0f3132468f39ab4bd9ef0ee2912c3e376cb08a504db76328`), run by
  `harness-gate guarded --batch 50.9` itself, which found every listing it asks for and passed its six gates. 0 records
  left before consent, counted from before the host first started. Of 33 previewed records, 2 were captured before the
  kill, and the session's log recorded 1 as delivered. After the restart exactly the 32 records above that watermark went
  out, the log recorded delivery through each of them, and the upload ended `completed` with no second consent. Two
  earlier runs of the test alone also passed. With blob `dd2a0de5` (on `f459f633`, log sha256
  `8f3a2f4a053216dc1478bbf83c3a06daac4ccbc82325901c4ac0370395c12028`) it logged the first listing under a label the runner
  does not accept. With blob `904f6f46` (on `4efca68d`, log sha256
  `d5b5127b93dfaf9a1a9af84f7820ae2762f3af7ff55655c8e2bc86767e02f9dd`) the kill came before the first delivery was recorded
  and the capture was read only from after the two turns. The test now rules out all three.
- **DH-E-WEBAPP-3: passed** (53 s; log sha256 `43b95d664bc1caa46161135be4f8d67dc206024369acebfe457f50478f373ffa`). The second browser
  loaded the host's sign-in page before anyone signed in. The owner's language was chosen in Settings before the second
  sign-in, as P-273 (7) asks, and (1) to (4) held.
- **DH-E-STORE-3: passed on fixture sessions** (3 s; log sha256 `f4508c82d0301963d7a0fe949480ef4504962f09a89d853ab380c1c1aaefcdf3`):
  the two format-4 sessions of `upstreamimport/testdata/format4` and one `session.v4.jsonl` whose header says format 3,
  which was refused. Upstream's exports were written by hand from the fixtures.

Before the repair:

- **DH-E-VIEW-4: failed at (3); cause P-273.** Earlier runs stalled at the upload dialog, with P-266 as the cause
  (logs of that time: `c8.log`, sha256 `a1233d9d6366d881854b28ebce86ae7612019f0ba87707335c70814f82aefec1`, and `p3.log`, 4 stalls in 200,
  sha256 `35acbdbdf986146b7447a06c389b28468d4d7d3d4614767f2f1ffe1de33badc9`). Now consent, preview and the kill
  during the upload work, and 0 records left before consent. After the restart no upload resumes.
  The session's log holds `session-upload/authorised` and, 467 ms later, `session-upload/ended` with
  `needs-reconfirmation`. `secret.Store.MaskString` masks only values the store has released. After a restart it has
  released none when `upload.ResumeAll` runs, so the recomputed digest differs. Nothing more was sent.
- **DH-E-WEBAPP-3: failed at (1) and (4); cause P-273.** At (1) the second machine's page is in its browser's
  language, not the owner's: `resolveLang` (`internal/host/web/env.go`) reads a cookie and `Accept-Language`, never a stored preference.
  At (4), when the host stops normally, `#product-gone` leaves the open pages: unloading `ui.product` withdraws its
  notice and the shell's stream redraws `#shell-notices` without it. The pages then say "reconnecting" but not "host
  not reachable". (2) held. (3) held once the first page opened the session again: the draft is the host's record
  (DH-ADR-UICHAT-4) and is not pushed to an open page.
- Past those failures, with temporary copies of the tests (not committed) that log the failed check and go on: VIEW-4 (4),
  the off switch, held. The rest of WEBAPP-3 (4) held: the reload prompt appears, neither page reloads by itself, both
  load N+1 once reload is chosen, and the draft is kept.
- **DH-E-STORE-4: passed against the model stub.** Default settings and the off switch sent no `session_log`; opted in,
  each event went once, and the 35,431-byte tool result went as an elision record. The stub accepts every request, so
  this says nothing about the vendor's acceptance.
- DH-E-STORE-3 passed once on Windows on fixture sessions, on an earlier commit.

### P-16 review outcome (P-131 (4))

Recorded by the e2e agent of Stage 3.7's re-run 1 from git and from GitHub's API, after Stage 3.20's PR merged. The PR body was not read.

- Reviewer: `independent reviewer agent that wrote none of the P-16 files, started on the operator's approval of 2026-12-22 and accepted by the operator on 2026-12-23 (COMMENT review 6475331302 on #818); supporting evidence by Stage 3.20's implementation agent in docs/stories/harness-DSH-M5/reviews/P-16.md`.
- Provenance: an independent reviewer agent gave these verdicts, not Forge's review crew. Asked whether a person accepts this review, the operator answered yes on 2026-12-23 at 02:22 PT, so it counts as the crew's verdict review (P-131 (7), plan revision #900). The operator did not read the P-16 files personally. The review's own words:

  ```text
  Who reviewed: an independent reviewer agent that wrote none of these files. The operator's assistant started it on the operator's approval of 2026-12-22, because Forge's review crew has no setting that submits a review object. It read each item's files at this commit, ran the item tests on the untagged build and with `-tags dsh_testupdatekey`, ran the publish command with 10 key values for each release kind on both builds (signing variables removed, so nothing was published), and scanned the listed files for other encodings of the committed test key.
  ```

- Verdict review: id `6475331302` (https://github.com/smartpcr/agent-plugin/pull/818#pullrequestreview-6475331302), user `xiaodoli`, state `COMMENTED`, commit_id `23656e654176d435aaf736831c3af22a8ba9058e`, submitted_at `2026-12-23T07:53:45Z`. Its four verdict lines:

  ```text
  P-16 item (1): pass
  P-16 item (2): pass
  P-16 item (3): pass
  P-16 item (4): pass
  ```

- Verdict review, rules of (e): the only review on the PR with verdict lines; its commit_id is in the PR's commit list; `git diff --name-only <commit_id> <reviewed commit> -- <item files>` printed nothing.
- Stage 3.20's PR: #818 (https://github.com/smartpcr/agent-plugin/pull/818), state `MERGED`
- Test commit `<t>`: `ebfd44fb6cdcada6c609ef39feebb72bc557ab4a`
- Review commit `<r>`: `b0f8a37f119e581d886320cdab77f9ce305f8c29`
- Reviewed commit: `9923f27a9dcae4c71b8162496a800078587d67cb` (the PR's headRefOid)
- Squash commit on main: `8c1d65c4e53b299522e4f0a2dd74e47f17fc59fb`
- Baseline: `53ed7849`
- Repair diff: `empty`; no review-fix commit changed a P-16 file
- P-16 file list:
  - `tools/harness-gate/publish/updatemanifest.go`
  - `tools/harness-gate/publish/testupdatekey_on.go`
  - `tools/harness-gate/publish/testupdatekey_off.go`
  - `tools/harness-gate/publish/testdata/updatekey/`
  - `tools/harness-gate/publishcmd.go`
  - `.github/workflows/release.yml`
- Issue crew comments:
  - id `7871628551`, created_at `2026-12-19T17:37:40Z`, finding of items (3) and (4), class `before the verdict review`. First line:

    ````text
    `tools/harness-gate/publish/updatekey_review_test.go:308` — Item (4)'s 'no build embeds the private key' guard can be bypassed. A non-test Go file is rejected only when it contains the literal `updatekey/test.key` or `"updatekey", "test.key"`. These pass unnoticed: (a) `//go:embed testdata/updatekey` or `//go:embed testdata` in a non-test file, which compiles test.key into every build; (b) `filepath.Join(keyDir, "test.key")`; (c) the base64 seed pasted in as a string constant. The copy scan (line 295) also matches only files whose whole content is byte-for-byte equal to test.key, so a fixture that holds the seed inside other content is missed. P-16.md item (4) clauses 3-4 use this test to say 'only tests read it' and 'no build embeds the private key', which claims more than the test checks. Fix: for non-test .go files, (1) fail if `bytes.Contains(data, bytes.TrimSpace(key))`; (2) parse every `//go:embed` pattern, resolve it against the file's directory, and fail if it is the key directory, one of its parents, or a glob that matches test.key. Add a subtest for each bypass, as statListed already has. Then reword P-16.md (4).3 to match what is checked.
    ````

  - id `7871628672`, created_at `2026-12-19T17:37:40Z`, finding of items (3) and (4), class `before the verdict review`. First line:

    ````text
    `tools/harness-gate/publish/updatekey_review_test.go:157` — Item (3) says DSH_UPDATE_KEY is visible only in the Publish dsh step's env, but the scan finds only lines that contain the text `DSH_UPDATE_KEY`. `${{ toJSON(secrets) }}` in any step's env or script, or `secrets: inherit` on a reusable-workflow job, exposes DSH_UPDATE_KEY to other steps or jobs without naming it, and this test would still pass. Today's release.yml has neither, so the verdict holds at ebfd44fb, but this test is meant to catch that kind of later change. Fix: in the same loop, also fail on any non-comment line that contains `toJSON(secrets)`, `secrets: inherit`, or `secrets[` (dynamic lookup). Add a value/... style subtest for each.
    ````

- Excluded issue comments:
  - id `7871836843`, excluded by rule (c): its body begins with `> Re: `
  - id `7871866396`, excluded by rule (c): its body begins with `> Re: `
- Other reviews: `none`
- Review comments: `none`
- Review-derived crew comments: `none`
- Reviews with state CHANGES_REQUESTED: `none`

Item tests, run once in a worktree of the reviewed commit on 2026-12-23 (windows/amd64); both commands exited 0, with no `skip` or `fail` event:

- `GOWORK=off go -C tools/harness-gate test -json -count=1 -run '^(TestReleaseKindCheck|TestUpdateMetadataWithoutKeyFailsClosed|TestReleaseWorkflowScopesUpdateKey|TestCommittedUpdateKeyIsTestOnly)$' ./publish`
- `GOWORK=off go -C tools/harness-gate test -json -count=1 -run '^TestPublishUntaggedRefusesTestKey$' .`

#### P-16 item (1)

- Crew verdict line: `P-16 item (1): pass`
- Review-file section, supporting evidence, read stale: `git log --format=%H <reviewed commit> -- docs/stories/harness-DSH-M5/reviews/P-16.md` prints three hashes, not two (review-fix commit `fdeac19b9a4f9653b1cda0c4b8bffb5e6e0048ad` follows `<r>`). Its verdict line and citations:

  ````text
  P-16 item (1): pass at ebfd44fb6cdcada6c609ef39feebb72bc557ab4a
  1. `tools/harness-gate/publish/updatemanifest.go:143` CheckReleaseKind returns publish/test-key-public for a public (or kindless) release whenever the key IsTestUpdateKey; for a test-key release the key is accepted only when testKeyBuild is set (line 152), which publishcmd.go:110 passes as TestUpdateKeyBuild, true only under //go:build dsh_testupdatekey (testupdatekey_on.go:1, 7).
  2. `tools/harness-gate/publish/updatemanifest.go:153` a test-key release with the test key and testKeyBuild false fails with publish/test-key-untagged; an untagged build has TestUpdateKeyBuild = false (testupdatekey_off.go:6), and publishcmd.go:108-110 runs this check before any file is opened.
  ````

- Test evidence:

  ```text
  {"Time":"2026-12-23T00:08:34.5868647-08:00","Action":"pass","Package":"github.com/smartpcr/agent-plugin/tools/harness-gate/publish","Test":"TestReleaseKindCheck","Elapsed":0.21}
  {"Time":"2026-12-23T00:08:47.6066444-08:00","Action":"pass","Package":"github.com/smartpcr/agent-plugin/tools/harness-gate","Test":"TestPublishUntaggedRefusesTestKey","Elapsed":0.03}
  ```

- State: `pass`

#### P-16 item (2)

- Crew verdict line: `P-16 item (2): pass`
- Review-file section, supporting evidence, read stale: `git log --format=%H <reviewed commit> -- docs/stories/harness-DSH-M5/reviews/P-16.md` prints three hashes, not two (review-fix commit `fdeac19b9a4f9653b1cda0c4b8bffb5e6e0048ad` follows `<r>`). Its verdict line and citations:

  ````text
  P-16 item (2): pass at ebfd44fb6cdcada6c609ef39feebb72bc557ab4a
  1. `tools/harness-gate/publish/updatemanifest.go:149` a test-key release with no key fails closed with publish/update-key-missing and never falls back to the test key: ParseUpdateKey returns no key for an absent or empty DSH_UPDATE_KEY (line 108) and an error for an unparsable one, which publishcmd.go:108-113 reports as FAILED before any file is opened; no production code loads or embeds test.key (only the public half, line 83, is compiled in), and Write signs only with u.Key after this check (line 176).
  ````

- Test evidence:

  ```text
  {"Time":"2026-12-23T00:08:34.3728077-08:00","Action":"pass","Package":"github.com/smartpcr/agent-plugin/tools/harness-gate/publish","Test":"TestUpdateMetadataWithoutKeyFailsClosed","Elapsed":1.19}
  ```

- State: `pass`

#### P-16 item (3)

- Crew verdict line: `P-16 item (3): pass`
- Review-file section, supporting evidence, read stale: `git log --format=%H <reviewed commit> -- docs/stories/harness-DSH-M5/reviews/P-16.md` prints three hashes, not two (review-fix commit `fdeac19b9a4f9653b1cda0c4b8bffb5e6e0048ad` follows `<r>`). Its verdict line and citations:

  ````text
  P-16 item (3): pass at ebfd44fb6cdcada6c609ef39feebb72bc557ab4a
  1. `.github/workflows/release.yml:183` the only non-comment line naming DSH_UPDATE_KEY is this env entry of the step "Publish dsh" (line 175), whose run script (lines 184-190) runs harness-gate publish; its value is exactly ${{ env.update_metadata == 'true' && secrets.DSH_UPDATE_KEY || '' }}, so it is the secret only when update_metadata is 'true' and '' otherwise, and the job sets update_metadata "false" (line 142). The test judges this value with conditionalUpdateKey (updatekey_review_test.go:187, defined at line 123), which accepts only that exact expression after blank normalisation.
  2. `.github/workflows/release.yml:184` the step's run script passes only --root, --version, --commit, --out and --release-kind and names no DSH_UPDATE_KEY; no run, echo, GITHUB_OUTPUT or GITHUB_ENV line in the workflow names it, so the key is never echoed or written to a file or step output.
  3. `.github/workflows/release.yml:154` DSH_SIGN_PFX is set only in the env of the separate step "Import the signing certificate" (line 151), and the DSH_UPDATE_KEY entry names no DSH_SIGN_PFX; updatemanifest.go:64 reads the key from DSH_UPDATE_KEY alone.
  ````

- Test evidence:

  ```text
  {"Time":"2026-12-23T00:06:47.4967505-08:00","Action":"pass","Package":"github.com/smartpcr/agent-plugin/tools/harness-gate/publish","Test":"TestReleaseWorkflowScopesUpdateKey","Elapsed":0.05}
  ```

- State: `pass`

#### P-16 item (4)

- Crew verdict line: `P-16 item (4): pass`
- Review-file section, supporting evidence, read stale: `git log --format=%H <reviewed commit> -- docs/stories/harness-DSH-M5/reviews/P-16.md` prints three hashes, not two (review-fix commit `fdeac19b9a4f9653b1cda0c4b8bffb5e6e0048ad` follows `<r>`). Its verdict line and citations:

  ````text
  P-16 item (4): pass, re-read after review hardening (see the evidence note below)
  1. `tools/harness-gate/publish/updatekey_review_test.go:367` the key's base64 text (test.key with surrounding blanks trimmed) occurs, alone or inside other content, only in files under tools/harness-gate/publish/testdata/updatekey/ or src/harness/internal/testkit/updatefeed/testdata/ among every tracked and untracked, not ignored file (listedKeyLeaks, line 500); every listed path is stat'ed through statListed (line 451, defined at line 316), which skips only absent paths and non-regular files and fails the test on any other stat error, so no listed file goes unscanned; the only such file is tools/harness-gate/publish/testdata/updatekey/test.key.
  2. `tools/harness-gate/publish/updatemanifest.go:128` IsTestUpdateKey compares the key's public half with TestUpdatePublicKey (line 83), the content of testdata/updatekey/test.pub, and the test checks that test.key's seed is recognised (updatekey_review_test.go:377).
  3. `tools/harness-gate/publish/updatekey_review_test.go:483` no non-test Go file, in any directory and under any build tag, holds the key's base64 text or names the file test.key as a word, however the path around it is built (goSourceKeyLeaks, line 216); and none has a //go:embed pattern that, resolved against the file's directory, is or matches a file holding the key's text or any directory above one (goEmbedKeyLeaks, line 295). Subtests at line 381 show that each of these forms is caught: a seed constant, filepath.Join(keyDir, "test.key"), an embed of the key directory, of its parent, of an all: pattern and of a glob; and that test.pub and other directories are not. The dsh_testupdatekey path receives the key only through DSH_UPDATE_KEY (publishcmd.go:108). Scope: the checks find the key's literal base64 text, the file name and embed patterns; they do not detect a key assembled at run time from pieces, re-encoded (for example as hex or a byte slice) or read through a computed file name.
  4. `tools/harness-gate/publish/testupdatekey_off.go:6` an untagged build sets TestUpdateKeyBuild = false, so CheckReleaseKind refuses the test key (updatemanifest.go:153), and a public release refuses it on any build (updatemanifest.go:143); only the key's public half is compiled in on purpose (updatemanifest.go:83), and within the scope of clause 3 no non-test Go source embeds or holds the private key.
  ````

- Test evidence:

  ```text
  {"Time":"2026-12-23T00:08:33.1796635-08:00","Action":"pass","Package":"github.com/smartpcr/agent-plugin/tools/harness-gate/publish","Test":"TestCommittedUpdateKeyIsTestOnly","Elapsed":105.68}
  ```

- State: `pass`

#### P-16 overall outcome

Overall: `approved`. All four items are `pass`, no item has an open finding, and no review has state `CHANGES_REQUESTED`.

## Open items

- No person has made a manual check of this stage (impl.md sec. 1.3); a register row records what an agent saw. The checks owed are build blockers, listed under Story status (P-285) in README.md.
- The counted batch 50.9 (with 50.9u) was not run, because DH-S-48 is open: [DH-S-58.md, Entry refusals (P-285), Stage 11.1](DH-S-58.md#stage-111).

## ClosureRecord

New E (P-119): S19 `0bb13901a20573e85bea487b5d6bba47560390e3` (Stage 3.19 "Fleet Coverage Repair on Main", #803) is in this branch, so this iteration's commit, G, replaces E' `9776dc174483d947493da565ec0797a1ff452f9e` as Stage 3.9's E; E''s last record commit is `0be6e1cc`.
S19 is the one candidate that P-119 (3)'s *Finding S19* keeps from `git log origin/main --first-parent --format=%H --fixed-strings --grep 'stage-fleet-coverage-repair-on-main' --grep '[impl] Fleet Coverage Repair on Main'` on `origin/main` `4edaabc9`: `0bb13901` (subject `forge[YL3] iter 1: ws-harness-dsh-m5-phase-senders-uploads-importer-and-updater-stage-fleet-coverage-repair-on-main (#803)`) changes exactly `src/harness/internal/connect/mcp/fleet/fleet_branches_test.go`, at blob `b33675de85d680911a3ce833c72f9238dfa095cf`, while `4edaabc9` (`[e2e] Fleet Coverage Repair on Main — E2E (#804)`) changes 12 files under `src/harness/test/e2e/harness-DSH-M5/`.
`git merge-base --is-ancestor 0bb13901 HEAD` exits 0 on Forge's merge `ea46c08d` (parent 2 `4edaabc9`). Nothing of E' counts on G, and E''s records stay as committed (P-119 (2), (6)). No lane started in this iteration; G is checked in a later one, before any lane start (P-119 (5)).
