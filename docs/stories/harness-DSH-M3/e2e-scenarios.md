---
title: "dsh M3 -- the web UI, a first working harness -- end-to-end scenarios"
storyId: "harness:DSH-M3"
---

## About this document

Story `harness:DSH-M3`, operator prompt: "clone deepseek harness, given context in
docs\harness of this repo, and design and impl doc, i want you to follow impl. This
story is milestone M3 of dsh (impl.md stages DH-S-19 to DH-S-22), following
harness:DSH-M1. Its tech spec is docs/stories/harness-DSH-M3/tech-spec.md." Story
points: 13.

M3 is the first product a person can use without a terminal: `dsh web` serves a
signed-in page with a session list, a chat composer, a live transcript, tool cards with
honest states, inline approvals and session grants, a directory chooser, in English or
Chinese, light or dark, keyboard operable -- proven in a real browser and, in CI, by a
keyless browser lane ([tech-spec.md](tech-spec.md) sec. 1.1). The milestone is reached
only when DH-S-22 is closed **and** the guarded scenarios of steps 19.7 and 21.13 have
passed (tech-spec M3-DOD-7). By operator decision M3-DEC-2 this story ends with
"M3 reached: no", because step 22.12 (Firefox and Safari) stays open; the scenarios
below are written so that this outcome is reported honestly, never papered over.

This file owns the **Gherkin scripts and run schedule** of the 23 `DH-E-*` scenarios the
story executes (tech-spec sec. 4.2: 3 guarded, 20 acceptance) and the authoring checks
of the 4 it only writes (tech-spec sec. 4.5), plus the gate scenarios QA runs per phase.
It does not restate:

| Owned elsewhere | Where |
|---|---|
| Components C58..C86, routes (sec. 5.3), SSE events (sec. 5.4), flows F1..F10, invariants INV-1..INV-10, proof rows TC-01a..TC-26m, `service:*` names | [architecture.md](architecture.md), "Test & Environment Contract" |
| Scope, outcomes M3-O-1..12, constraints M3-C-1..15, decisions M3-DEC-1..7, risks M3-R-01..14, definition of done M3-DOD-1..7 | [tech-spec.md](tech-spec.md) |
| Steps, commits, per-stage unit tests, evidence-record and closure work | [implementation-plan.md](implementation-plan.md) |
| Each `DH-E-*` Given/When/Then/Cleanup as written by its area or library spec | `docs/harness/areas/{api,ui-core,ui-kit,ui-chat,ui-conversation,app-web,host-telemetry,interaction-credentials,boot,bundle-preset,storage}.md`, `docs/harness/libs/go-ui-stack.md` |

Rule 3 of architecture.md's "Rules for downstream documents" binds this file: each
scenario names its TC row and its provided service, and a missing service fails the run
with the preflight message. A `DH-E-*` script **keeps its specification's Given, When,
Then and Cleanup** and adds only the environment binding (machine, browser, `service:*`,
env-var inputs, model route). Where a binding changes a Given, the change is one of the
amendments already decided and is marked `[binding]`:
- "a real model API key" becomes the signed-in Claude Code route
  (`service:model-route-claude-code`; decision `models-signed-in-claude-copilot`;
  tech-spec M3-I-4);
- "Windows, macOS and Linux" becomes Windows and Linux under WSL (decision
  `platforms-windows-wsl`); macOS and Safari rows read `not run (macos-return-stage)`;
- "each supported browser" becomes Chromium automated, Firefox as a written checklist
  recorded `manual` (DH-ADR-PLAYWRIGHT-1; M3-DEC-2).

### Phases mirror the implementation plan, split by venue

| Phase here | implementation-plan.md | impl.md | Venue | Setup type |
|---|---|---|---|---|
| 1 M3 Entry and Evidence Scaffolding | Phase 1 (Stages 1.1-1.5) | M3-DEC-1, sec. 7.3 | gate | inline |
| 2 DH-S-19 Routes, Access, Event Stream and Conversation API | Phase 2 (Stages 2.1-2.10) | steps 19.1-19.6 | gate | compose (self-provisioned, no docker) |
| 3 DH-S-19 Guarded Shared Machine State and Manual Walks | Phase 2 (Stages 2.11, 2.12) | step 19.7, S19 manual checks | guarded, acceptance (TC-26m) | lab-bare-metal |
| 4 DH-S-20 UI Shell and Design System | Phase 3 (Stages 3.1-3.13) | steps 20.1-20.15 | gate | compose (self-provisioned, no docker) |
| 5 DH-S-21 Chat, Transcript, Approvals and the Assembled Web Product | Phase 4 (Stages 4.1-4.12, the gate rows of 4.13) | steps 21.1-21.11 | gate | compose (self-provisioned, no docker) |
| 6 Keyless Browser Lane | Phase 3 Stage 3.3 (Chromium row), Phase 4 Stage 4.13 | step 21.12 | browser-lane (hosted runners as the provided `service:chromium`) | lab-bare-metal |
| 7 Lane-Machine Runs for DH-S-20 and DH-S-21 | Phase 3 Stage 3.14, Phase 4 Stages 4.14, 4.15 | step 21.13, S20 and S21 manual checks | guarded, acceptance (TC-26m) | lab-bare-metal |
| 8 DH-S-22 Acceptance in Chromium without a Real Model | Phase 5 Stages 5.1-5.8 | steps 22.1-22.8 | acceptance | lab-bare-metal |
| 9 DH-S-22 Acceptance with the Signed-In Model | Phase 5 Stages 5.9, 5.10 | steps 22.9-22.11 | acceptance | lab-bare-metal |
| 10 DH-S-22 Firefox and Safari Checklist | Phase 5 Stage 5.11 | step 22.12 | acceptance (open) | lab-bare-metal |
| 11 M3 Closure Declaration | Phase 5 Stage 5.12 | sec. 3.3 M3 row | gate | inline |

The plan's phases are split here wherever a stage changes venue, because a different
venue has a different Setup (the M2 precedent: [M2 e2e-scenarios.md](../harness-DSH-M2/e2e-scenarios.md),
Phase 7). Order of execution follows tech-spec sec. 3.3: code (and so Phases 1, 2, 4,
5, 6, 11's fixture tests) may merge now under M3-DEC-1; Phases 3, 7, 8, 9, 10 run only
when their evidence prerequisites of tech-spec sec. 3.1 table (b) hold, each starting
with `harness-gate entry --story harness:DSH-M3` (and `--stage DH-S-22` for 8-10).

### Four kinds of scenario -- never mixed

| Kind | Tag | What it is | Where it runs | Closes |
|---|---|---|---|---|
| **Gate** | `@venue:gate` | Go unit, golden, archtest and ephemeral-service tests proving one TC row (`in-process`, `golden`, `service:sqlite-embedded`, `service:loopback-http`, `service:tempfs`, `service:dsh-process`, `service:go-toolchain`) | `tools/harness-gate/lanes/win.ps1`, `lanes/wsl.sh` and the hosted `harness` job of `.github/workflows/ci.yml` (`ubuntu-latest`, `windows-latest`); **no browser on any gate host** (M3-C-15) | The *built* state of a step |
| **Browser lane** | `@venue:browser-lane` | Chromium driven through chromedp against the real built `dsh web` with the replay layer; no key | `.github/workflows/harness-browser-lane.yml` jobs on hosted `ubuntu-latest` and `windows-latest` (Stage 4.13) | Required check for closing S21 (TC-16s); never a gate row |
| **Guarded** | `@venue:guarded` | Two-process `DH-E-*` runs on scratch homes on Linux (WSL lane), `-tags scenario`, after `harness-gate entry` | `harness-gate guarded --story harness:DSH-M3 --stage DH-S-19 / DH-S-21 --lane wsl` | 19.7 (TC-07b), 21.13 (TC-17b, TC-18b); M3-DOD-2 |
| **Acceptance** | `@venue:acceptance` | The 20 S22 runs in real browsers and the TC-26m manual walks of S19, S20, S21 | Lane machines with `DSH_BROWSER`, E5 second machine, hosted clean runners for 22.1 | The *done* state of the deliverables of tech-spec sec. 3.2, via evidence records only |

A guarded or acceptance scenario never appears in a gate required list, and a gate
scenario never depends on a provided service (architecture.md rules 1, 3, 6).

### Conventions

- **Tags.** `@TC-xx` the architecture proof row; `@proof:in-process`, `@proof:golden`,
  `@proof:service:<name>`; `@DH-E-*`, `@DH-T-*`, `@DH-D-*` the impl.md ids; `@venue:*`
  above; `@evidence:replay`, `@evidence:real-model`, `@evidence:no-model` (tech-spec sec.
  4.2, the three kinds); `@browser:chromium`, `@browser:firefox`, `@browser:safari`;
  `@platform:linux-wsl`, `@platform:windows`; `@edge` an edge or failure case;
  `@manual` a checklist a person performs and records (never closes a step alone).
- **Result vocabulary.** An evidence row reads exactly one of `passed`, `failed`,
  `manual`, `not run (<reason>)`. A skipped Go test is `failed` (the bridge of plan
  Stage 5.1 fails a step on `skip`). `manual` and `not run` never count as `passed`
  (M3-C-7). A replay row never satisfies a real-model row (M3-C-6, M3-DEC-5).
- **Scratch homes only (M3-C-8).** Every scenario that starts `dsh` gets a fresh home
  from `t.TempDir()` through `testkit/temphome` or `testkit/scenario`; the test kit
  removes `DSH_HOME` from the child environment except to point it at that temp home,
  so a developer's real home is never opened. Browser profiles are fresh temp
  directories created by `internal/testkit/browser`.
- **No key, anywhere.** The keyless lane and all replay rows use the replay layer
  (`src/harness/test/replay`, `internal/testkit/model`). Real-model rows reach a model
  only through the signed-in Claude Code CLI (`service:model-route-claude-code`), checked
  first by the M2 signed-in preflight `TestSignedInRoutePreflight`
  (`signedin_routes_test.go`). The launcher strips credential-shaped variables.
- **Env-var names, never literals.** Every machine, browser path, proxy, certificate,
  alias or command template is an env-var input (table below). No hostname, address,
  certificate, account or token appears in this file, a scenario file or a workflow.
- **Preflight first, fail never skip.** Every Chromium scenario's first step is
  `browser.Require(t)` (plan Stage 1.5), which calls `browser.Preflight`: binary from
  `DSH_BROWSER` or the hosted image's Chrome, version at or above the pinned major,
  headless start within 10 s; errors `browser/unavailable`, `browser/too-old`,
  `browser/start-timeout` call `t.Fatal`, never `t.Skip`.
- **Virtual time in the gate.** Gate timing scenarios (heartbeat, `TabGrace`,
  `ReconnectBurst`, `LiveMinInterval`) use the test kit's fake clock (`testkit/clock`).
  Browser scenarios use wall-clock bounds stated by their specs, with
  `DSH_TEST_RECONNECT_SCALE` (test builds only) shrinking reconnect delays.
- **Built binary once.** Gate scenarios build `dsh` through `testkit/dshbin`; lane and
  acceptance scenarios receive it through `DSH_BIN`, whose checksum the record cites.
- **Godog suites.** Every acceptance scenario has one `.feature` and one binding under
  `src/harness/test/e2e/harness-DSH-M3/` (tech-spec sec. 3.4 item 10; plan Stage 5.1).
  Bindings call `runScenario(t, id, test)`, which runs
  `go test -tags scenario -count=1 -json -run '^<test>$' ./internal/testkit/scenarios`
  and passes only on exactly one `pass` and no `fail` or `skip`.

### Env-var inputs

"Existing" means the name is already read under
`src/harness/internal/testkit/scenarios/`; "new" names follow the same `need(t, ...)`
pattern (a missing input fails the scenario naming the variable; it never skips).

| Env var | Kind | Used by | When unset |
|---|---|---|---|
| `DSH_BROWSER` | path to a Chromium-family binary (new, plan Stage 1.5) | every `service:chromium` row | Browser lane: the hosted image's Chrome. Lane machines: required (pinned Chrome for Testing); preflight fails `browser/unavailable`. Gate: never read |
| `DSH_FIREFOX` | path to Firefox (new) | Phase 10 checklist | Firefox row reads `not run (firefox absent)` |
| `DSH_BIN` | path to built `dsh` | every lane and acceptance scenario | Gate: `testkit/dshbin` builds into `t.TempDir()`. Lane/acceptance: unset fails the run |
| `DSH_REQUIRE_SCENARIOS` | comma list | `harness-gate guarded`, `harness-scenarios.yml` | Derived by `harness-gate require --stage <id>` |
| `DSH_SCENARIO_REPORT` | file path | evidence statement of every scenario | Written under `t.TempDir()` and the path logged |
| `DSH_SCENARIO_CLAUDE_CODE_MODEL`, `DSH_SCENARIO_CLAUDE_CODE_EFFORT` | route inputs (existing) | Phases 3, 7, 9 | Required; run fails |
| `DSH_SCENARIO_PREFLIGHT_LAYER`, `DSH_SCENARIO_PREFLIGHT_PROMPT` | signed-in preflight (existing) | Phases 3, 7, 9 | Required |
| `DSH_SCENARIO_WEB_ARGS` | extra `dsh web` arguments (existing, `host_web_test.go`) | web-host scenarios | Defaults to `--port 0 --no-open` |
| `DSH_TEST_RECONNECT_SCALE` | float (new, test builds only) | Phase 6, Phase 8 (UICORE-2 step 7) | 1.0; release builds ignore it |
| `DSH_SCENARIO_STORAGE1_LAYER`, `_LONG_PROMPT`, `_LIST` | layer template over `{workspace}`, `{route}`, `{model}`; long task; command template over `{home}`, `{bin}` printing `workspace=<id>` lines and `session=<id> workspace=<id> archive=<state>` lines (`archive=none` when unarchived) (plan Stage 2.11: the scenario drives A's C64 routes over HTTP and runs B as `dsh headless` itself, replacing the `_WEB`, `_ADD`, `_CREATE`, `_RUN`, `_PROMPT`, `_ARCHIVE`, `_ARCHIVE_STOP`, `_UNARCHIVE`, `_STOP`, `_REQUESTS` templates) | DH-E-STORAGE-1 | Exported by `harness-gate guarded` with `DSH_SCENARIO_WEB_ARGS` and `DSH_SCENARIO_CLAUDE_CODE_MODEL`; unset fails naming the variable |
| `DSH_SCENARIO_HUMAN2_*` (`_SDK`, `_WEB`, `_HEADLESS`, `_TERMINAL`, `_LOG`, `_BOUND`) | command templates over `{home}` (new, plan Stage 4.14; committed in `tools/harness-gate/inputs/guarded-dh-s-21.env` as `dsh-scenario-driver human2-sdk`/`human2-web`/`human2-log` verbs and `$DSH_BIN headless` lines); `_SDK` also takes `{workspace}` and `{marks}` (scratch paths) and `{route}`, `{model}` (claude-code, `DSH_SCENARIO_CLAUDE_CODE_MODEL`) and writes the home's layers: that route, the testhook tool `testkit_mark` whose body appends its call id to `{marks}`, and `tools.testkit-ask` before it; `_HEADLESS` also takes `{workspace}`; `_WEB` prints the answer's status and interaction code; `_LOG` prints the session's approval decisions (a body ran exactly when `{marks}` holds its call), `_BOUND` is each wait's bound (a Go duration) | DH-E-HUMAN-2 | Required; unset records every leg `not run` naming the variable |
| `DSH_SCENARIO_BOOT2_START`, `_HOOK`, `_HOLD`, `_KILL`, `_INSPECT`, `_REJECTION`, `_PROFILE` | templates and profile (existing; committed for M3 in `tools/harness-gate/inputs/guarded-dh-s-21.env`): `_START` provisions `{home}/testkit-control` and `{home}/config/testkit.yml` (probe1, probe2 of the testhook component `session.testkit-probe`, `testkit/probe.Bundle`, below the profile layer) and runs A, B as `dsh web --no-open --port 0` and C as `dsh headless -` on a held fifo; the testhook control each launch serves on loopback (`boot/testkit_testhook.go`) backs `_HOOK` (an edit through `config.Service.Apply`), `_INSPECT`, `_REJECTION` and `_HOLD`, reached by `curl` with the launch's token (`<pid>.token`, header `X-Dsh-Testkit-Token`; a call without it is refused 403) | DH-E-BOOT-2 | Required; `_PROFILE=web` for M3 |
| `DSH_SCENARIO_HOST1_ALIAS` | a host name resolving to 127.0.0.1 that is not a trusted host (existing). The browser is headless Chromium from `DSH_BROWSER`, and every host starts with the committed `s19NoOpen` layer (`host.launch open: false`), so no driver, browser-list, default-browser or no-open input exists | DH-E-HOST-1 | Required |
| `DSH_SCENARIO_HOST2_ADDR`, `_NAME`, `_PAIR`, `_RENEWED`, `_PROXY`, `_PROXY_URL`, `_DIRS`, `_LAYER`, `_OPEN_IN`, `_BROWSER` | E5 inputs (existing); `_BROWSER` is the DevTools address (`ws://` or `http://host:port`) of Chromium on the second machine and fails the run if it resolves to this machine | DH-E-HOST-2, DH-E-API-2 | Required; absent E5 records `not run (E5 absent)` (M3-R-04) |
| `DSH_SCENARIO_BOOT1_HTTP`, `_OPTIONAL`, `_LAYER`, `_BOUND`, `_CHILDREN` | inputs (existing) | DH-E-BOOT-1 | Required |
| `DSH_SCENARIO_HUMAN6_LAYER`, `_PROMPT`, `_BOUND`, `_LOG` | inputs (existing); headless Chromium (`DSH_BROWSER`) answers the question in the page, so no list, answer or send template exists | DH-E-HUMAN-6 | Required |
| `DSH_SCENARIO_HUMAN1_PROMPT`, `DSH_SCENARIO_HUMAN7_PROMPT` | prompts naming sibling dir `S` (new): templates over `{path}`, the file the model writes (in `S`, or outside it in sibling `O`); both rows also read `DSH_SCENARIO_HUMAN6_LAYER`, `DSH_SCENARIO_HUMAN6_BOUND` and `DSH_SCENARIO_HUMAN2_LOG` (`human2-log`: decisions, `grant/created`, `grant/ended`) | DH-E-HUMAN-1, DH-E-HUMAN-7 | Required |
| `DSH_SCENARIO_BUNDLE3_PROXY`, `_PROXY_URL`, `_MODEL_HOST`, `_LAYER` | egress recorder inputs (existing); `_MODEL_HOST` is the `;`-separated list of the model route's allowed hosts (exact, or `*.domain` for its subdomains), each logged host must equal one; the shell-tool prompt is fixed in the scenario and headless Chromium (`DSH_BROWSER`) sends it in the web profile, whose page resource log must hold only loopback asset URLs | DH-E-BUNDLE-3 | Required |
| `DSH_LAB_EVIDENCE_URL` | artifact container URL | Cleanup clauses that keep a home, export or log | Artifacts stay on the machine; record names the local path |

### Gate provisioning in one table

Setup types follow architecture.md: "Only `in-process` and `golden` rows may be
`inline`. A `service:*` row, ephemeral or provided, is never `inline`."
- **`inline`** (Phases 1, 11): every required proof is `in-process` or `golden` over
  committed fixtures; no service at all.
- **`compose`** (Phases 2, 4, 5): the phase has `service:*` proofs over **ephemeral**
  services (persisted SQLite records, live loopback listeners, temp trees, child
  processes). They are self-provisioned in-test with **no docker, no browser, no
  pre-installed service, no network beyond loopback and no credential**; each helper
  fails (never skips) when it cannot provision. No connection env-var is defined, so the
  in-process path is the gate path; the env-var-set path is the hosted CI `harness`
  job running the same tests. Because architecture.md test-plan rule 6 forbids docker,
  the `tests/e2e/<phase-slug>/docker-compose.yml` files are named in each Setup and
  deliberately not created.
- **`lab-bare-metal`** (Phases 3, 6, 7, 8, 9, 10): the phase needs a **provided**
  service (table below), which cannot be self-provisioned; its preflight fails the run.
  Phase 6 is the hosted keyless browser lane: its provided service is the hosted
  image's Chrome (`service:chromium`), it reads no secret, and lab re-runs use only a
  runner-registration secret.

| Ephemeral service (architecture.md) | Self-provisioned by | Phases |
|---|---|---|
| `service:sqlite-embedded` | `modernc.org/sqlite` on a file in `t.TempDir()` via `testkit/temphome` | 2, 4, 5 |
| `service:loopback-http` | `httptest.NewServer` or `host.listen` on an ephemeral loopback port | 2, 5 |
| `service:tempfs` | `t.TempDir()` with created directories and symlinks (Windows: junction where a symlink is refused, recorded) | 2, 5 |
| `service:dsh-process` | built or stub binary via `testkit/dshbin`, `testkit/launcher`; reaped by `testkit/procwait` | 5, 6 |
| `service:go-toolchain` | the lane's Go 1.27.4 (`go list -deps`, archtest package loading) | 1, 2, 4, 5 |

The `lab-bare-metal` phases (3, 6, 7, 8, 9, 10) depend on provided services
(`service:chromium` on hosted lane runners and lane machines, `service:model-route-claude-code`,
`service:linux-scratch-home`, `service:windows-host`, `service:second-machine`,
`service:trusted-tls-proxy`, `service:firefox-geckodriver`). Each has a preflight that
**fails** the run when absent; the row then reads `not run (<service> preflight failed)`
and the stage stays open. That is the only form a "skip" takes in this story.

### Scenario schedule (23 executed, 4 authored)

| `DH-E-*` | Phase (venue) | Step | Browser / platform | Evidence | TC row | Scenario test |
|---|---|---|---|---|---|---|
| STORAGE-1 | 3 (guarded) | 19.7 | none; Linux (WSL) | real-model | TC-07b | `storage_workspace_scenario_test.go` `TestWorkspaceSharedAndArchiveStopsWork` |
| HUMAN-2 | 7 (guarded) | 21.13 | Chromium; Linux (WSL) | real-model | TC-17b | `human_creator_scenario_test.go` (new) |
| BOOT-2 | 7 (guarded) | 21.13 | none; Linux (WSL) | no-model | TC-18b | `boot_two_process_scenario_test.go` `TestTwoProcessesOnOneHomeAndOneProfile` |
| WEBAPP-5 | 8 | 22.1 | headless Chromium; hosted `ubuntu-latest`, `windows-latest` | replay | TC-19s | `web_lane_scenario_test.go` (new) |
| HOST-1 | 8 | 22.2 | Chromium; Windows, Linux | no-model | TC-21s | `host_signin_scenario_test.go` `TestBrowserSignInReuseAndOtherOrigins` |
| HOST-2, API-2 | 8 | 22.2 | Chromium on E5 second machine | no-model | TC-22s | `host_network_scenario_test.go` `TestNetworkListenerTLSPrefixAndRenewal`; `api_admission_scenario_test.go` (new) |
| BOOT-1 | 8 | 22.3 | Chromium; Windows 11, Linux | no-model | TC-23s | `boot_first_page_scenario_test.go` `TestFailedLaunchFailsLoudlyAndServingOneServes` |
| API-1, GOUISTACK-1, GOUISTACK-2 | 8 | 22.4 | Chromium | replay | TC-20s | `web_stream_scenario_test.go` (new) |
| UICORE-1 | 8 | 22.5 | Chromium (script on and off) | replay | TC-20s | `ui_core_scenario_test.go` (new) |
| UICORE-2, UICORE-3 | 8 | 22.6 | Chromium | replay | TC-20s | `ui_core_scenario_test.go` (new) |
| UIKIT-1, UIKIT-2 | 8 | 22.7 | Chromium (gallery) | no-model | TC-20s | `ui_kit_scenario_test.go` (new) |
| UICONV-1, UICHAT-5 | 8 | 22.8 | Chromium (UICONV-1 stays open until its Firefox/Safari legs at 22.12 pass, M3-DEC-4) | replay | TC-20s | `ui_conversation_scenario_test.go` (new) |
| HUMAN-1 | 9 | 22.9 | Chromium, E1 | real-model | TC-24s | `human_approval_scenario_test.go` (new) |
| HUMAN-6, HUMAN-7 | 9 | 22.10 | Chromium, E1 | real-model | TC-24s | `human_question_scenario_test.go` `TestQuestionTimesOutSurvivesRestartAndIsAnsweredOnce`; `human_grant_scenario_test.go` (new) |
| BUNDLE-3 | 9 | 22.11 | Chromium, E1, egress capture | real-model | TC-24s | `bundle_egress_scenario_test.go` `TestProfilesSendOnlyModelRequests` |
| UIKIT-5, UICONV-1 (M3-DEC-4) + repeats of API-1, GOUISTACK-1, GOUISTACK-2, UICORE-2, UICORE-3 (7 rows, 14 legs) | 10 | 22.12 | Firefox `manual`; Safari `not run` | manual | TC-25m | checklist `docs/stories/harness-DSH-M3/checklists/DH-S-22-firefox.md` |
| Authored only: API-5 | 2 | runs at DH-S-48 | -- | -- | -- | `api_feature_routes_scenario_test.go` compile + index check |
| Authored only: UICONV-2 (S48), UICONV-4 (S39), UICONV-5 (S32) | 5 | later | -- | -- | -- | compile + index check |

---

# Phase 1: M3 Entry and Evidence Scaffolding

Implementation-plan Phase 1 (Stages 1.1-1.5). The acceptance plumbing every later phase
relies on: the `evidence:` kind in `test/harness/acceptance-index.yaml`
(`tools/harness-gate/acceptance/index.go`), the `harness:DSH-M3` story in
`tools/harness-gate/closure/shape.go` and `obligations.go`, the M2-closed entry check
(`closure.Entries["harness:DSH-M3"]`, M3-DEC-1), the live records opened at entry, and
the `internal/testkit/browser` driver with `browser.Preflight`. Every later "the stage
closes" or "the row passes" goes through predicates proven here.

### Setup
- **Type**: inline
- **Local**: from the repository root with Go 1.27.4:
  `GOWORK=off go -C tools/harness-gate test -race -shuffle=on ./...` and
  `go -C src/harness test -race ./internal/testkit/browser/...`; then the live check
  `GOWORK=off go -C tools/harness-gate run . entry --story harness:DSH-M3 --root ../..`
  (expected to exit 1 today, naming the open M1/M2 records). On Windows run
  `tools/harness-gate/lanes/win.ps1`, on Linux under WSL `tools/harness-gate/lanes/wsl.sh`.
- **CI runner**: GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
  `.github/workflows/ci.yml`. No self-hosted runner, no ADO pool.
- **Secrets**: none.
- **Pre-test bootstrap**: none.
- **Gate provisioning**: no connection env-var exists for this phase. Index and record
  texts are string fixtures (in-process) or the committed immutable trees under
  `tools/harness-gate/testdata/closure/m3/` and `testdata/entry/m3/`
  (`m2_open/`, `m2_status_only/`, `m2_closed/`, `m2_closed_s21_open/`) passed with
  `--root`. `browser.Preflight` is tested with a fake lookup and a fake `testing.TB`, so
  no browser is needed. `DSH_BROWSER` is deliberately unset in these tests. No scenario
  skips.

### Scenarios

#### Feature: The acceptance index states the kind of evidence (plan Stage 1.1)

- **Scenario:** Evidence key parsed and validated
  ```gherkin
  @proof:in-process @venue:gate
  Given in-memory index texts with "evidence: replay" plus "credential: none"
  And "evidence: real-model" plus "credential: none"
  And "evidence: browser"
  And an entry with no "evidence:" line
  When the acceptance parser reads each
  Then the first parses with Evidence "replay"
  And the second fails with a line-numbered error naming the entry and M3-C-6
  And the third fails as an unknown evidence value
  And the fourth parses with an unstated evidence kind
  ```
- **Scenario:** The pre-M3 index still loads byte for byte
  ```gherkin
  @proof:golden @venue:gate
  Given tools/harness-gate/acceptance/testdata/index_m2.yaml, the index as it stood before M3
  When the parser loads it
  Then the entries and "built-through: DH-S-11" equal index_m2.golden
  ```
- **Scenario:** Every M3 scenario is indexed exactly once with its kind
  ```gherkin
  @proof:golden @venue:gate
  Given the committed test/harness/acceptance-index.yaml
  When the index test loads it
  Then each of the 23 executed scenarios of tech-spec sec. 4.2 appears once under DH-S-19, DH-S-21 or DH-S-22
  And DH-E-API-5 and DH-E-UICONV-2 appear under DH-S-48, DH-E-UICONV-4 under DH-S-39, DH-E-UICONV-5 under DH-S-32
  And every M3 entry states "evidence:" matching the schedule table of this file
  And "built-through" is still DH-S-11
  ```

#### Feature: The closure gate knows the M3 story (plan Stage 1.2)

- **Scenario:** A replay row never passes a real-model entry
  ```gherkin
  @proof:in-process @venue:gate @edge
  Given an index listing DH-E-HUMAN-1 under DH-S-22 with "evidence: real-model"
  And a DH-S-22 record whose only DH-E-HUMAN-1 row reads "evidence: replay, result: passed"
  When Stories["harness:DSH-M3"].Ready evaluates DH-S-22
  Then it reports "DH-E-HUMAN-1: replay evidence cannot close a real-model row (M3-C-6)"
  When a second row "evidence: real-model, result: passed" is added
  Then no blocker remains for DH-E-HUMAN-1
  ```
- **Scenario:** Manual rows and missing engines block
  ```gherkin
  @proof:in-process @venue:gate @edge
  Given a DH-S-22 record where DH-E-UIKIT-5 [firefox] reads "manual"
  And DH-E-UICONV-1 has only a [chromium] row "passed"
  When the M3 story's Ready runs
  Then DH-E-UIKIT-5 is reported not passed
  And DH-E-UICONV-1 [firefox] and [safari] are reported as owed rows (M3-DEC-4)
  ```
- **Scenario:** OS-legged scenarios owe one row per leg
  ```gherkin
  @proof:golden @venue:gate @edge
  Given the fixture tree testdata/closure/m3/multi_browser/ whose DH-E-WEBAPP-5 has only its "Linux" row
  And the fixture tree testdata/closure/m3/boot1_one_leg/ whose DH-E-BOOT-1 has only its "Linux" row
  When "harness-gate ready --story harness:DSH-M3 --stage DH-S-22 --root <tree>" runs on each
  Then the first names the owed "Windows" row and the second the owed "Windows 11" row
  ```
- **Scenario:** M2 behaviour is preserved
  ```gherkin
  @proof:in-process @venue:gate
  Given the existing closure_test.go, milestone_test.go and stageclose_test.go suites
  When they run after the M3 registration
  Then they pass unchanged
  And "harness-gate ready --stage DH-S-16 --built" without --story still reads harness:DSH-M2
  ```

#### Feature: M3 records may not precede M2 closure (plan Stage 1.3, M3-DEC-1)

- **Scenario:** Entry refused while an M2 record is open
  ```gherkin
  @proof:in-process @venue:gate @edge
  Given seven in-memory M2 records of which DH-S-17 reads "Closure status: open"
  When Entries["harness:DSH-M3"].Check runs
  Then it fails naming DH-S-17
  When all seven read closed but one M1 record is open
  Then it fails naming that M1 record only
  When M1 is closed but the M2 closure record declares "M2 reached: no"
  Then it fails naming the declaration only
  ```
- **Scenario:** Status lines alone do not satisfy entry
  ```gherkin
  @proof:golden @venue:gate @edge
  Given the committed fixture tree testdata/entry/m3/m2_status_only/
  When "harness-gate entry --story harness:DSH-M3 --root <tree>" runs
  Then it exits 1 and its output equals m2_status_only.golden
  And the output names the open M1 record, DH-E-STORE-1 [Linux (WSL)] not run, and "M2 reached: no"
  ```
- **Scenario:** S22 entry needs DH-S-21 built with 21.13 passed
  ```gherkin
  @proof:golden @venue:gate
  Given the committed fixture tree testdata/entry/m3/m2_closed_s21_open/
  When "harness-gate entry --story harness:DSH-M3 --stage DH-S-22 --root <tree>" runs
  Then it exits non-zero naming DH-E-HUMAN-2 and DH-E-BOOT-2
  And on testdata/entry/m3/m2_closed/ without --stage it exits 0
  ```
- **Scenario:** The live entry result agrees with the live records
  ```gherkin
  @proof:golden @venue:gate
  Given the repository's current docs/stories/harness-DSH-M2/evidence/ and index, in whatever state they are
  When "harness-gate entry --story harness:DSH-M3" runs
  Then it exits 0 if and only if M1 is closed, all seven M2 records read closed, the M2 milestone holds with "M2 reached: yes" and built-through is at least DH-S-18
  And otherwise it names exactly the unmet conditions
  ```

#### Feature: Live records are opened only at entry (plan Stage 1.4)

- **Scenario:** No live record before entry
  ```gherkin
  @proof:golden @venue:gate @edge
  Given testdata/entry/m3/m2_open/ with an added docs/stories/harness-DSH-M3/evidence/DH-S-19.md
  When "harness-gate records --story harness:DSH-M3 --root <tree>" runs
  Then it fails naming the record and the unmet M3 entry
  ```
- **Scenario:** A premature "M3 reached: yes" is refused
  ```gherkin
  @proof:golden @venue:gate @edge
  Given testdata/closure/m3/premature_yes/ whose closure.md reads "M3 reached: yes" while DH-S-22 is open
  When "harness-gate records --story harness:DSH-M3 --root <tree>" runs
  Then it exits 1 with exactly one declaration problem naming that line
  And "harness-gate milestone --story harness:DSH-M3 --root <tree>" prints "M3: REFUSED"
  ```

#### Feature: The browser preflight fails and never skips (plan Stage 1.5, M3-C-15)

- **Scenario:** Missing browser fails the test
  ```gherkin
  @proof:in-process @venue:gate @edge
  Given a lookup that finds no binary and DSH_BROWSER unset
  When browser.Require runs inside a recording testing.TB fake
  Then the fake records Fatal with "browser/unavailable"
  And no Skip call is recorded
  ```
- **Scenario:** Too old and too slow are distinct failures
  ```gherkin
  @proof:in-process @venue:gate @edge
  Given a fake binary reporting a major version below the pinned major
  When browser.Preflight runs
  Then it returns "browser/too-old" naming both versions
  Given a fake binary that never opens its DevTools endpoint and a fake clock
  When the clock passes 10 s
  Then it returns "browser/start-timeout"
  ```
- **Scenario:** chromedp stays out of the product
  ```gherkin
  @TC-14s @proof:service:go-toolchain @venue:gate
  Given src/harness/go.mod lists github.com/chromedp/chromedp with the comment naming DH-D-WEBAPP-6
  When "go list -deps ./cmd/dsh" runs with CGO_ENABLED=0
  Then no package path under github.com/chromedp appears (M3-C-5, DH-T-WEBAPP-4)
  ```

---

# Phase 2: DH-S-19 Routes, Access, Event Stream and Conversation API

Implementation-plan Phase 2, Stages 2.1-2.10; impl.md steps 19.1-19.6. The C58 route
contract and request pipeline, C59 access decisions, C60 stream hub with tabs,
interests, resume and reset, C61 conversation commands, C62 session routes, C63
directory browser and C64 workspace and interaction routes (architecture.md sec. 5.3,
5.4; flows F1, F2, F5, F6). All rows are gate rows: TC-01a/s, TC-02a/s/g, TC-03a/s,
TC-04a/s, TC-05s, TC-06a/s, TC-10s. DH-E-API-5 is authored here and runs at DH-S-48.

### Setup
- **Type**: compose
- **Compose file**: none is created. The compose shape here is "service-backed, self-provisioned":
  the services are `service:sqlite-embedded`, `service:loopback-http`, `service:tempfs`
  and `service:go-toolchain` (architecture.md "Ephemeral services" table), and
  architecture.md test-plan rule 6 forbids docker, so `tests/e2e/dh-s-19-routes-access-stream/docker-compose.yml`
  is deliberately not written. The env-var-set path is the CI `harness` job below,
  which runs the same tests on the hosted runners; it never starts containers.
- **Local**: `go -C src/harness test -race -shuffle=on ./internal/host/... ./internal/session/... ./internal/storage/... ./internal/human/... ./internal/archtest/...`
  (or the whole module with `go -C src/harness test -race ./...`); then
  `tools/harness-gate/lanes/win.ps1` on Windows and `tools/harness-gate/lanes/wsl.sh`
  under WSL, which run the same packages plus `harness-gate verify`.
- **CI runner**: GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
  `.github/workflows/ci.yml`; the same lanes on the operator's lane machines. No
  self-hosted label is required.
- **Secrets**: none. No model key, no token in any fixture; launch tokens are minted
  per test by the host under test.
- **Pre-test bootstrap**: none.
- **Gate provisioning**: no connection env-var is defined for this phase, so the
  unset path is the only path and it is fully in-process: `service:sqlite-embedded` is a
  `modernc.org/sqlite` file under a `testkit/temphome` home in `t.TempDir()` (closed and
  reopened in-test where a scenario proves persistence or restart);
  `service:loopback-http` is `httptest.NewServer` or the host's own listener on port 0
  of the IPv4 loopback interface; `service:tempfs` is a `t.TempDir()` tree with planted directories and
  symlinks (on Windows a junction where symlink creation is refused, and the test
  records which); timing uses `testkit/clock`; model output comes from the replay
  layer's `embed.FS` recordings (`internal/testkit/model`). Each helper fails the test
  (never skips) when it cannot provision its service. `in-process` and `golden` rows in
  this phase (TC-01a, TC-02a/g, TC-03a, TC-04a, TC-06a) need none of these services and
  run in the same job.

### Scenarios

#### Feature: A route cannot be declared without its access rule (TC-01a, TC-01s; DH-T-API-1..-3)

- **Scenario:** A route with a zero Access fails to register
  ```gherkin
  @TC-01a @proof:in-process @venue:gate @edge
  Given a route table built in memory with one route whose Access is the zero value
  When the table is registered
  Then registration returns an error naming the route's method and pattern
  And no handler for that route is reachable through httptest.NewRecorder
  ```
- **Scenario:** Kind fixes the method and Public needs a class and a reason
  ```gherkin
  @TC-01a @proof:in-process @venue:gate @edge
  Given a "command" route declared with GET and a Public route with no class or reason
  When each is registered
  Then both are refused with errors naming the rule broken
  And a closed Response set refuses a handler that writes an undeclared status
  ```
- **Scenario:** A table swap cancels an in-flight handler and M2 groups still answer
  ```gherkin
  @TC-01s @proof:service:loopback-http @venue:gate
  Given a host on an ephemeral loopback port with a handler that blocks until cancelled
  When a request is in flight and the route table is swapped
  Then the in-flight handler's context is cancelled and the response is a Problem
  And the M2 listen, launch, auth and asset routes answer as before the C58 migration
  ```

#### Feature: The pipeline refuses forgery and enforces limits (TC-02a, TC-02s, TC-02g; flow F5)

- **Scenario:** Cross-origin form is refused as forgery
  ```gherkin
  @TC-02s @proof:service:loopback-http @venue:gate @edge
  Given a signed-in client on an ephemeral loopback host
  When it posts a form with an Origin header of another origin
  Then the response is 403 with code "web/forgery"
  And the store holds no new record
  ```
- **Scenario:** Missing _token, oversize body and handler timeout
  ```gherkin
  @TC-02s @proof:service:loopback-http @venue:gate @edge
  Given a signed-in client on an ephemeral loopback host
  When it posts a command form without "_token"
  Then the response is 403 and nothing changes
  When it posts a body larger than the route's limit
  Then the response is 413
  When a handler runs past HandlerTimeout on the fake clock
  Then the response is a Problem naming the timeout and the handler context is done
  ```
- **Scenario:** Strict form decoding and HX-Request variants
  ```gherkin
  @TC-02a @proof:in-process @venue:gate
  Given a route whose schema names two fields
  When a form adds an unknown field, or repeats a single field
  Then the decode fails and maps to a 400 Problem
  When the same failure arrives with "HX-Request: true"
  Then the body is the fragment variant of the Problem, not a full page
  ```
- **Scenario:** Header set and CSP text are pinned after an island swap
  ```gherkin
  @TC-02g @proof:golden @venue:gate
  Given the route table with the islands of DH-S-20 registered
  When the header set of a page response is rendered
  Then it equals host/web/testdata/csp.golden byte for byte
  ```

#### Feature: Access decisions resolve the principal and filter lists (TC-03a, TC-03s; DH-T-API-11..-13)

- **Scenario:** No policy means deny, and Owner differs from OwnerPrincipal
  ```gherkin
  @TC-03a @proof:in-process @venue:gate @edge
  Given fake resolvers for a session id that has no policy
  When the access decision is evaluated
  Then it is "deny" with the reason "no policy"
  And the Owner() rule admits the owning principal while OwnerPrincipal() only names it
  ```
- **Scenario:** Filter hides sessions the caller may not see
  ```gherkin
  @TC-03s @proof:service:sqlite-embedded @venue:gate
  Given a temp home store with sessions of two owners
  When GET /sessions runs as the first owner
  Then only the first owner's sessions are listed, in store order
  ```

#### Feature: The event stream delivers every seq once (TC-04a, TC-04s; flow F2; DH-T-API-14..-21)

- **Scenario:** Resume with Last-Event-ID through store.Follow
  ```gherkin
  @TC-04s @proof:service:loopback-http @proof:service:sqlite-embedded @venue:gate
  Given a session on a temp home whose replayed turn appends 20 events
  When a client reads 8 events, drops the connection and reconnects with "Last-Event-ID" of the 8th
  Then it receives events 9 to 20 once each, in order
  And a heartbeat comment arrives within the heartbeat interval on the fake clock
  ```
- **Scenario:** Cursor older than ReplayLimit gets a reset
  ```gherkin
  @TC-04a @proof:in-process @venue:gate @edge
  Given a fake Follower whose retained window starts after the client's cursor
  When the resume-or-reset decision runs
  Then the stream sends one "reset" event and then the live tail, never a gap
  ```
- **Scenario:** A fifth stream parks the longest-open stream, not the least recently focused
  ```gherkin
  @TC-04a @proof:in-process @venue:gate @edge
  Given StreamsPerPeer is 4 on plain HTTP and one peer holds an attention stream plus four session streams S1..S4 opened in that order on the fake clock
  And S1, the oldest, belongs to the tab that was focused most recently, while S4, the newest, belongs to a tab that is not focused
  When a fifth session stream S5 connects
  Then S1, the longest-open session stream, receives the SSE event named "park" (architecture.md sec. 5.4) and is closed
  And S2, S3, S4 and S5 stay open, and the attention stream stays open and is never parked
  And the hub reports S1's stream.Tab with Parked true (the UI's parked state, which is distinct from the wire event name "park")
  ```
- **Scenario:** A parked tab resumes with no gap when shown
  ```gherkin
  @TC-04a @proof:in-process @venue:gate
  Given S1 was parked at cursor s1:7 and the session has since appended seq 8..10
  When S1's tab reconnects within TabGrace with "after=7" and its tab id
  Then it receives s1:8..s1:10 once each, in order, and no "reset"
  When instead the fake clock passes TabGrace (2m) plus 1s after its last stream closed
  Then the tab is dropped and its next stream receives "reset" as its first event
  ```
- **Scenario:** Reconnect burst answers 429 with Retry-After
  ```gherkin
  @TC-04s @proof:service:loopback-http @venue:gate @edge
  Given the ReconnectBurst counter on the fake clock
  When one peer reconnects more times than the burst allows inside the window
  Then the extra request answers 429 with a "Retry-After" header
  ```
- **Scenario:** Resume after a host restart goes reset-first, then new tab, then lossless journal
  ```gherkin
  @TC-04s @DH-T-API-21 @proof:service:sqlite-embedded @proof:service:loopback-http @venue:gate @edge
  Given an in-test host on an ephemeral loopback port over a store file in t.TempDir() with session s1 at seq 14
  And a client on tab T1 whose cursor is s1:12
  When the in-test host is stopped and a new host starts on the same home and store file
  And the client reconnects the old tab with GET /events?tab=T1
  Then the first event on that stream is "reset", because tabs are memory only and T1 is unknown to the new host
  And no session event is delivered on the T1 stream before that "reset"
  When the client's live regions re-request themselves on a new tab T2, registering their interests server side through rq.Tab().Watch
  And the client opens GET /sessions/s1/live?after=12&tab=T2
  Then it receives s1:13 and s1:14 exactly once each, in order, read from the store through store.Follow
  And a request for GET /sessions/s1/live?after=12&tab=T1 also answers "reset" first, so obsolete tab state is never accepted
  When the same client asks with after=0 against a session of 2500 events
  Then it receives "reset" first, because the gap exceeds ReplayLimit 2000
  ```
- **Scenario:** An unrenderable event becomes a placeholder and never stalls the cursor
  ```gherkin
  @TC-04a @DH-T-API-17 @proof:in-process @venue:gate @edge
  Given a renderer that errors for seq 2
  When seq 1..3 are delivered
  Then seq 2 is written as the fallback placeholder with id "s1:2", seq 3 follows, and the stream stays open
  ```

#### Feature: Conversation commands are idempotent (TC-05s; flow F1; DH-T-API-5, -7, -25, -26)

- **Scenario:** One receipt for a double submit
  ```gherkin
  @TC-05s @proof:service:sqlite-embedded @proof:service:loopback-http @venue:gate @edge
  Given a temp home store and a replayed model
  And a host on an ephemeral loopback port with a signed-in cookie and a form token
  When two concurrent POST /sessions/{sid}/prompt requests (route session.prompt, architecture.md sec. 5.3) carry the same request id
  Then exactly one user message is stored and both answers carry the same receipt
  And the same request id after the turn was claimed, and after the store is reopened, returns that receipt again
  ```
- **Scenario:** Blank session reuse, fork, continuation fold and MayResume
  ```gherkin
  @TC-05s @proof:service:sqlite-embedded @venue:gate
  Given a blank session held under a lease
  When "new session" is requested again by the same owner
  Then the blank session is reused, not duplicated
  When a session is forked at a message
  Then the fork holds the prefix and the original is unchanged
  When a turn ended "outcome-unknown" after a restart
  Then MayResume reports one of the six continuation failure codes, never a silent resume
  ```

#### Feature: The directory browser stays inside its roots (TC-06a, TC-06s; flow F6)

- **Scenario:** Window bounding and sort
  ```gherkin
  @TC-06a @proof:in-process @venue:gate
  Given an fstest.MapFS with 500 entries
  When a page of the directory browser is requested
  Then the window is bounded, directories sort before files, and the cursor names the next page
  ```
- **Scenario:** ".." and symlink escapes are refused
  ```gherkin
  @TC-06s @proof:service:tempfs @venue:gate @edge
  Given a t.TempDir root holding a symlink that points outside the root
  When the browser is asked for "<root>/.." and for the symlink
  Then both are refused with a Problem naming the root and nothing outside is listed
  When a directory is created through the browser
  Then it exists on disk under the root
  ```

#### Feature: Workspace archive and interaction routes (Stage 2.10)

- **Scenario:** Archive of a running session needs stop=1
  ```gherkin
  @TC-05s @proof:service:sqlite-embedded @venue:gate @edge
  Given a temp home with a session whose turn is running in another process lease
  When POST archive runs without "stop=1"
  Then it answers 409 naming the other process's activity and hides nothing
  When it runs with "stop=1"
  Then the turn is cancelled and the session is hidden from GET /sessions
  ```
- **Scenario:** Interaction answers go to the registry once
  ```gherkin
  @TC-13s @proof:service:sqlite-embedded @proof:service:loopback-http @venue:gate @edge
  Given an open interaction iid on a temp home
  When POST /interactions/{iid} is sent twice with "Allow once"
  Then Registry.Answer is called once and the second post is told the item was settled
  When POST /sessions/{sid}/questions/{call} is sent for an unknown call
  Then it answers 404 "question/unknown"
  ```

#### Feature: Import rules hold (TC-10s)

- **Scenario:** A single CSP writer and no forbidden imports
  ```gherkin
  @TC-10s @proof:service:go-toolchain @venue:gate @edge
  Given the archtest package loading the module
  When the import rules of architecture.md sec. 3.4 are checked
  Then only the host's header writer sets Content-Security-Policy
  And no ui/* package imports store internals or chromedp
  ```

#### Feature: Authored-only DH-E-API-5 (runs at DH-S-48, tech-spec sec. 4.5)

- **Scenario:** The authored scenario compiles and is indexed for its later stage
  ```gherkin
  @DH-E-API-5 @proof:service:go-toolchain @venue:gate
  Given src/harness/internal/testkit/scenarios/api_feature_routes_scenario_test.go
  When "go vet -tags scenario ./internal/testkit/scenarios" runs
  Then it compiles
  And test/harness/acceptance-index.yaml lists DH-E-API-5 under DH-S-48, not under any M3 stage
  And no M3 record owes a DH-E-API-5 row
  ```

---

# Phase 3: DH-S-19 Guarded Shared Machine State and Manual Walks

Implementation-plan Stages 2.11 and 2.12; impl.md step 19.7 and the S19 manual checks.
DH-E-STORAGE-1 (TC-07b) is the first of the three guarded scenarios the M3 milestone
needs (M3-DOD-7). The two TC-26m walks (SSE reconnect, forgery) are recorded `manual`.
Runs only after `harness-gate entry --story harness:DSH-M3` exits 0 (M3-DEC-1).

### Setup
- **Type**: lab-bare-metal
- **Local**: on the operator's Windows lane machine with WSL, inside the WSL distro:
  `harness-gate entry --story harness:DSH-M3` and then
  `harness-gate guarded --story harness:DSH-M3 --stage DH-S-19 --lane wsl --evidence docs/stories/harness-DSH-M3/evidence/runs/DH-S-19-guarded-<sha7>.txt`.
  The batch runs the M2 signed-in preflight (`TestSignedInRoutePreflight`) first, then
  `go test -tags scenario -count=1 -run '^TestWorkspaceSharedAndArchiveStopsWork$' ./internal/testkit/scenarios`
  on a disposable ext4 home (M3-C-8). The manual walks use the lane Chrome named by
  `DSH_BROWSER`.
- **CI runner**: ADO agent pool `forge-lab-hw`; GitHub self-hosted runner labels
  `[self-hosted, linux, wsl, dsh-lane-wsl, dsh-signed-in-claude, dsh-chrome-cft]`;
  triggered by `workflow_dispatch` of `.github/workflows/harness-scenarios.yml` with
  input `stage: DH-S-19`. Never a required check.
- **Secrets**: Azure Key Vault `kv-forge-dsh-lab`, entry `dsh-lab-runner-token`
  (runner registration), exposed to ADO through variable group `dsh-m3-lab`; GitHub
  environment `dsh-m3-guarded-s19` with secret `DSH_LAB_RUNNER_TOKEN`. No model key
  exists anywhere: the model route is the Claude Code CLI already signed in on the lane
  machine (`service:model-route-claude-code`), and the launcher strips
  credential-shaped variables from the child environment.
- **Pre-test bootstrap**: `harness-gate entry --story harness:DSH-M3` (exit 0 required);
  `harness-gate require --stage DH-S-19` to derive `DSH_REQUIRE_SCENARIOS`;
  `go -C src/harness build -o $DSH_BIN ./cmd/dsh`; the guarded batch exports the
  `DSH_SCENARIO_STORAGE1_*` templates and `DSH_SCENARIO_CLAUDE_CODE_MODEL`, and its
  `preflight` gate runs `TestSignedInRoutePreflight` on claude-code (with
  `DSH_SCENARIO_PREFLIGHT_LAYER` and `_PROMPT`) after the build and before the scenario.
- **Gate provisioning**: not applicable (lab). When the WSL home, the signed-in route
  or `DSH_BROWSER` is absent, the preflight fails the run and the row is recorded
  `not run (<service> preflight failed)`; 19.7 then stays open. The scenario never
  skips and is never in a gate required list.

### Scenarios

#### Feature: Web host and command line share machine state (DH-E-STORAGE-1, storage.md)

- **Scenario:** Two real processes share machine state on one home
  ```gherkin
  @DH-E-STORAGE-1 @TC-07b @proof:service:linux-scratch-home @proof:service:model-route-claude-code
  @venue:guarded @evidence:real-model @platform:linux-wsl
  Given a fresh temporary home on a local ext4 disk under WSL
  And the built dsh binary from DSH_BIN
  And process A started as a web host (dsh web, DSH_SCENARIO_WEB_ARGS)
  And process B started as a command-line run on the same home (dsh headless through testkit/launcher)
  And [binding] the signed-in Claude Code route instead of a model API key, which the batch's route preflight (TestSignedInRoutePreflight) answered before the scenario started
  And the controller drives A over HTTP on loopback with a client signed in through A's launch link, logging no launch or form token: the launch token never reaches a logger and a transport error is shown without its URL
  # Order approved by the operator (storage1-step-order): no route attaches a session another process created, so B's session exists before A adds w1 and adopts it
  When (1) B starts a session in the folder "w1" with a short prompt
  And (2) A adds workspace "w1" with POST /workspaces and adopt=1, and B lists the registry
  And B resumes the session with a turn running a long shell command
  And (3) A archives B's session without "stop"
  And (4) A archives it with "stop=1"
  And (5) A unarchives it and B sends a new prompt
  Then every model request settled in the session records an invocation of the Claude Code client and none was served by a substitute (a replay run never counts)
  And A's workspace has w1's path, A's GET /sessions lists B's session in it, and B lists "w1" with the session in it within two seconds, counting only a listing that completed inside the bound
  And step 3 answers 409 naming the other process's activity and hides nothing
  And after step 4 B's turn ends cancelled by the user, no model request (assistant/message or assistant/attempt timing.start) and no step starts after the archive time plus one refresh interval, and A hides the session
  And after step 5 the session accepts the prompt and its log is contiguous
  And A's GET /workspaces and GET /sessions and B's listing show "w1" with the session in it unarchived
  And the scratch home listed after cleanup is empty
  # Cleanup: stop both processes and delete the home; on failure keep the home and both logs under DSH_LAB_EVIDENCE_URL
  ```
- **Scenario:** The guarded batch refuses to start before entry
  ```gherkin
  @proof:golden @venue:gate @edge
  Given the fixture tree tools/harness-gate/testdata/entry/m3/m2_open/
  And a guardedRun for story harness:DSH-M3, stage DH-S-19, lane wsl
  When the first gate of run.gates(&Config{Root: tree}) runs
  Then its name is "entry" and it returns an error naming DH-S-17 and "M2 reached"
  And its output equals tools/harness-gate/testdata/guarded/m3_refused.golden
  ```
- **Scenario:** A replayed STORAGE-1 run is not evidence
  ```gherkin
  @DH-E-STORAGE-1 @proof:golden @venue:gate @edge
  Given a DH-S-19 record whose DH-E-STORAGE-1 [Linux (WSL)] row reads "evidence: replay, result: passed"
  When "harness-gate ready --story harness:DSH-M3 --stage DH-S-19 --built" runs
  Then it reports "replay evidence cannot close a real-model row (M3-C-6)"
  ```
- **Scenario:** A missing signed-in route fails, never skips
  ```gherkin
  @DH-E-STORAGE-1 @proof:service:model-route-claude-code @venue:guarded @edge
  Given the lane machine with the Claude Code CLI signed out
  When the guarded batch runs
  Then TestSignedInRoutePreflight fails naming the route
  And the batch stops before TestWorkspaceSharedAndArchiveStopsWork
  And the row is recorded "not run (model-route-claude-code preflight failed)"
  ```

#### Feature: S19 manual walks (TC-26m)

- **Scenario:** SSE reconnect walk in Chromium
  ```gherkin
  @TC-26m @proof:service:chromium @venue:acceptance @manual @browser:chromium @evidence:replay
  Given dsh web on a scratch home with the replay layer and the lane Chrome from DSH_BROWSER
  And a session streaming a long replayed answer
  When the operator toggles DevTools "Offline" during the answer and restores it
  And opens five tabs on running sessions and then shows the first again
  And restarts the host without reloading the page
  Then the transcript continues with no repeated and no missing text
  And the parked tab says it is parked and resumes with no gap
  And after the restart the page reconnects and the interrupted turn is marked
  And the record row reads "manual" with the Chrome version and the commit
  ```
- **Scenario:** Forgery walk in Chromium
  ```gherkin
  @TC-26m @proof:service:chromium @venue:acceptance @manual @browser:chromium @evidence:no-model @edge
  Given a signed-in page and a second local page on another port with a cross-site form
  When the operator submits that form and opens the UI in a fresh profile without a token
  Then both are refused with 403 and nothing changes on the host
  And the record row reads "manual"
  ```
- **Scenario:** The DH-S-19 record closes only with the guarded row passed
  ```gherkin
  @proof:golden @venue:gate
  Given the committed docs/stories/harness-DSH-M3/evidence/DH-S-19.md
  When "harness-gate ready --story harness:DSH-M3 --stage DH-S-19 --built" runs
  Then it passes only when steps 19.1..19.7 are built, DH-E-STORAGE-1 [Linux (WSL)] reads passed with evidence real-model and a committed run artifact, and both manual rows are present
  And "harness-gate close --story harness:DSH-M3 --stage DH-S-19" refuses otherwise
  ```

---

# Phase 4: DH-S-20 UI Shell and Design System

Implementation-plan Phase 3, Stages 3.1-3.13; impl.md steps 20.1-20.14. C66 `ui.msg`
(en, zh), C67 `ui` and `ui.shell`, C68 `ui.assets` (htmx 2.0.11 eval off, the stream
script with seven connection states, island loader and import map), C69 contribution
points, C70 `ui.prefs`, C71 `ui.keys`, C72 kit widgets, C73 `ui.theme`, C74
`ui.brand`, C75 `ui.gallery` (architecture.md components table). Gate rows: TC-08a,
TC-08g, TC-09a, TC-13s (preference persistence, plan Stage 3.7), TC-02g (islands), TC-10s, TC-14g. The Chromium row of Stage 3.3
("stalled" state) belongs to the browser lane, Phase 6.

### Setup
- **Type**: compose
- **Compose file**: none is created. The service-backed proof in this phase is the
  preference store (`service:sqlite-embedded`, TC-13s); it is self-provisioned in-test
  and architecture.md test-plan rule 6 forbids docker, so
  `tests/e2e/dh-s-20-ui-shell/docker-compose.yml` is deliberately not written. The
  env-var-set path is the CI `harness` job below; it starts no containers.
- **Local**: `go -C src/harness test -race -shuffle=on ./internal/ui/... ./internal/host/web/...`;
  regenerate goldens only deliberately with `go -C src/harness test ./internal/ui/... -update`
  and review the diff; then `tools/harness-gate/lanes/win.ps1` and `lanes/wsl.sh`.
- **CI runner**: GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
  `.github/workflows/ci.yml`.
- **Secrets**: none.
- **Pre-test bootstrap**: none.
- **Gate provisioning**: no connection env-var is defined, so the unset path is the
  only path. The preference store is `modernc.org/sqlite` on a file under a
  `testkit/temphome` home in `t.TempDir()`, closed and reopened inside the TC-13s test;
  the helper fails the test (never skips) when it cannot open the file. Pages are
  rendered in-process into a buffer (`ui.Render`) and compared with the committed
  `testdata/*.golden` of each `internal/ui/*` package; the stream-script state machine
  is tested through its Go model with `testkit/clock`. No browser and no JavaScript
  runtime (no Node, M3-C-15) is used on the gate; script behaviour in a real engine is
  proven in Phases 6 and 8.

### Scenarios

#### Feature: Every message exists in English and Chinese (Stage 3.1, TC-08a)

- **Scenario:** A missing catalogue key fails the build test
  ```gherkin
  @TC-08a @proof:in-process @venue:gate @edge
  Given the catalogue of internal/ui/msg with one key present in "en" and absent in "zh"
  When the completeness test runs
  Then it fails naming the key and the language
  And T(req, key, args) with an unknown key panics in tests and never renders the raw key
  ```

#### Feature: The shell page and the no-script page (Stages 3.2-3.4, TC-08g)

- **Scenario:** Shell partials and the no-script page match their goldens
  ```gherkin
  @TC-08g @proof:golden @venue:gate
  Given the shell layout with landmarks, regions and an empty session list
  When the page is rendered for "en" and "zh", light and dark
  Then each output equals its committed golden
  And the no-script variant contains a working form for sending a prompt
  ```
- **Scenario:** SafeHTML has no public constructor outside registered views
  ```gherkin
  @TC-08a @TC-10s @proof:service:go-toolchain @venue:gate @edge
  Given the archtest import and call rules
  When the module is loaded
  Then ui.SafeHTML values are built only by registered views and ui.FromSanitizer
  ```
- **Scenario:** The import map hash is in the CSP
  ```gherkin
  @TC-02g @proof:golden @venue:gate
  Given two islands registered with the asset tree
  When the page header set is rendered
  Then the CSP script-src lists the import map's hash and no "unsafe-inline"
  And the result equals host/web/testdata/csp.golden
  ```
- **Scenario:** The stream script's connection states
  ```gherkin
  @TC-08a @proof:in-process @venue:gate
  Given the Go model of the stream script's seven connection states and a fake clock
  When the stream fails ReconnectGiveUp times with growing delays
  Then the state is "stalled" ("not live, reload") and no further request is scheduled by itself
  And one "try again" schedules exactly one attempt
  ```
- **Scenario:** Every vendored asset is in the manifest
  ```gherkin
  @TC-14a @proof:in-process @venue:gate @edge
  Given the embedded asset tree
  When the manifest check runs
  Then every file has source, version, licence and hash
  And htmx 2.0.11 is vendored with eval disabled ("htmx.config.allowEval" false)
  ```

#### Feature: Contributions, preferences and keys (Stages 3.5-3.8, TC-09a, TC-13s)

- **Scenario:** A contribution appears and is cleaned up by its epoch
  ```gherkin
  @TC-09a @proof:in-process @venue:gate
  Given a test component contributing one button to "shell.header"
  When the component is unloaded
  Then the next render has no button and the region instance's effects are cleaned once
  ```
- **Scenario:** Preferences survive a store close and reopen (persistence proof)
  ```gherkin
  @TC-13s @proof:service:sqlite-embedded @venue:gate @edge
  Given a store file in t.TempDir() opened through testkit/temphome and two principals P1 and P2
  When P1 sets pane.nav.width to 280 and Appearance to "dark"
  And the store is closed, its in-memory caches are discarded, and a new store is opened on the same file
  Then P1 reads pane.nav.width 280 and Appearance "dark" from the reopened store
  And P2 reads the defaults (Appearance "system"), so preferences are stored per principal
  And a stored string written directly into the int pref pane.nav.width reads the default and is reported
  ```
- **Scenario:** Typed preference handles reject wrong types
  ```gherkin
  @TC-09a @proof:in-process @venue:gate @edge
  Given a Pref[bool] named nav.collapsed over an in-memory store
  When it is decoded from the form value "yes"
  Then it returns a validation error and the stored value is unchanged
  ```
- **Scenario:** Keymap conflicts are refused
  ```gherkin
  @TC-09a @proof:in-process @venue:gate @edge
  Given two commands bound to the same chord
  When the keymap is built
  Then the conflict is reported naming both commands and the "#ui-keys" JSON equals its golden
  ```

#### Feature: Kit, theme, brand and gallery (Stages 3.9-3.13)

- **Scenario:** The accessibility lint refuses an unnamed control
  ```gherkin
  @TC-09a @proof:in-process @venue:gate @edge
  Given a kit button rendered with no label
  When kit validation runs
  Then it fails naming the widget and the missing accessible name
  ```
- **Scenario:** Tokens and the gallery are pinned
  ```gherkin
  @TC-08g @proof:golden @venue:gate
  Given the gallery composition of internal/ui/gallery
  When every kit control is drawn in every state, in en and zh, light and dark
  Then each page equals its committed golden
  And the on-screen name is "dsh" with a neutral mark (owner default)
  ```
- **Scenario:** The composed web profile is pinned
  ```gherkin
  @TC-14g @proof:golden @venue:gate
  Given the "web" profile composition
  When it is composed
  Then the result equals boot/profile/testdata/composed.golden
  ```

---

# Phase 5: DH-S-21 Chat, Transcript, Approvals and the Assembled Web Product

Implementation-plan Phase 4, Stages 4.1-4.12 and the gate rows of 4.13; impl.md steps
21.1-21.11. C76 `ui.render` (the sole sanitizer), C77 composer, C78 chat planner, C79
transcript, C80 tool cards, inline approvals and session grants, the late question
card, the live session list, the directory chooser, the embedded asset audit and the
assembled `dsh web` (flows F1, F3, F4, F4b, F6, F7). Gate rows: TC-11g, TC-12g,
TC-13a, TC-13s, TC-14a, TC-14s, TC-15s. Authoring checks for DH-E-UICONV-2 (S48),
DH-E-UICONV-4 (S39), DH-E-UICONV-5 (S32).

### Setup
- **Type**: compose
- **Compose file**: none is created. Drafts, session grants, late answers and the
  assembled host persist to `service:sqlite-embedded` and are served on
  `service:loopback-http` by a `service:dsh-process` child; all are self-provisioned
  in-test and architecture.md test-plan rule 6 forbids docker, so
  `tests/e2e/dh-s-21-chat-web-product/docker-compose.yml` is deliberately not written.
  The env-var-set path is the CI `harness` job below; it starts no containers.
- **Local**: `go -C src/harness test -race -shuffle=on ./internal/ui/... ./internal/human/... ./internal/host/... ./internal/boot/... ./cmd/dsh/...`;
  then `tools/harness-gate/lanes/win.ps1` and `lanes/wsl.sh`.
- **CI runner**: GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
  `.github/workflows/ci.yml`.
- **Secrets**: none.
- **Pre-test bootstrap**: none.
- **Gate provisioning**: no connection env-var is defined, so the unset path is the
  only path. `service:sqlite-embedded` and
  `service:loopback-http` as in Phase 2; `service:tempfs` for the directory chooser;
  `service:dsh-process` for TC-14s is the binary built by `testkit/dshbin` into
  `t.TempDir()` and started by `testkit/launcher` as `dsh web --port 0 --no-open` on a
  `testkit/temphome` home with the replay layer, reaped by `testkit/procwait`
  (plan Stage 4.12). This path never calls `browser.Require` and never reads
  `DSH_BROWSER`, so it runs on a gate host with no Chrome. Each helper fails the test
  (never skips) when it cannot provision. The browser-aware `internal/testkit/web`
  harness (`web.Start`, which calls `browser.Require(t)` and opens a browser profile,
  plan Stage 4.13) is used in the gate **only** by TC-15s, where it is given a stub
  `dsh` and the stub browser of plan Stage 1.5 built from test sources; with a real
  browser it is used only in the provided-browser venues (Phase 6 TC-16s, Phases 7-9).

### Scenarios

#### Feature: Model and tool text is rendered safely (Stage 4.1, TC-11g)

- **Scenario:** The sanitizer corpus
  ```gherkin
  @TC-11g @proof:golden @venue:gate @edge
  Given the hostile inputs of internal/ui/render/testdata/corpus/*
  When each is rendered through ui.render
  Then the output equals its golden
  And no output contains "script", "iframe", "form", "on*" attributes, "style", "id", "hx-*", "data-*" or a "javascript:" URL
  And every rendered fragment carries "hx-disable"
  ```
- **Scenario:** A pasted script is inert
  ```gherkin
  @TC-11g @proof:in-process @venue:gate @edge
  Given a user message containing "<script>alert(1)</script>" and an "<img onerror>" tag
  When the transcript renders it
  Then the page shows the text literally and contains no executable element
  ```

#### Feature: Composer and drafts (Stage 4.2, TC-13a, TC-13s)

- **Scenario:** A stale draft save is refused
  ```gherkin
  @TC-13s @proof:service:sqlite-embedded @proof:service:loopback-http @venue:gate @edge
  Given a draft at Rev 3 on a temp home
  When two tabs save, the second carrying Rev 3 after the first moved it to Rev 4
  Then the second save answers 409 and the stored text is the first tab's
  ```
- **Scenario:** One request id per send
  ```gherkin
  @TC-13a @proof:in-process @venue:gate
  Given the composer form
  When it is rendered twice for the same send
  Then the minted request id is the same within one form and different across sends
  ```

#### Feature: Transcript and stream render the same thing (Stages 4.3-4.5, TC-12g)

- **Scenario:** Page and stream equivalence
  ```gherkin
  @TC-12g @proof:golden @venue:gate
  Given a replayed session with text, two tool calls and one approval
  When the transcript is rendered as a full page and, separately, assembled from its stream fragments
  Then both equal ui/transcript/testdata/<case>.golden
  ```
- **Scenario:** The live tail is throttled and settles
  ```gherkin
  @TC-13a @proof:in-process @venue:gate
  Given deltas arriving faster than LiveMinInterval on the fake clock
  When the live tail runs
  Then fragments are coalesced to at most one per interval and the final message replaces the partial one
  ```

#### Feature: Tool cards tell the truth (Stage 4.6, TC-12g)

- **Scenario:** Tool card states, including outcome unknown
  ```gherkin
  @TC-12g @proof:golden @venue:gate @edge
  Given tool-call facts for preparing, running, succeeded, failed, rejected and interrupted by a host restart
  When the cards are rendered
  Then each equals ui/toolcard/testdata/<state>.golden
  And the restart case reads "outcome unknown", never "succeeded"
  ```

#### Feature: Approvals, grants and late answers (Stages 4.7, 4.8, TC-13a, TC-13s)

- **Scenario:** "Allow once" is the default and a second answer is told it was settled
  ```gherkin
  @TC-13a @TC-13s @proof:service:sqlite-embedded @proof:service:loopback-http @venue:gate @edge
  Given an approval waiting on a temp home
  When the card is rendered
  Then the option set is "Allow once" (default), "Allow for this session", "Reject"
  When tab B answers "Allow once" and tab A posts "Reject" for the same iid
  Then Registry.Answer ran once and tab A receives the settled notice
  ```
- **Scenario:** A late answer after restart becomes one user message
  ```gherkin
  @TC-13s @proof:service:sqlite-embedded @venue:gate @edge
  Given a timed question whose tool result is pending and the host restarted (question.Service.Restore)
  When POST /sessions/{sid}/questions/{call} is sent
  Then the inbox holds one user message naming the call
  And a second answer answers 409 "question/reply-queued"
  ```
- **Scenario:** Grants are listed and revoked
  ```gherkin
  @TC-13s @proof:service:sqlite-embedded @venue:gate
  Given a session grant for directory S
  When the grants panel is read and the grant is revoked
  Then the list holds one grant and then none, and the log holds "grant/ended" with "revoked"
  ```

#### Feature: Session list and directory chooser (Stages 4.9, 4.10)

- **Scenario:** The live session list updates and filters
  ```gherkin
  @TC-13s @proof:service:sqlite-embedded @venue:gate
  Given two sessions of the owner and one of another principal
  When a session's turn starts and ends
  Then the list shows only the owner's two and the status precedence of the nav row is applied
  ```
- **Scenario:** Add workspace through the chooser stays inside roots
  ```gherkin
  @TC-06s @proof:service:tempfs @venue:gate @edge
  Given a t.TempDir root with a nested directory and an escaping symlink
  When the chooser selects the nested directory and then the symlink
  Then the first is added as a workspace and the second is refused
  ```

#### Feature: The assembled product (Stages 4.11-4.13 gate rows, TC-14a, TC-14s, TC-15s)

- **Scenario:** Inventory equals composition and assets fit the budget
  ```gherkin
  @TC-14a @proof:in-process @venue:gate @edge
  Given the embedded tree of the built product
  When the asset audit runs
  Then every served asset is in the manifest, every manifest entry is served, and the total is under the byte budget
  ```
- **Scenario:** Readiness before the URL
  ```gherkin
  @TC-14s @proof:service:dsh-process @venue:gate @edge
  Given the dsh binary built by testkit/dshbin and a fresh home from testkit/temphome
  And DSH_BROWSER unset and no Chrome installed on the gate host
  When testkit/launcher starts "dsh web --port 0 --no-open" on that home with the replay layer
  And standard output prints the launch URL
  Then an immediate GET / on that URL answers 200 with the shell page, never a refused connection
  And the host log shows readiness before the URL line
  And no browser preflight ran, so the scenario passes on a browser-free gate host
  ```
- **Scenario:** The browser-lane harness fails on its tripwires
  ```gherkin
  @TC-15s @proof:service:dsh-process @venue:gate @edge
  Given the WEBAPP-6 harness with a stub dsh binary and a stub browser
  When the stub drops one stream event, logs one script error, or leaves one recording entry unused
  Then each run fails and writes a screenshot, the page HTML, the console log and the host log under its artifact directory
  When no browser is configured for the harness
  Then the harness reports its scenarios failed with "browser/unavailable", not skipped
  ```
- **Scenario:** Authored-only conversation scenarios are indexed for later stages
  ```gherkin
  @DH-E-UICONV-2 @DH-E-UICONV-4 @DH-E-UICONV-5 @proof:service:go-toolchain @venue:gate
  Given their scenario files under src/harness/internal/testkit/scenarios
  When "go vet -tags scenario ./internal/testkit/scenarios" runs
  Then they compile
  And test/harness/acceptance-index.yaml lists DH-E-UICONV-2 under DH-S-48, DH-E-UICONV-4 under DH-S-39 and DH-E-UICONV-5 under DH-S-32
  ```

---

# Phase 6: Keyless Browser Lane

Implementation-plan Stage 3.3 (its Chromium "stalled" row) and Stage 4.13; impl.md step
21.12; DH-D-WEBAPP-6, flows F1..F7 with tripwires (TC-16s). The lane is a required check
for closing DH-S-21 but **never a gate row** (M3-C-15): the gate hosts have no browser.
Everything runs against the real built `dsh web` with the replay layer and no key.

### Setup
- **Type**: lab-bare-metal
- **Why this type**: the required proof TC-16s is `service:chromium`, a **provided**
  service (architecture.md "Provided services": hosted `ubuntu-latest` and
  `windows-latest` with Chrome preinstalled for `browser-lane`; a pinned Chrome for
  Testing in `DSH_BROWSER` on lane machines). A provided service is never `inline` and
  cannot be self-provisioned in-test, so its venue is a provisioned machine whose
  preflight fails the run. The lane stays its own venue (`@venue:browser-lane`): it is
  a required check for closing DH-S-21, never a gate row (M3-C-15). Only the golden
  workflow check below (`@venue:gate`) and TC-15s (Phase 5) run in the gate.
- **Run contract** (resolves the iteration-1 open question; no new build tag): the
  TC-16s tests are in `src/harness/internal/testkit/web/lane_test.go` under the
  repository's existing `//go:build scenario` tag, so the gate's untagged
  `go test ./...` compiles only TC-15s and never needs a browser. The lane runs
  `go -C src/harness test -tags scenario -count=1 -json -run '^TestLane' ./internal/testkit/web/...`
  and passes only when the process exits 0 and every `TestLane*` reports `pass` (a
  `skip` or `fail` turns the job red).
- **Local**: install Chrome for Testing at the pinned major, set `DSH_BROWSER` to its
  binary, then run the run-contract command from the repository root. On Windows the
  same command runs in PowerShell with `$env:DSH_BROWSER`.
- **CI runner**: primary venue is GitHub-hosted `ubuntu-latest` and `windows-latest`,
  workflow `.github/workflows/harness-browser-lane.yml` (jobs `lane-linux`,
  `lane-windows`) on pull requests touching `src/harness/**`; a workflow step exports
  the image's preinstalled Chrome as `DSH_BROWSER`. Operator re-runs on the lane
  machines use ADO pool `forge-lab-hw` or GitHub self-hosted labels
  `[self-hosted, linux, wsl, dsh-lane-wsl, dsh-chrome-cft]` and
  `[self-hosted, windows, dsh-lane-win, dsh-chrome-cft]`, with the pinned Chrome for
  Testing path in `DSH_BROWSER`.
- **Secrets**: the lane's tests read **no** secret, model key, token or certificate,
  and the hosted workflow declares `permissions: contents: read`, no `environment:` and
  no `secrets.*` reference (pinned by the golden scenario below). Lab re-runs need only
  runner registration: Azure Key Vault `kv-forge-dsh-lab`, entry `dsh-lab-runner-token`,
  surfaced through ADO variable group `dsh-m3-lab`; GitHub environment
  `dsh-m3-browser-lane` with secret `DSH_LAB_RUNNER_TOKEN`, used by the runner host
  only and never passed to a test step.
- **Pre-test bootstrap**: `go -C src/harness build -o $DSH_BIN ./cmd/dsh`; export
  `DSH_BROWSER` from the image's Chrome path (or the pinned Chrome for Testing path on
  a lane machine); `DSH_TEST_RECONNECT_SCALE=0.05`.
- **Gate provisioning**: not applicable to TC-16s (provided service). The parts the
  test does provision itself: `dsh` (`testkit/dshbin` when `DSH_BIN` is unset;
  `web.Start` gives a temp `DSH_HOME`, port 0 and the replay layer) and a fresh browser
  profile in a temp directory. When the browser is absent or too old,
  `browser.Require` calls `Fatal` with `browser/unavailable` or `browser/too-old`
  (never `Skip`), the job is red and the DH-S-21 record reads
  `not run (service:chromium preflight failed)`.

### Scenarios

#### Feature: F1..F7 in headless Chromium with tripwires (TC-16s)

- **Scenario:** One live turn with a tool call, a reload mid-stream and a cancel
  ```gherkin
  @TC-16s @DH-D-WEBAPP-6 @proof:service:chromium @venue:browser-lane @evidence:replay @browser:chromium
  Given dsh web started by web.Start with the replay recording "smoke"
  And headless Chromium from DSH_BROWSER with a fresh profile, signed in through the launch URL
  When a prompt is sent, the page is reloaded while the answer streams, and the next turn is cancelled
  Then the transcript equals the session export, every seq once and in order
  And the tool card goes from "preparing" to its result
  And the cancelled turn reads "cancelled"
  And the tripwire record {ConsoleErrors, UnusedRecordings, Resets} has every field empty
  And no request left loopback and no process or directory is left behind
  ```
- **Scenario:** The lane carries no secret
  ```gherkin
  @TC-16s @proof:golden @venue:gate
  Given the committed .github/workflows/harness-browser-lane.yml
  When the workflow test reads it
  Then no step references "secrets.", both ubuntu-latest and windows-latest are listed, and the three control builds of TC-19s are expected to fail
  And the parsed job list equals browser-lane.golden
  ```
- **Scenario:** Approval and a session grant through the page
  ```gherkin
  @TC-16s @proof:service:chromium @venue:browser-lane @evidence:replay @browser:chromium
  Given a replay that asks one approval for a write in sibling directory S
  When "Allow for this session" is chosen and a second write in S is replayed
  Then the second write shows no prompt and its card reads "allowed-by-grant"
  ```
- **Scenario:** The stream gives up visibly ("stalled")
  ```gherkin
  @TC-16s @proof:service:chromium @venue:browser-lane @evidence:replay @browser:chromium @edge
  Given a faultserver proxy (testkit/faultserver) in front of the host that ends every stream at once
  And DSH_TEST_RECONNECT_SCALE shrinking the reconnect delays
  When the page retries ReconnectGiveUp times
  Then the page shows "not live, reload" and makes no further stream request by itself
  When the fault is removed and "try again" is chosen
  Then the stream resumes from its cursor with no gap
  ```
- **Scenario:** Directory chooser and language switch
  ```gherkin
  @TC-16s @proof:service:chromium @venue:browser-lane @evidence:no-model @browser:chromium
  Given a temp workspace root
  When a workspace is added with the chooser and the language is switched to zh
  Then the workspace is listed and every visible label comes from the zh catalogue
  ```
- **Scenario:** A missing browser fails the lane
  ```gherkin
  @TC-16s @proof:service:chromium @venue:browser-lane @edge
  Given DSH_BROWSER pointing at a path that does not exist
  When the lane runs
  Then every lane test fails with "browser/unavailable" and the job is red
  ```

---

# Phase 7: Lane-Machine Runs for DH-S-20 and DH-S-21

Implementation-plan Stage 3.14 (gallery walk), Stage 4.14 (guarded two-process web
scenarios) and Stage 4.15 (the DH-S-21 record); impl.md step 21.13 and the S20 and S21
manual checks. DH-E-HUMAN-2 (TC-17b) and DH-E-BOOT-2 (TC-18b) are the second and third
guarded scenarios of M3-DOD-7. The S21 keyless lane (Phase 6) must be green on the
same commit before the DH-S-21 record is closed.

### Setup
- **Type**: lab-bare-metal
- **Local**: inside WSL on the operator's lane machine:
  `harness-gate entry --story harness:DSH-M3`, then
  `harness-gate guarded --story harness:DSH-M3 --stage DH-S-21 --lane wsl --evidence docs/stories/harness-DSH-M3/evidence/runs/DH-S-21-guarded-<sha7>.txt`,
  which runs `TestSignedInRoutePreflight`, then `human_creator_scenario_test.go`
  (DH-E-HUMAN-2) and `TestTwoProcessesOnOneHomeAndOneProfile` (DH-E-BOOT-2,
  `DSH_SCENARIO_BOOT2_PROFILE=web`). Manual walks use the lane Chrome from `DSH_BROWSER`
  against `dsh web` on a scratch home.
- **CI runner**: ADO agent pool `forge-lab-hw`; GitHub self-hosted runner labels
  `[self-hosted, linux, wsl, dsh-lane-wsl, dsh-signed-in-claude, dsh-chrome-cft]`;
  `workflow_dispatch` of `.github/workflows/harness-scenarios.yml` with `stage: DH-S-21`.
- **Secrets**: Azure Key Vault `kv-forge-dsh-lab`, entry `dsh-lab-runner-token`,
  through ADO variable group `dsh-m3-lab`; GitHub environment `dsh-m3-guarded-s21` with
  secret `DSH_LAB_RUNNER_TOKEN`. No model key: the signed-in Claude Code route only.
- **Pre-test bootstrap**: `harness-gate entry --story harness:DSH-M3` (exit 0);
  `harness-gate require --stage DH-S-21`; build `dsh`, the scenario build
  (the guarded gate's `go -C src/harness build -tags testhook -o $DSH_BIN ./cmd/dsh`) and the scenario
  driver whose `human2-sdk` verb is HUMAN-2's SDK program (built by the guarded gate);
  export the `DSH_SCENARIO_HUMAN2_*` templates of
  `tools/harness-gate/inputs/guarded-dh-s-21.env` and its `DSH_SCENARIO_BOOT2_*` templates (their probe and control are in that testhook build only).
- **Gate provisioning**: not applicable (lab). A failed signed-in, browser or WSL-home
  preflight fails the run and records `not run (<service> preflight failed)`; a
  HUMAN-2 run with any of its four legs not run records `not run` naming the leg, and
  DH-D-HUMAN-1 stays `built`, not `done`.

### Scenarios

#### Feature: Only the creator answers (DH-E-HUMAN-2, interaction-credentials.md)

- **Scenario:** With an SDK client and a browser connected, only the creator answers; with nobody, the answer is no
  ```gherkin
  @DH-E-HUMAN-2 @TC-17b @proof:service:model-route-claude-code @proof:service:chromium @proof:service:dsh-process
  @venue:guarded @evidence:real-model @platform:linux-wsl @browser:chromium
  Given a real SDK program (DSH_SCENARIO_HUMAN2_SDK) that starts dsh on an empty scratch home and creates a session whose one tool always asks
  And a second dsh web host on the same home (DSH_SCENARIO_HUMAN2_WEB) driven in Chromium after browser.Preflight
  And [binding] the signed-in Claude Code route instead of a model API key
  When (1) the model calls the tool, the browser tries to answer, then the SDK program allows
  And (2) the SDK program stops replying and the turn is cancelled
  And (3) the same session runs with "dsh headless --json" (DSH_SCENARIO_HUMAN2_HEADLESS) with no controlling terminal
  And (4) it runs again with "dsh headless" in a real terminal (DSH_SCENARIO_HUMAN2_TERMINAL) and the prompt is answered "deny"
  Then (1) the browser's answer is refused as not its own and the call waits; the SDK answer lets it run; the decided record names the "sdk" channel
  And (2) the outcome is "cancelled"
  And (3) no answerer is registered, the outcome is "unavailable" and the tool body never ran
  And (4) the "cli" answerer shows the prompt, the outcome is "rejected" with the "cli" channel, and the tool body never ran
  # Cleanup: stop both hosts, delete the home; keep the session export and both logs on failure
  ```

#### Feature: Two processes on one home and one profile (DH-E-BOOT-2, boot.md)

- **Scenario:** Two processes on one home and one profile do not lose or half-apply an edit
  ```gherkin
  @DH-E-BOOT-2 @TC-18b @proof:service:dsh-process @venue:guarded @evidence:no-model @platform:linux-wsl
  Given a scenario build with two probe entries, each with a test-only control hook calling config.Service.Apply
  And two dsh web processes A and B on different ports on one scratch home, profile "web" (DSH_SCENARIO_BOOT2_PROFILE), reload enabled
  And a dsh headless process C on the same home with its own profile
  And [binding] Linux (WSL) only; the Windows 11 leg is not owed in M3 (decision platforms-windows-wsl)
  When (1) A's hook changes probe 1
  And (2) at the same moment A's and B's hooks change different fields of probe 2
  And (3) a syntax error is saved into the profile layer by hand
  And (4) it is corrected
  And (5) A is killed while holding the lock (the hook delays the write) and B's hook edits
  Then after (1) B reports the new value within two seconds with its process id and probe 2's start count unchanged, and C reports no change
  And after (2) the layer file holds both fields and both processes report both
  And after (3) both report a rejection with the same file, line and column and neither probe restarted
  And after (4) the edit applies in both
  And in (5) B's edit succeeds within the lock bound and the file parses
  # Cleanup: stop the processes; delete the home; on failure keep the layer file, its backups and both logs
  ```
- **Scenario:** The S21 guarded batch refuses before entry
  ```gherkin
  @proof:golden @venue:gate @edge
  Given tools/harness-gate/testdata/entry/m3/m2_open/ and a guardedRun for stage DH-S-21, lane wsl
  When the first gate runs
  Then it is named "entry", returns an error and its output equals testdata/guarded/m3_refused.golden
  ```

#### Feature: S20 and S21 manual checks (TC-26m)

- **Scenario:** Gallery walk in Chromium
  ```gherkin
  @TC-26m @proof:service:chromium @venue:acceptance @manual @browser:chromium @evidence:no-model
  Given dsh web on a scratch home serving /gallery and the lane Chrome from DSH_BROWSER
  When the operator walks every kit control in en and zh, light and dark, with keyboard only
  Then each control matches its golden state, focus is always visible, and no console error appears
  And the record row reads "manual" with the Chrome version; Safari reads "not run (macos-return-stage)"
  ```
- **Scenario:** Real prompt, approve, reject and grant through the page
  ```gherkin
  @TC-26m @proof:service:chromium @proof:service:model-route-claude-code @venue:acceptance @manual @browser:chromium @evidence:real-model
  Given dsh web on a scratch home with the signed-in route and a workspace with sibling directory S
  When the operator sends a real prompt that writes in S, rejects once, allows once, and then allows for the session
  Then the reject leaves no file, the allow-once writes once, and the grant suppresses the next prompt in S
  And the record row reads "manual"
  ```
- **Scenario:** Reload mid-stream and a pasted script stay safe
  ```gherkin
  @TC-26m @proof:service:chromium @venue:acceptance @manual @browser:chromium @evidence:replay @edge
  Given a replayed long answer streaming in Chromium
  When the operator reloads mid-stream and then pastes "<script>alert(1)</script>" into the composer and sends it
  Then the reloaded page continues the answer without duplicated text
  And the pasted text is shown literally and no dialog opens
  ```
- **Scenario:** The DH-S-21 record closes only with both guarded rows and the lane
  ```gherkin
  @proof:golden @venue:gate
  Given the committed docs/stories/harness-DSH-M3/evidence/DH-S-21.md
  When "harness-gate ready --story harness:DSH-M3 --stage DH-S-21 --built" runs
  Then it passes only when steps 21.1..21.13 are built, DH-E-HUMAN-2 reads passed with evidence real-model, DH-E-BOOT-2 reads passed with evidence no-model, both with committed run artifacts, and the manual rows are present
  And the open list of closure.md names every deliverable not yet done
  ```

---

# Phase 8: DH-S-22 Acceptance in Chromium without a Real Model

Implementation-plan Phase 5, Stages 5.1-5.8; impl.md steps 22.1-22.8. Fourteen scenarios
run with replay or no model (tech-spec sec. 4.2): WEBAPP-5 (TC-19s), HOST-1 (TC-21s),
HOST-2 and API-2 (TC-22s), BOOT-1 (TC-23s), and API-1, GOUISTACK-1, GOUISTACK-2,
UICORE-1, UICORE-2, UICORE-3, UIKIT-1, UIKIT-2, UICONV-1, UICHAT-5 (TC-20s). Each run
starts with `harness-gate entry --story harness:DSH-M3 --stage DH-S-22` and is driven by
its Godog feature under `src/harness/test/e2e/harness-DSH-M3/`; the run output lands at
`docs/stories/harness-DSH-M3/evidence/runs/DH-S-22-<id>-<sha7>.txt`.

### Setup
- **Type**: lab-bare-metal
- **Local**: on the lane machine (Windows with WSL), after
  `harness-gate entry --story harness:DSH-M3 --stage DH-S-22`:
  `go -C src/harness test -tags e2e -count=1 -run '<Feature>' ./test/e2e/harness-DSH-M3/...`
  with `DSH_BIN`, `DSH_BROWSER` (pinned Chrome for Testing) and the per-scenario inputs
  of the env-var table. Step 22.1 (WEBAPP-5) runs instead on fresh hosted runners
  through `.github/workflows/harness-scenarios.yml` input `scenario: DH-E-WEBAPP-5`.
  HOST-2 and API-2 need the E5 second machine on the same network; BOOT-1 runs once on
  the Windows 11 host and once under WSL.
- **CI runner**: ADO agent pool `forge-lab-hw`; GitHub self-hosted runner labels
  `[self-hosted, linux, wsl, dsh-lane-wsl, dsh-chrome-cft]` and
  `[self-hosted, windows, dsh-lane-win, dsh-chrome-cft]`; for TC-22s additionally
  `[self-hosted, linux, dsh-e5-second-machine, dsh-chrome-cft]`; for 22.1 GitHub-hosted
  `ubuntu-latest` and `windows-latest`. All via `workflow_dispatch` of
  `.github/workflows/harness-scenarios.yml`.
- **Secrets**: Azure Key Vault `kv-forge-dsh-lab`, entries `dsh-lab-runner-token` and
  `dsh-e5-tls-pair` (E5 test certificate and its renewed pair), through ADO variable
  group `dsh-m3-lab`; GitHub environment `dsh-m3-s22` with secrets
  `DSH_LAB_RUNNER_TOKEN` and `DSH_E5_TLS_PAIR`. The pair is written to a temp
  directory and passed only by path through `DSH_SCENARIO_HOST2_PAIR` and
  `DSH_SCENARIO_HOST2_RENEWED`; the machine name and address come from
  `DSH_SCENARIO_HOST2_NAME` and `DSH_SCENARIO_HOST2_ADDR`, the proxy from
  `DSH_SCENARIO_HOST2_PROXY_URL`. No model key (replay or no model only).
- **Pre-test bootstrap**: `harness-gate entry --story harness:DSH-M3 --stage DH-S-22`
  (exit 0); `go -C src/harness build -o $DSH_BIN ./cmd/dsh`; for TC-22s install the E5
  certificate into the second machine's trust store by the runbook step named in
  `evidence/DH-S-22.md`.
- **Gate provisioning**: not applicable (lab). `browser.Require` fails, never skips;
  an absent E5 records HOST-2 and API-2 `not run (E5 absent)` (M3-R-04) and 22.2 stays
  open. The bridge `bridge_test.go` fails on any `skip`.

### Scenarios

#### Feature: Keyless lane on a clean runner (22.1, DH-E-WEBAPP-5, app-web.md)

- **Scenario:** The keyless browser lane runs on a clean runner and fails when it should
  ```gherkin
  @DH-E-WEBAPP-5 @TC-19s @proof:service:chromium @venue:acceptance @evidence:replay @browser:chromium @platform:linux @platform:windows
  Given [binding] fresh GitHub-hosted ubuntu-latest and windows-latest runners with Go and the image's Chromium, no Node, no model key, no network beyond loopback
  And the built binary and the smoke scenario (one live turn with a tool call, a reload mid-stream, a cancel)
  And three control builds: one drops a stream event, one whose page logs a script error, one whose recording has an unused entry
  When the lane runs against the real build, then once against each control, then on a runner without a browser
  Then the real build passes with no request leaving the machine and no process or directory left behind
  And each control fails and its artifact directory holds a screenshot, the page HTML, the console log and the host log
  And [binding] the run without a browser fails with "browser/unavailable" and is never counted as passed
  And the record holds one row per OS leg, "Linux" and "Windows"
  # Cleanup: remove artifacts after review; if a control passed, keep its artifacts (the tripwire is broken)
  ```

#### Feature: Sign-in, host reuse and other origins (22.2, DH-E-HOST-1, host-telemetry.md)

- **Scenario:** A real browser is signed in by dsh, a second dsh reuses the host, and other origins are refused
  ```gherkin
  @DH-E-HOST-1 @TC-21s @proof:service:chromium @proof:service:windows-host @venue:acceptance @evidence:no-model @browser:chromium
  Given [binding] the built binary on the Windows desktop and on Linux under WSL; a fresh home; headless Chromium (DSH_BROWSER) opening the links dsh prints, with every host started under a layer that sets host.launch open: false
  And a second local web server on another port serving a cross-site form and a script
  And a host name that resolves to the loopback address (DSH_SCENARIO_HOST1_ALIAS)
  When (1) dsh runs
  And (2) the page is reloaded and the printed URL is pasted into a private window
  And (3) dsh runs again in another terminal
  And (4) the host restarts and the page reloads
  And (5) the second server's page submits the form and fetches a UI page, then the UI is loaded through the alias
  And (6) one browser signs out
  And (7) the second server is opened at the loopback address and the cookies it receives are recorded
  Then (1) the UI shows with no token in the address bar or history
  And (2) the reload works and the pasted URL is refused
  And (3) a new tab opens on the same host, no second listener exists and the second process exits 0
  And (4) the page loads without a new token
  And (5) all three are refused with 403
  And (6) only that browser is signed out
  And (7) the observation is recorded as the answer to the cookie question, not a pass or fail
  # Cleanup: stop the host and both servers, delete the home and the browser's site data; if step 5 was not refused keep the request log and the browser version
  ```

#### Feature: Network listener and remote admission (22.2, DH-E-HOST-2, DH-E-API-2)

- **Scenario:** A network listener refuses plain HTTP, serves TLS, works behind a path prefix, and picks up a new certificate
  ```gherkin
  @DH-E-HOST-2 @TC-22s @proof:service:second-machine @proof:service:trusted-tls-proxy @proof:service:chromium @venue:acceptance @evidence:no-model @browser:chromium
  Given two machines on one network (E5) and a certificate the second machine's browser trusts (path in DSH_SCENARIO_HOST2_PAIR)
  And a real reverse proxy that strips a path prefix (DSH_SCENARIO_HOST2_PROXY, DSH_SCENARIO_HOST2_PROXY_URL)
  And the built binary and a fresh home on the first machine
  When (1) dsh starts with a network bind and no TLS
  And (2) it starts with TLS and the name as a trusted host, and the printed URL is opened on the second machine
  And (3) seven tabs are opened
  And (4) the certificate files are replaced with the renewed pair (DSH_SCENARIO_HOST2_RENEWED) while tabs are open
  And (5) the proxy is put in front and the UI is opened under the prefix
  Then (1) start-up fails with a message naming the flag and nothing listens
  And (2) the UI loads, the cookie is Secure, directory browsing works, the "open in" action is absent and its route answers 404
  And (3) all seven update, over HTTP/2
  And (4) a new connection presents the new certificate without a restart
  And (5) pages, assets, forms and the event stream work under the prefix and the token redirect stays inside it
  # Cleanup: stop the host and proxy, remove the certificate from the trust store, delete the home
  ```
- **Scenario:** A browser on another machine is admitted only by the stated path
  ```gherkin
  @DH-E-API-2 @TC-22s @proof:service:second-machine @proof:service:chromium @venue:acceptance @evidence:no-model @browser:chromium @edge
  Given two machines (E5), a test certificate, the built binary and Chromium on the second machine
  When (1) dsh starts bound to the wildcard address
  And (2) it starts bound to the network address without TLS
  And (3) it starts with TLS and the launch URL is opened from the second machine
  And (4) from that browser a page of another origin posts to the host, a page from another port of the host's own name posts the same form and opens the terminal socket, and the host is requested by a name not on the allow-list
  And (5) the UI is opened without a token in a fresh profile
  Then (1) and (2) fail at start-up naming the cause
  And (3) shows the UI with live updates, no token in the address bar and no policy violation in the console
  And (4) and (5) are refused and change nothing; the same-site post is refused although the browser sent the cookie
  # Cleanup: stop the host, delete the home, the certificate and the profiles
  ```

#### Feature: A launch that cannot serve fails loudly (22.3, DH-E-BOOT-1, boot.md)

- **Scenario:** A launch that cannot serve fails loudly, and one that can serve does
  ```gherkin
  @DH-E-BOOT-1 @TC-23s @proof:service:windows-host @proof:service:linux-scratch-home @proof:service:chromium @venue:acceptance @evidence:no-model @platform:windows @platform:linux-wsl
  Given the binary built from a recorded commit, on Windows 11 and on Linux (two required legs)
  And an empty temporary home, profile "web", and a second program holding the HTTP port (DSH_SCENARIO_BOOT1_HTTP)
  And an overlay file giving one optional tool entry an invalid config value (DSH_SCENARIO_BOOT1_OPTIONAL)
  When (1) dsh launches with the overlay while the port is held
  And (2) the port is released and dsh launches again with the overlay
  And (3) the UI's first page is requested in Chromium with the launch token
  And (4) the termination signal is sent
  Then (1) the process exits 78 within the start-up bound; stderr names the HTTP entry as required with the bind error, the optional entry with the overlay's file, line and column, and the diagnostic file's path; stdout is empty; no child process remains
  And (2) the process reaches readiness with one warning naming the optional entry
  And (3) succeeds
  And after (4) the process exits 0 and the port is free
  # Cleanup: stop the port holder, delete the home; if a process survives record its goroutine dump, kill it and keep the home and logs
  ```

#### Feature: The event stream across cut, park and restart (22.4, TC-20s)

- **Scenario:** A browser shows every event once across a network cut, a parked tab and a host restart
  ```gherkin
  @DH-E-API-1 @TC-20s @proof:service:chromium @venue:acceptance @evidence:replay @browser:chromium
  Given the built dsh in its web profile on loopback with a temporary home; Chromium; a replayed session producing text, two tool calls and one approval
  When (1) a session is created in the UI and the prompt is submitted twice by double-click
  And (2) the connection is cut and restored during the answer
  And (3) tabs are opened until the first is parked, then it is shown again
  And (4) the tool call is approved
  And (5) the host is killed during the second tool call and started again, reloading nothing
  Then the transcript in the first tab equals the session export: every seq once, in order
  And there is one user message for the double-click, and the partial answer continues after (2)
  And the parked tab says so and has no gap after (3)
  And after (5) the turn is shown closed as interrupted with the tool outcome unknown and no stale partial text
  # Cleanup: close the session, stop the host, delete the home and profile; on failure keep the export, host log and network log
  ```
- **Scenario:** A real browser resumes the stream in all three ways
  ```gherkin
  @DH-E-GOUISTACK-1 @TC-20s @proof:service:chromium @venue:acceptance @evidence:replay @browser:chromium @edge
  Given the built binary with the replay provider, a temporary home, Chromium, and a session producing a long answer
  When (a) the connection is cut and restored
  And (b) the host answers 503 to one reconnect (testkit/faultserver), so the script must create a new EventSource
  And (c) the host process is stopped and started again
  Then in each case the transcript holds every seq once and in order
  And the request log shows "Last-Event-ID" in (a) and "after" in (b)
  And the partial message continues or is replaced by the final one
  And no "htmx:oobErrorNoTarget" is raised for a region that is on the page
  # Cleanup: close the session, stop the host, delete the home; on failure keep the export and network log
  ```
- **Scenario:** Seven tabs over plain HTTP stay usable
  ```gherkin
  @DH-E-GOUISTACK-2 @TC-20s @proof:service:chromium @venue:acceptance @evidence:replay @browser:chromium @edge
  Given the binary on its default plain-HTTP loopback listener, Chromium and one terminal open
  When seven tabs are opened on running sessions, the first is brought to the front and a button is pressed in it
  Then the press is answered within the UI's response budget
  And no more streams are open than the cap (StreamsPerPeer 4)
  And parked tabs say so and resume with no gap when shown
  And the terminal keeps echoing throughout
  # Cleanup: close the tabs and sessions, stop the host, delete the home
  ```

#### Feature: Feature lifecycle, reconnect and keyboard (22.5, 22.6, TC-20s)

- **Scenario:** A feature appears and disappears in an open page, and a new release is announced
  ```gherkin
  @DH-E-UICORE-1 @TC-20s @proof:service:chromium @venue:acceptance @evidence:replay @browser:chromium
  Given dsh web on loopback with a temporary home; Chromium with script enabled and a second profile with script disabled
  And a test component contributing one button to "shell.header" and one panel to "shell.aside"
  When (1) a session is opened in both profiles
  And (2) a half-finished line is typed into a plain form field
  And (3) the component is disabled in the writable configuration layer, then enabled
  And (4) the host stops and a build of another revision starts on the same home
  Then (1) both profiles show the transcript and can send a prompt
  And (3) without a reload the button and panel vanish and return in the scripted profile, the typed text is kept, and no console error is logged
  And (4) the page shows "host not reachable", reconnects, shows the reload prompt, and reload gives a page from the new build
  # Cleanup: restore the layer, stop the host, delete the home and both profiles
  ```
- **Scenario:** A page reconnects through every kind of interruption without losing input or layout
  ```gherkin
  @DH-E-UICORE-2 @TC-20s @proof:service:chromium @venue:acceptance @evidence:replay @browser:chromium @edge
  Given dsh web with the replay provider; a 1600 px wide Chromium window signed in as the owner on a long replay session; a second profile of the same owner
  And through the driver, #main is scrolled to scrollTop 1200, the aside pane is resized by dragging its splitter to 420 px wide, and nav is collapsed to its 56 px rail
  And the driver reads back #main.scrollTop, the aside's getBoundingClientRect().width and the nav width before any interruption, as the baseline
  When (1) offline, a form is submitted; online, it is submitted again
  And (2) the tab is hidden longer than the grace period and shown
  And (3) the second profile signs the browser out
  And (4) it signs in again and reloads
  And (5) the session is opened in the second profile
  And (6) a test build whose renderer fails on one marked event receives that event
  And (7) a faultserver proxy ends every stream at once; after the give-up "try again" is chosen; the fault is removed and "try again" is chosen again
  Then (1) the first submit fails visibly with the text kept, the state goes from offline to connected without a reload, and the second submit takes effect once
  And (1) after the browser has been offline for 5 s and is online again, with the stream state back to connected: #main.scrollTop is within 1 px of 1200, the aside width is 420 px within 1 px, and nav is still the 56 px rail
  And (2) the tab resumes with no gap, and the same three layout values hold within the same bounds
  And (3) the page shows "signed out" and how to start dsh, and sends nothing further
  And (4) after sign-in and reload, with the stream state connected: #main.scrollTop is within 1 px of 1200, the aside width is 420 px within 1 px (the resized pane size is restored from the stored pane preference, not the default), and nav is still the 56 px rail
  And (5) the second profile shows nav collapsed to the rail and the aside at 420 px within 1 px
  And any reading outside these bounds fails the scenario naming the value read, the expected value and the interruption step
  And (6) a placeholder row replaces the event, later events follow and the stream stays open
  And (7) the stream retries with growing delays ReconnectGiveUp times, then shows "not live, reload" and stops; the first "try again" repeats once; the second resumes from the cursor with no gap
  And (6) a placeholder row replaces the event, later events follow and the stream stays open
  And (7) the stream retries with growing delays ReconnectGiveUp times, then shows "not live, reload" and stops; the first "try again" repeats once; the second resumes from the cursor with no gap
  # Cleanup: remove the proxy, stop the host, delete the home and both profiles
  ```
- **Scenario:** Islands load on demand, and the keyboard reaches everything
  ```gherkin
  @DH-E-UICORE-3 @TC-20s @proof:service:chromium @venue:acceptance @evidence:replay @browser:chromium
  Given dsh web with the replay provider; [binding] Chromium on Windows and on Linux under WSL, signed in as the owner
  And an unframed test island and a framed test island needing an inline style; a Chinese input method; violation and request recording on
  When (1) a page with no island is opened, each island is swapped in, then out
  And (2) the page is walked by keyboard only: skip link, navigation, a dialog, back
  And (3) a command fires by its default chord, is rebound, the page reloads and the new chord fires in a second tab
  And (4) the input method composes while a chord key is part of the composition
  And (5) the stored shortcut record is corrupted and the page reloads
  And (6) an answer streams while focus is in a text field
  Then (1) no island module is requested before its element appears, removal ends its timers and sockets, the framed island runs under its own policy and no violation is recorded
  And (2) every control is reachable and named and closing the dialog returns focus to its opener
  And (3) the new binding works in both tabs and the old does not, and (4) no command fires during composition
  And (5) defaults apply, editing is disabled and the stored bytes are unchanged
  And (6) focus and caret stay, and the accessibility tree shows one status announcement at start and one at end
  # Cleanup: clear the browser storage, stop the host, delete the home
  ```

#### Feature: Widgets and appearance (22.7, TC-20s)

- **Scenario:** The widgets are operable by keyboard alone and expose the right roles
  ```gherkin
  @DH-E-UIKIT-1 @TC-20s @proof:service:chromium @venue:acceptance @evidence:no-model @browser:chromium
  Given the gallery composition on loopback; Chromium with script, a second profile with the kit modules blocked; a Chinese input method
  When by keyboard only a dialog, a menu inside it and its submenu are opened and Escape is pressed three times
  And a menu is walked with arrows, Home, End and a letter; a tab list is walked; a tooltip is dismissed with Escape
  And a pick list is filtered and chosen; Enter is pressed in a k-submit field during and after composition; a code block is copied
  And the accessibility tree is read after each step, and the dialog and menu steps are repeated in the second profile
  Then focus never leaves an open dialog and returns to each opener, and each Escape closes exactly one layer
  And the tree shows the roles, names and states of the widget table; composition never submits; "Copied" appears once in the live region; no policy violation is recorded
  And in the second profile the dialog behaves the same and every menu item is reachable with Tab
  # Cleanup: stop the host, delete the home and profiles; on failure keep the tree dumps and console log
  ```
- **Scenario:** The chosen appearance is in the first paint, in both schemes, with no violation
  ```gherkin
  @DH-E-UIKIT-2 @TC-20s @proof:service:chromium @venue:acceptance @evidence:no-model @browser:chromium
  Given the gallery composition with a temporary home; Chromium with script and a second profile with scripts blocked; colour-scheme, forced-colours and reduced-motion emulation
  When a session page loads with preference "system" under emulated light and then dark
  And "dark", a larger text size and a font list are set and the page reloads
  And a second profile of the same owner opens, and forced colours and reduced motion are switched on
  Then a first-paint screenshot already has the expected background in every case, also with scripts blocked
  And computed styles of sampled elements equal the token values and icons take the text colour
  And the second profile shows the same choice after a load; forced colours keep every control visible with focus rings; nothing animates under reduced motion; no request leaves the origin
  # Cleanup: reset the preference, stop the host, delete the home and profiles
  ```

#### Feature: Transcript and long-conversation reading (22.8, TC-20s)

- **Scenario:** A streamed answer reads the same in two tabs across a network cut and a host restart (Chromium row)
  ```gherkin
  @DH-E-UICONV-1 @TC-20s @proof:service:chromium @venue:acceptance @evidence:replay @browser:chromium
  Given dsh web on loopback with a temporary home; [binding] Chromium here, the Firefox and Safari rows being owed in Phase 10 (M3-DEC-4)
  And a replayed turn streaming a long answer with a table, a code fence, a formula and two tool calls
  When (1) the session is opened in two tabs and prompted
  And (2) in tab one a tool card is opened and text is selected in a finished paragraph while streaming
  And (3) tab two's connection is cut and restored
  And (4) the host is killed during the second tool call and started again, reloading nothing
  Then both tabs end with identical transcript text equal to the session export, every seq once and in order
  And the opened card stays open and the selection survives until settlement
  And after (4) no partial text remains, the turn is interrupted and the card says "outcome unknown"
  And the formula is source text while streaming and typeset, or source by setting, once settled
  And DH-E-UICONV-1 stays open until all three engine rows pass
  # Cleanup: close the session, stop the host, delete the home and profiles; on failure keep the export, host log and both tabs' HTML
  ```
- **Scenario:** Reading a long conversation: fold, page back, jump
  ```gherkin
  @DH-E-UICHAT-5 @TC-20s @proof:service:chromium @venue:acceptance @evidence:replay @browser:chromium
  Given [binding] Chromium; a recorded session of several hundred messages with tool calls, intermediate replies and a notice-started turn; a replay streaming a long answer with a tool call
  When the session opens, the answer streams and its turn ends
  And the view scrolls to the top repeatedly and the rail jumps to an unloaded turn
  And the preference switches to "final", then to "verbose"
  Then the tool call is one row from "preparing" to its result, and at turn end the process folds once with every reply visible
  And the notice-started turn folds nothing but its own process
  And each older page appears with the line being read at the same screen position within the stated tolerance
  And the jump lands on the turn; under "final" only the last answer stays outside the group; under "verbose" nothing is folded
  # Cleanup: stop the host, delete the home and profiles; keep a screen recording on failure
  ```

---

# Phase 9: DH-S-22 Acceptance with the Signed-In Model

Implementation-plan Phase 5, Stages 5.9 and 5.10; impl.md steps 22.9-22.11. Four
real-model scenarios (TC-24s): HUMAN-1, HUMAN-6, HUMAN-7, BUNDLE-3. A replay run of any
of them is recorded as a separate row and never counts (M3-C-6).

### Setup
- **Type**: lab-bare-metal
- **Local**: inside WSL on the lane machine, after
  `harness-gate entry --story harness:DSH-M3 --stage DH-S-22` and
  `go -C src/harness test -tags scenario -count=1 -run '^TestSignedInRoutePreflight$' ./internal/testkit/scenarios`:
  `go -C src/harness test -tags e2e -count=1 -run 'HUMAN1|HUMAN6|HUMAN7|BUNDLE3' ./test/e2e/harness-DSH-M3/...`
  with `DSH_BIN`, `DSH_BROWSER` and the `DSH_SCENARIO_HUMAN1_*`, `DSH_SCENARIO_HUMAN6_*`,
  `DSH_SCENARIO_HUMAN7_*` and `DSH_SCENARIO_BUNDLE3_*` inputs. BUNDLE-3 runs behind the
  operator's egress recorder (`DSH_SCENARIO_BUNDLE3_PROXY`, `_PROXY_URL`).
- **CI runner**: ADO agent pool `forge-lab-hw`; GitHub self-hosted runner labels
  `[self-hosted, linux, wsl, dsh-lane-wsl, dsh-signed-in-claude, dsh-chrome-cft]`;
  `workflow_dispatch` of `.github/workflows/harness-scenarios.yml` with `stage: DH-S-22`.
- **Secrets**: Azure Key Vault `kv-forge-dsh-lab`, entry `dsh-lab-runner-token`, via
  ADO variable group `dsh-m3-lab`; GitHub environment `dsh-m3-s22` with secret
  `DSH_LAB_RUNNER_TOKEN`. No model key: the Claude Code CLI signed in on the runner is
  the only model route (`DSH_SCENARIO_CLAUDE_CODE_MODEL`, `_EFFORT`).
- **Pre-test bootstrap**: `harness-gate entry --story harness:DSH-M3 --stage DH-S-22`;
  the signed-in preflight; `go -C src/harness build -o $DSH_BIN ./cmd/dsh`. The test
  creates the temporary workspace with sibling directory `S` under `t.TempDir()`.
- **Gate provisioning**: not applicable (lab). A failed signed-in preflight records
  each row `not run (model-route-claude-code preflight failed)`.

### Scenarios

- **Scenario:** A real browser approves and rejects one call at a time
  ```gherkin
  @DH-E-HUMAN-1 @TC-24s @proof:service:model-route-claude-code @proof:service:chromium @venue:acceptance @evidence:real-model @browser:chromium
  Given dsh with the web profile on an empty home and [binding] the signed-in Claude Code route instead of a model API key
  And a temporary workspace with a sibling directory S, preset workspace-write, and two Chromium tabs driven by the controller
  When (1) the model is prompted to write a file in S (DSH_SCENARIO_HUMAN1_PROMPT)
  And (2) tab A rejects
  And (3) the prompt is repeated, tab B chooses "allow once", then tab A submits the same answer
  And (4) a second write in S is prompted
  Then (2) the file is absent and the result is "approval/rejected"
  And (3) the write happens, tab A is told the item was settled, and the decided record names the owner and the "ui" channel
  And (4) a prompt appears again
  # Cleanup: delete the home and the workspace; keep the session export on failure
  ```
- **Scenario:** A timed question returns pending, and its late answer becomes a user message after a restart
  ```gherkin
  @DH-E-HUMAN-6 @TC-24s @proof:service:model-route-claude-code @proof:service:chromium @venue:acceptance @evidence:real-model @browser:chromium @edge
  Given [binding] the signed-in route, the web profile, and a prompt (DSH_SCENARIO_HUMAN6_PROMPT) that makes the model ask one question with a ten-second timeout and continue other work
  When the deadline passes, the host is killed and started, and the session is opened in Chromium and answered
  Then the tool result is pending and the turn continued
  And after the restart the question is listed as continued
  And the answer appears as one user message naming the call and starts a turn
  And a second answer is refused ("question/reply-queued")
  # Cleanup: delete the home
  ```
- **Scenario:** A real browser grants a directory for the session, lists it, revokes it, and finds nothing after a restart
  ```gherkin
  @DH-E-HUMAN-7 @TC-24s @proof:service:model-route-claude-code @proof:service:chromium @venue:acceptance @evidence:real-model @browser:chromium
  Given the setup of DH-E-HUMAN-1 with [binding] the signed-in route (DSH_SCENARIO_HUMAN7_PROMPT)
  When (1) a write in S is prompted and tab B chooses "allow for this session"
  And (2) a second write in S and one outside it are prompted
  And (3) the grants panel is opened and the grant revoked
  And (4) a third write in S is prompted
  And (5) the host stops and starts, the session resumes and is prompted once more
  Then (1) the write happens and the log has "grant/created" naming the owner and the "ui" channel
  And (2) the write in S shows no prompt and is "allowed-by-grant", while the other prompts
  And (3) the panel lists one grant then none, and the log has "grant/ended" with "revoked"
  And (4) and (5) a prompt appears each time
  # Cleanup: delete the home and the workspace; keep the session export on failure
  ```
- **Scenario:** The web profile sends nothing but model requests
  ```gherkin
  @DH-E-BUNDLE-3 @TC-24s @proof:service:model-route-claude-code @proof:service:linux-scratch-home @proof:service:chromium @venue:acceptance @evidence:real-model @browser:chromium
  Given the built binary behind a recording proxy that is the only route out (DSH_SCENARIO_BUNDLE3_PROXY); an empty home
  And [binding] the signed-in route and Chromium for the web profile (the M3 row of step 22.11)
  When the web profile starts, one fixed prompt using a shell tool runs (sent through headless Chromium for web), and it stops
  Then the proxy log holds requests to the model route's hosts only (DSH_SCENARIO_BUNDLE3_MODEL_HOST)
  And every asset URL in the page's resource log is loopback
  # Cleanup: delete the home; keep the proxy log on failure
  ```
- **Scenario:** Replay evidence is refused for a real-model row
  ```gherkin
  @proof:golden @venue:gate @edge
  Given tools/harness-gate/testdata/closure/m3/real_model_replay/ whose DH-E-HUMAN-1 row reads "evidence: replay"
  When "harness-gate ready --story harness:DSH-M3 --stage DH-S-22 --root <tree>" runs
  Then it reports "replay evidence cannot close a real-model row" (M3-C-6)
  ```

---

# Phase 10: DH-S-22 Firefox and Safari Checklist

Implementation-plan Stage 5.11; impl.md step 22.12 (TC-25m), run last (tech-spec sec.
3.3). DH-E-UIKIT-5 plus the engine-sensitive repeats of DH-E-API-1, DH-E-GOUISTACK-1,
DH-E-GOUISTACK-2, DH-E-UICORE-2 and DH-E-UICORE-3 (M3-DEC-3), and the Firefox and
Safari rows of DH-E-UICONV-1 (M3-DEC-4). Firefox is walked by a person against the
written checklist and recorded `manual`; Safari is `not run (macos-return-stage)`.
**22.12 stays open by design** (M3-DEC-2, M3-C-7).

### Setup
- **Type**: lab-bare-metal
- **Local**: on the lane machine, after
  `harness-gate entry --story harness:DSH-M3 --stage DH-S-22`: start `dsh web` on a
  scratch home with the replay layer, open Firefox from `DSH_FIREFOX` with a fresh
  profile (geckodriver on `PATH` for the scripted parts of the checklist), and walk
  `docs/stories/harness-DSH-M3/checklists/DH-S-22-firefox.md` (outside `evidence/`,
  where any entry counts as a record and none may precede the entry, M3-DEC-1),
  writing one walk file per row named by `DSH_S22_<ROW>_FIREFOX_WALK`.
- **CI runner**: ADO agent pool `forge-lab-hw`; GitHub self-hosted runner labels
  `[self-hosted, windows, dsh-lane-win, dsh-firefox]` and
  `[self-hosted, linux, wsl, dsh-lane-wsl, dsh-firefox]`; the job only prepares the
  host and uploads the filled checklist -- a person performs the walk.
- **Secrets**: Azure Key Vault `kv-forge-dsh-lab`, entry `dsh-lab-runner-token`, via
  ADO variable group `dsh-m3-lab`; GitHub environment `dsh-m3-s22-manual` (with a
  required reviewer) and secret `DSH_LAB_RUNNER_TOKEN`. No model key.
- **Pre-test bootstrap**: `harness-gate entry --story harness:DSH-M3 --stage DH-S-22`;
  `go -C src/harness build -o $DSH_BIN ./cmd/dsh`; record the Firefox and geckodriver
  versions in the checklist header.
- **Gate provisioning**: not applicable (lab). Without Firefox the rows read
  `not run (firefox absent)`. No Safari machine exists, so every [safari] row reads
  `not run (macos-return-stage)`.

### Scenarios

- **Scenario:** The required browser features and the widget contract hold in Firefox
  ```gherkin
  @DH-E-UIKIT-5 @TC-25m @proof:service:firefox-geckodriver @venue:acceptance @manual @browser:firefox @evidence:no-model
  Given [binding] current Firefox on Windows and on Linux under WSL, each with a fresh profile, and the gallery composition
  And the Chromium driver does not reach this engine, so a person follows the written checklist and the run is recorded "manual"
  When the keyboard steps of DH-E-UIKIT-1 and the scheme steps of DH-E-UIKIT-2 are repeated
  And an anchored popover and a menu are opened near each viewport edge, and icons are drawn from the sprite file
  Then the unsupported-browser banner is hidden and behaviour matches the widget table
  And a popover is attached to its opener or, where anchoring is missing, centred and fully visible, and icons draw
  And each difference is recorded as a defect or a stated fallback
  And the row reads "manual" with the Firefox version and per-item results
  # Cleanup: delete the profiles and the home
  ```
- **Scenario:** Engine-sensitive repeats in Firefox
  ```gherkin
  @DH-E-API-1 @DH-E-GOUISTACK-1 @DH-E-GOUISTACK-2 @DH-E-UICORE-2 @DH-E-UICORE-3 @DH-E-UICONV-1 @TC-25m
  @proof:service:firefox-geckodriver @venue:acceptance @manual @browser:firefox @evidence:replay
  Given dsh web with the replay layer and Firefox with a fresh profile
  When the checklist repeats the When-steps of each scenario as written in Phase 8
  Then each scenario gets one [firefox] row reading "manual" with per-step results
  ```
- **Scenario:** Safari rows are recorded as not run
  ```gherkin
  @DH-E-UIKIT-5 @DH-E-UICONV-1 @TC-25m @venue:acceptance @browser:safari @edge
  Given no macOS machine in this story (decision platforms-windows-wsl)
  When the DH-S-22 record is filled
  Then every owed [safari] row reads "not run (macos-return-stage)"
  ```
- **Scenario:** 22.12 stays open
  ```gherkin
  @proof:golden @venue:gate
  Given the committed DH-S-22 record with [firefox] rows "manual" and [safari] rows "not run"
  When "harness-gate ready --story harness:DSH-M3 --stage DH-S-22" runs
  Then the [firefox] rows are reported not passed and the [safari] rows not run, so 22.12 and DH-E-UICONV-1 are open (M3-C-7)
  ```

---

# Phase 11: M3 Closure Declaration

Implementation-plan Stage 5.12; impl.md sec. 3.3 (M3 row); M3-DOD-7. The closure record
`docs/stories/harness-DSH-M3/evidence/closure.md` must say what is true: DH-S-22 cannot
close while 22.12 is open, so the declaration reads `M3 reached: no` and names every
open step. These are gate scenarios over the committed records (state-relative goldens).

### Setup
- **Type**: inline
- **Local**: `GOWORK=off go -C tools/harness-gate test ./...`, then from
  `tools/harness-gate`: `go run . ready --story harness:DSH-M3 --stage DH-S-22 --root ../..`,
  `go run . milestone --story harness:DSH-M3 --root ../..` and
  `go run . records --story harness:DSH-M3 --root ../..`.
- **CI runner**: GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
  `.github/workflows/ci.yml`.
- **Secrets**: none.
- **Pre-test bootstrap**: none.
- **Gate provisioning**: no connection env-var; inputs are the committed records and
  index and the immutable fixture trees under `tools/harness-gate/testdata/closure/m3/`
  read with `--root`. Nothing runs a browser or a model; nothing skips.

### Scenarios

- **Scenario:** The closure line follows the record
  ```gherkin
  @proof:golden @venue:gate
  Given the committed DH-S-22 record with 22.12 open
  When "harness-gate ready --story harness:DSH-M3 --stage DH-S-22" runs
  Then it exits non-zero naming the 22.12 rows and DH-E-UICONV-1
  And "harness-gate close --story harness:DSH-M3 --stage DH-S-22" refuses with "not-yet-closed"
  And "harness-gate records --story harness:DSH-M3" exits 0, the "M3 reached: no" line being valid shape
  And "harness-gate milestone --story harness:DSH-M3" exits 1 printing "M3: REFUSED" with 22.12 and DH-E-UICONV-1 among its blockers
  ```
- **Scenario:** The milestone also needs the three guarded rows
  ```gherkin
  @proof:golden @venue:gate @edge
  Given tools/harness-gate/testdata/closure/m3/guarded_missing/ where DH-E-STORAGE-1 [Linux (WSL)] has no passed row
  When "harness-gate milestone --story harness:DSH-M3 --root <tree>" runs
  Then it exits 1 naming DH-E-STORAGE-1 [Linux (WSL)] (M3-DOD-7)
  ```
- **Scenario:** The index is not ahead of the evidence
  ```gherkin
  @proof:golden @venue:gate
  Given test/harness/acceptance-index.yaml and the committed M3 records
  When the index check compares built-through with the records
  Then no step past the last passed one is marked built, and built-through does not advance while M3 is not reached
  ```
- **Scenario:** impl.md pointers are ticked only for accepted steps
  ```gherkin
  @proof:golden @venue:gate
  Given docs/harness/impl.md and the DH-S-22 record
  When "harness-gate records --story harness:DSH-M3" runs
  Then only steps 22.1..22.11 whose rows the ready check accepts are ticked
  And 22.12 and DH-S-22 itself stay unticked
  ```
