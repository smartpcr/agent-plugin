---
story: harness:DSH-M5
title: dsh M5 -- later scope
artifact: e2e-scenarios
milestone: M5
impl-stages: DH-S-49 .. DH-S-59
follows: harness:DSH-M1 (M5 build entry); harness:DSH-M4 DH-S-48 closure (M5 counted runs, D-M5-1)
story-points: 13
siblings:
  - docs/stories/harness-DSH-M5/architecture.md
  - docs/stories/harness-DSH-M5/tech-spec.md
  - docs/stories/harness-DSH-M5/implementation-plan.md
---

# E2E Scenarios -- harness:DSH-M5

## About this document

The operator's prompt for this story asks for three things. Clone the DeepSeek
harness using the context in `docs/harness`. Follow `docs/harness/impl.md`. Deliver
milestone M5 of dsh, which is impl.md stages DH-S-49 to DH-S-59, following
harness:DSH-M1, with `docs/stories/harness-DSH-M5/tech-spec.md` as the technical
specification. M5 is the "later scope" milestone and has three parts:

- **Build stages DH-S-49..DH-S-57:**
  - framework pieces and small tools;
  - senders, uploads, the upstream importer and the updater;
  - cloud credentials;
  - external children and connectors;
  - browser use, computer use and voice;
  - worktrees and code-host status;
  - hooks and webhooks;
  - the inspector and timeline;
  - live sharing and translation.
- **One acceptance stage on real environments:** DH-S-58, 46 scenarios.
- **The known-limits stage:** DH-S-59, a 204-row exit table plus the second
  TOOLCHAIN-10 run.

This file is what QA runs. It does not restate the other plan documents:

- the design (`docs/stories/harness-DSH-M5/architecture.md`: components C161..C243,
  INV-M5-*, the Test & Environment Contract TEC-1..TEC-5, rows M5-TC-01..M5-TC-58);
- the decisions (`docs/stories/harness-DSH-M5/tech-spec.md`: D-M5-1..D-M5-6,
  M5-ENV-1..8);
- the step order (`docs/stories/harness-DSH-M5/implementation-plan.md`: Phases 1-12).

Instead it turns them into Given/When/Then scenarios, grouped by e2e phase. Each phase
has a `### Setup` that says where and how it runs.

Sibling documents are cited as code spans, never as markdown links. A link to a page
that does not exist yet fails the `--panicOnWarning` site build (architecture I-10).

| Plan input | Where it binds in this file |
| --- | --- |
| D-M5-1 (build now; no closure, counted guarded batch, S58 or S59 run until DH-S-48 closes) | Phase 1 entry scenarios; bootstrap step 1 of every lab Setup; rehearsal vs counted tags |
| D-M5-2 (macOS `not run (macos-return-stage)`) | Result vocabulary; Phase 4 ELECTRONUPDATER-2 third OS; Phase 15 desktop and HOST-10 rows |
| D-M5-3 (no cloud or vendor key; only LLM-7/8/9, STORE-4, CONNECT-8 may be `open (credential policy)`) | Phase 1 vocabulary scenarios; Phases 4 and 15 expected-open rows; `@cred:` column |
| D-M5-4 (PYSDK-5 built as written) | Phase 6 Python client-tool scenarios; Phase 15 PYSDK-4 |
| D-M5-5 (unobtainable environment = `dropped (environment unavailable: <service>)` + preflight record) | Every lab Setup's Gate provisioning; Phase 15 drop scenarios |
| D-M5-6 (no production update key; `dsh_testupdatekey` only; public builds report "no update source") | Phase 3 updater and C243 scenarios; Phase 4 ELECTRONUPDATER-2 / WEBAPP-3 |
| architecture TEC-1..TEC-5, M5-TC-01..M5-TC-58, TEC-4a | `@M5-TC-xx` tags; Gate provisioning bullets; Phase 17 recipe |
| impl.md `DH-E-*` scenario text (`docs/harness/areas`, `docs/harness/libs`) | Every `@DH-E-*` scenario |

## Phases and venues

The implementation plan has twelve phases. If a plan phase mixes venues, this file
splits it into a gate e2e phase and a lab e2e phase. Gate tests run on the hosted
runners and the two lanes; guarded and acceptance runs need real accounts, programs or
machines. M4 used the same split. Every guarded batch appears once, in its own lab
phase, together with its rehearsal (build-stage) run and its counted re-run
(implementation-plan Stage 11.1).

| E2E phase | Plan phase / stages | impl.md | Slice | Setup type | Venue |
| --- | --- | --- | --- | --- | --- |
| 1 M5 entry and gate scaffolding | P1 / 1.1-1.3 | (M5 entry) | cross-cutting | compose | gate |
| 2 Later framework pieces and small tools | P2 / 2.1-2.5 | DH-S-49 | M5-SL-1 | compose | gate |
| 3 Senders, uploads, importer, updater (gate) | P3 / 3.1-3.7 | DH-S-50 | M5-SL-1 | compose | gate, browser-lane |
| 4 Guarded batch 50.9 | P3 / 3.8; P11 / 11.1 | DH-S-50 | M5-SL-1 | lab-bare-metal | guarded |
| 5 Cloud platform model credentials | P4 / 4.1-4.2 | DH-S-51 | M5-SL-1 | compose | gate |
| 6 External children, client tools, connectors, authored plugins (gate) | P5 / 5.1-5.9 | DH-S-52 | M5-SL-2 | compose | gate, browser-lane |
| 7 Guarded batch 52.14 | P5 / 5.10; P11 / 11.1 | DH-S-52 | M5-SL-2 | lab-bare-metal | guarded |
| 8 Browser use, computer use and voice | P6 / 6.1-6.5 | DH-S-53 | M5-SL-2 | compose | gate, browser-lane |
| 9 Worktrees and code-host status (gate) | P7 / 7.1-7.4 | DH-S-54 | M5-SL-2 | compose | gate, browser-lane |
| 10 Guarded batch 54.7 | P7 / 7.5; P11 / 11.1 | DH-S-54 | M5-SL-2 | lab-bare-metal | guarded |
| 11 Hooks, review, webhooks, loops, OAR, agent terminals | P8 / 8.1-8.5 | DH-S-55 | M5-SL-3 | compose | gate |
| 12 Inspector, timeline, recall, chat import (gate) | P9 / 9.1-9.5 | DH-S-56 | M5-SL-3 | compose | gate |
| 13 Guarded batch 56.10 | P9 / 9.6; P11 / 11.1 | DH-S-56 | M5-SL-3 | lab-bare-metal | guarded |
| 14 Live sharing, translation and remaining UI | P10 / 10.1-10.4 | DH-S-57 | M5-SL-3 | compose | gate, browser-lane |
| 15 Real-environment acceptance (DH-S-58) | P11 / 11.2-11.6 | DH-S-58 | M5-SL-4 | lab-bare-metal | acceptance |
| 16 DH-S-58 closure and the M5 enabling table | P11 / 11.7 | DH-S-58 | M5-SL-4 | compose | gate |
| 17 Known limits and milestone M5 | P12 / 12.1-12.6 | DH-S-59 | M5-SL-4 | compose | gate |

## Five kinds of scenario

1. **Gate scenarios** (`@venue:gate`).
   - **What they are.** Go tests in `src/harness`, `tools/harness-gate`,
     `tools/harness-trace` and `tools/hugo`. Their `.feature` and `_test.go` pairs
     live in `src/harness/test/e2e/harness-DSH-M5/` (C239, created by
     implementation-plan Stage 1.2).
   - **Where they run.** On the lanes `tools/harness-gate/lanes/win.ps1` and `wsl.sh`,
     and in the hosted `harness` job of `.github/workflows/ci.yml`.
   - **What they need.** Every service comes from architecture TEC-2, in-process: no
     docker, no network beyond loopback, no model key and no cloud or vendor
     credential.
   - Model output comes from `internal/testkit/model` replay. These are required checks
     and no gate scenario may skip.
2. **Browser-lane scenarios** (`@venue:browser-lane`).
   - **What they are.** `TestLane` suites under `src/harness/internal/testkit/web/...`,
     driven against the Chrome named by `DSH_BROWSER`.
   - **Where they run.** `.github/workflows/harness-browser-lane.yml` exports the
     hosted-image Chrome as `DSH_BROWSER`. When `DSH_BROWSER` is unset,
     `testkit/browser` `Probe.Lookup` finds the runner's preinstalled Chrome instead.
     `browser.Require` fails, never skips.
   - **How they close a step.** A UI step closes only when its gate half (golden
     render) and its browser-lane half are both green (TEC-1).
   - Chrome is never a gate dependency, and a browser-lane row is never a gate row.
3. **Guarded scenarios** (`@venue:guarded`).
   - **What they are.** The 15 `DH-E-*` scenarios of batches 50.9, 52.14, 54.7 and
     56.10 (impl.md sec. 7.4).
   - **How they run.** By the direct scenario-test procedure of "Lab run procedure", on
     a lab machine with a scratch home, scratch repositories and test accounts. The
     batch runner `harness-gate guarded --story harness:DSH-M5 --batch <step>` is
     proposed: today it accepts only M4 batches.
   - **Rehearsal vs counted.** A run made while
     `docs/stories/harness-DSH-M4/evidence/DH-S-48.md` reads `Closure status: open` is a
     **rehearsal** (`@run:rehearsal`): it is recorded and never counted. The counted
     re-run (`@run:counted`) is implementation-plan Stage 11.1.
4. **Acceptance scenarios** (`@venue:acceptance`).
   - **What they are.** The 46 rows of DH-S-58, steps 58.1..58.19.
   - **How they run.** By environment group M5-ENV-1..8 (tech-spec sec. 4.2), after
     DH-S-48 has closed and DH-S-49..57 are built with their guarded batches counted.
   - **Where results go.** Each row is listed in `test/harness/acceptance-index.yaml`
     and recorded in `docs/stories/harness-DSH-M5/evidence/DH-S-58.md`.
5. **Closure checks** (`@venue:closure`). These are the Phase 16 `harness-gate` commands
    run once against the real committed records, as the closing step of Stage 11.7.
    Their gate counterparts run the same commands on committed fixture trees, so the
    gate never waits on lab evidence.

## Conventions

- **Tags.**

  | Tag | Meaning |
  | --- | --- |
  | `@M5-TC-xx` | The architecture TEC-4 row |
  | `@DH-E-<AREA>-<n>` | The impl.md scenario |
  | `@proof:<kind>` | `in-process`, `golden`, `service:<name>` (TEC-2 or TEC-3) or `real-model` |
  | `@venue:*` | As above |
  | `@platform:windows` / `linux-wsl` / `linux` / `macos` | The platform |
  | `@edge` | A negative or boundary case |
  | `@run:rehearsal` / `@run:counted` | Guarded runs only |
  | `@batch:<step>` / `@impl-plan:<stage>` | A guarded batch with no architecture TEC-4 row (56.10 only), anchored to its implementation-plan stage |
  | `@cred:<kind>` | The credential column (below) |
  | `@expect:<outcome>` | An outcome the M5 decisions already fix |

- **Result vocabulary** (architecture sec. 0.1; one value per row, never blank).
  - **Allowed values.**
    - `passed`;
    - `fail`;
    - `fail (preflight: <service>)`: an obtained environment whose preflight failed;
    - `dropped (environment unavailable: <service>)`: D-M5-5. It needs a linked
      preflight record;
    - `open (credential policy)`: D-M5-3. Only `DH-E-LLM-7`, `DH-E-LLM-8`,
      `DH-E-LLM-9`, `DH-E-STORE-4` and `DH-E-CONNECT-8` may take it;
    - `not run (macos-return-stage)`: D-M5-2.
  - **`skip` is never a result.** A listed scenario that skips fails the job (tech-spec
    sec. 4.1 step 4).
  - **Only `passed` enables a feature,** and only on the platform where it passed.
    A `dropped`, `open` or `not run` row leaves the DH-S-58 exit set and lists its
    feature disabled in `docs/stories/harness-DSH-M5/evidence/enabling-table.md`
    (TEC-5 rule 7).
  - **Real-model rows.** A replay run never fills a real-model row.
- **Credential column** (`@cred:`).

  | Value | When it applies |
  | --- | --- |
  | `none` | Gate, and lab rows that need no model |
  | `claude-session` | The owner's signed-in Claude Code route (`service:model-route-claude-code`, DH-ADR-41). The default for every real-model lab row |
  | `copilot-session` | `service:model-route-copilot`, used when the Claude route is not obtained |
  | `test-account` | A tester-owned scratch account at a third party: hosted OAuth MCP, `gh`/`glab`, vendor upload endpoint. The tester signs it in on the lab machine; no token is stored by CI |
  | `[binding]` | The impl.md text says "real API key" or "real model API", but D-M5-3 makes the run keyless. The row runs on the signed-in route, and the evidence records the route kind |
  | `none-available` | The five D-M5-3 rows. They are never run and are recorded `open (credential policy)` |

- **Evidence.**
  - Guarded runs are recorded in the build stage's `DH-S-<n>.md`. Once the proposed M5
    `guarded` batches exist, each run also writes
    `docs/stories/harness-DSH-M5/evidence/runs/DH-S-<n>-<rehearsal|counted>-<sha7>.txt`.
  - Acceptance rows are recorded in `docs/stories/harness-DSH-M5/evidence/DH-S-58.md`,
    by hand from the scenario report until the proposed evidence import exists.
  - Every record names the external program versions and the account class, never a
    credential. The C238 evidence lint fails a record that holds a secret shape
    (TEC-5 rule 6).
- **Cleanup.** Every lab scenario runs its own Cleanup and proves it with a listing:
  the home is gone, there are no child processes, and the authorisations and branches
  are gone. If cleanup fails, the scenario keeps the home, the process list and the
  exports, and records `fail` (tech-spec sec. 4.1 step 7).
- **Setup type.**
  - **Gate phases are `compose`.** Every gate phase asserts against at least one real
    `service:*` dependency: a persisted SQLite home, a temp filesystem tree, committed
    repository files, a loopback server or a subprocess. Architecture TEC-1 says
    service proofs are "Never inline", so `inline` is not used.
  - **Two paths per gate phase,** following M1's
    `tests/e2e/sqlite-store-leases-and-recovery/docker-compose.yml` and its workflow:
    - **Env-var unset** (Forge's gate, the lanes, the hosted `harness` job). The suite
      provisions every TEC-2 service in-process under `t.TempDir()`. No docker, no
      pre-provisioned service, and no required scenario skips.
    - **Env-var set** (`DSH_E2E_STORE_HOME` for store phases, proposed
      `DSH_E2E_SCRATCH` for tool phases). The non-gating `harness-compose` job of the
      phase workflow runs the same tests inside
      `tests/e2e/<phase-slug>/docker-compose.yml`, with the home or scratch tree on a
      named volume.
  - **Lab phases are `lab-bare-metal`.** No M5 phase needs a failover cluster, so
    `lab-wsfc` is not used.
- **Scenario-test location.** Acceptance and guarded scenarios are authored as
  `//dsh:scenario <id>` tests under `//go:build scenario` in
  `src/harness/internal/testkit/scenarios/`, which is the existing package. They run
  with `go test -tags scenario -count=1 ./internal/testkit/scenarios/...` from
  `src/harness`.

## Lab run procedure (what works today, what is proposed)

Every lab phase (4, 7, 10, 13, 15) uses this procedure. It separates the commands that
work against the code in this repository today from the M5 runner integration that the
implementation plan still has to build.

**Works today: the direct scenario-test procedure.** Run from the repository root on the
lab machine.

1. **Entry.** Run
   `GOWORK=off go -C tools/harness-gate run . entry --story harness:DSH-M5 --stage DH-S-<n>`.
   A refusal makes the run a rehearsal; exit 0 makes it counted.
2. **Required ids.** `require` only **prints** the comma-joined ids that
   `test/harness/acceptance-index.yaml` lists for the stage. It sets no variable and has
   no `--step` flag (`tools/harness-gate/main.go` `runRequire`: flags `--stage`,
   `--variant`, `--story`, `--inputs`, `--root`). The shell assigns the result:
   - bash:
     `export DSH_REQUIRE_SCENARIOS="$(GOWORK=off go -C tools/harness-gate run . require --root ../.. --stage DH-S-<n>)"`
   - PowerShell:
     `$env:GOWORK='off'; $env:DSH_REQUIRE_SCENARIOS = go -C tools/harness-gate run . require --root ../.. --stage DH-S-<n>`

   **Selecting a subset.** To run only some ids (one DH-S-58 step, or a batch without its
   credential-policy row), the tester edits the printed list before assigning it. The
   five D-M5-3 rows are always removed: they are never run, and they are pre-written as
   `open (credential policy)`. A listed id that skips fails the run, so the list must
   hold exactly the ids being run.
3. **Run.** From `src/harness`, with `DSH_BIN`, `DSH_ACCEPTANCE_RUN` and
   `DSH_SCENARIO_REPORT` set to absolute paths or ids:
   `go test -tags scenario -count=1 -run '^(<TestName>|...)$' ./internal/testkit/scenarios/...`.
   Each test name is the `func Test...` line under its `//dsh:scenario <DH-E-id>`
   marker in `src/harness/internal/testkit/scenarios/`. Find it with
   `git grep -A1 "//dsh:scenario DH-E-<id>" -- src/harness/internal/testkit/scenarios`.
4. **Evidence import (manual today).** The tester copies each row's outcome from the
   report at `DSH_SCENARIO_REPORT`, the preflight records and the before/after cleanup
   listings into `docs/stories/harness-DSH-M5/evidence/DH-S-<n>.md`. The tester then runs
   `GOWORK=off go -C tools/harness-gate run . records --story harness:DSH-M5`. The C238
   lint is the check on that transcription (row set, result vocabulary, preflight
   links, secret shapes).

**Proposed: M5 runner integration (not available today).**

| Piece | State in this repository today | Proposed change and owner |
| --- | --- | --- |
| `harness-gate guarded --story harness:DSH-M5 --batch <50.9, 52.14, 54.7, 56.10>` | `guardedrun.go` accepts only the M4 batches of `guarded.Known()`; an M5 batch is refused | Register each batch in `tools/harness-gate/guarded` (implementation-plan Stages 3.8, 5.10, 7.5, 9.6). The counted re-run then reads `inputs/guarded-dh-s-<n>.env` (Stage 11.1) and writes the record itself, replacing step 4 for guarded batches |
| `harness-gate acceptance` for DH-S-58 | `s32run.go` accepts only `harness:DSH-M4` stages 32, 39 and 48. It writes a run artefact `artifacts/harness/<stage>-<run>.txt` and appends no markdown row | Add the M5 story and stage, and an evidence-import step that turns the run artefact into `evidence/DH-S-58.md` rows (Stage 11.2 to 11.6 owner). Until then, use steps 1-4 above |
| `.github/workflows/harness-scenarios.yml` dispatch | Inputs are only `stage` and `route`. An unrecognised stage such as `DH-S-50` runs the hosted preflight job on `ubuntu-latest` and never reaches a lab runner | Add jobs `dh-s-50`, `dh-s-52`, `dh-s-54`, `dh-s-56` and `dh-s-58`, with the lab `runs-on` labels of each phase, the `dsh-m5-guarded` / `dsh-m5-acceptance` environments and a `step` input. Until then, the runner labels in each phase describe the target and the run is started by hand on the lane machine |

In each lab phase, **Local** is the working path. The **CI runner** bullets name the
target pool and labels for the proposed dispatch.

## Environment-variable inputs

No hostname, address or credential appears in this file. Every external endpoint and
every secret is named by an env-var.

- **Existing.** Names the existing `internal/testkit` code already reads.
- **Proposed (M5).** New names that this file asks the C241 / scenario-test authors to
  adopt (see Iteration Summary).

| Env-var | Status | Meaning | Unset on the gate means |
| --- | --- | --- | --- |
| `DSH_BIN` | existing | Path to the built `dsh` under test | `testkit/dshbin` builds `cmd/dsh` into `t.TempDir()` |
| `DSH_E2E_STORE_HOME` | existing (M1) | Home root on the compose `dsh-home` volume (store phases) | each test makes its home under `t.TempDir()` |
| `DSH_E2E_SCRATCH` | proposed (M5) | Scratch root on the compose `scratch` volume (tool phases 1, 16, 17) | fixtures are copied under `t.TempDir()` |
| `DSH_REQUIRE_SCENARIOS` | existing | Comma list of `DH-E-*` that must run (a skip fails) | gate does not read it |
| `DSH_SCENARIO_REPORT` | existing | Path of the JSON scenario report | report under `t.TempDir()` |
| `DSH_ACCEPTANCE_RUN` | existing | Run id stamped into evidence rows | gate does not read it |
| `DSH_BROWSER` | existing | Chrome for the browser lane and lab rows | `Probe.Lookup` finds the hosted-image Chrome; gate rows never need it |
| `DSH_BROWSER_LOOPBACK_ONLY` | existing | Restricts the lane browser to loopback | unset |
| `DSH_SCENARIO_CLAUDE_CODE_MODEL`, `DSH_SCENARIO_COPILOT_MODEL` | existing | Model id on the signed-in route | replay only |
| `DSH_SOFFICE` | existing | LibreOffice `soffice` | `testkit/fakesoffice` |
| `DSH_SSH_HOST_ALIAS` | existing | ssh alias of the second machine (HOST-5, HOST-10) | `testkit/fakessh` on `PATH` |
| `DSH_TLS_PROXY_URL`, `DSH_EXTRA_CA_CERTS` | existing (M4) | TLS-intercepting recording proxy and its per-run CA | loopback proxy with a test CA from `t.TempDir()` |
| `DSH_RELEASE_TAG` | existing | Tag of candidate N+1 under test | `testkit/updatefeed` signs a fixed candidate |
| `DSH_UPGRADE_FROM_TAG` | existing | Tag of candidate N installed first | not used on the gate |
| `DSH_LAB_EVIDENCE_URL` | existing (M4) | Where failed-run artefacts are uploaded | artefacts stay in `t.TempDir()` |
| `DSH_SHARING_OFF` | product variable | The one off-switch (`1` locks it on) | set per test in the scrubbed launcher environment |
| `DSH_UPDATE_FEED_URL` | proposed (M5) | Base URL of the private test-key feed (`service:published-release`) | `testkit/updatefeed` on loopback |
| `DSH_RECORDING_COLLECTOR_URL` | proposed (M5) | Operator-run recording collector (`service:recording-collector`) | `testkit/uploadsink` on loopback |
| `DSH_VENDOR_UPLOAD_URL` | proposed (M5) | Vendor upload endpoint of the opted-in test account | `uploadsink` |
| `DSH_UPSTREAM_SESSIONS_DIR` | proposed (M5) | Root of real upstream format-4 and older sessions | committed synthetic fixture `session/upstreamimport/testdata/format4/` |
| `DSH_VENDOR_CHAT_EXPORT` | proposed (M5) | Path of the tester's real chat-website export ZIP | committed synthetic export fixture (M5-TC-40) |
| `DSH_HOSTED_OAUTH_MCP_URL` | proposed (M5) | Hosted OAuth MCP service of the test account | `testkit/stubmcp` OAuth mode + fake issuer |
| `DSH_GITHUB_TEST_REPO`, `DSH_GITLAB_TEST_REPO` | proposed (M5) | `owner/name` of the scratch repositories | `stubforge` committed JSON |
| `DSH_GITHUB_DELIVERY_REPO`, `DSH_WEBHOOK_TUNNEL_URL` | proposed (M5) | Delivery repository and the TLS tunnel reaching the ingress port | `testkit/webhooksender` on loopback |
| `DSH_WEBHOOK_SECRET` | proposed (M5) | HMAC secret of the delivery webhook; generated per run, stored as a dsh credential | generated in-test |
| `DSH_NODE`, `DSH_OAR_DIR` | proposed (M5) | Node 24+ and the released `@botiverse/oar` directory | `oarstub` |
| `DSH_PYTHON` | existing (M4) | CPython 3 with `pip` | lane CPython (`service:python-runtime`, preflighted) |
| `DSH_CUA_DRIVER` | proposed (M5) | Cua Driver (computer-use MCP) command | `stubmcp` computer recipe |
| `DSH_SPEECH_COMMAND` | proposed (M5) | Recogniser command line (sherpa-onnx + SenseVoice) | `speechstub` |
| `DSH_SECOND_BROWSER_URL` | proposed (M5) | Control URL of the second person's browser on another machine | a second Chrome context on the browser lane |

## Gate provisioning in one table

When a connection env-var above is unset, the gate provisions the service in-process.
Each helper **fails** the test, never skips it, if it cannot provision its service.
New helpers are C241 work, landed in the stage named.

| TEC-2 service | In-process provision | Package (stage) |
| --- | --- | --- |
| `service:sqlite-embedded` | `modernc.org/sqlite` v1.62.0 on a `testkit/temphome` home in `t.TempDir()`; reopened in-test to prove restart | existing |
| `service:tempfs` | `t.TempDir()` homes, workspaces, plugin dirs, staged binaries | existing |
| `service:dsh-process` | `testkit/dshbin` builds `dsh` once per package; `testkit/launcher` starts it scrubbed; `testkit/procwait` proves no child remains | existing |
| `service:loopback-http` | `httptest` on the IPv4 loopback, port 0: `uploadsink` (3.1), fake vendor session-log endpoint (3.3), `updatefeed` with a committed Ed25519 test key pair plus tampered and foreign-key variants (3.6), `cloudcred` STS/metadata/Entra plus SigV4-checking fake Bedrock (4.2), fake OAuth issuer (5.4), fake vendor search (2.4), fake translation (10.2), fake remote speech (6.5) | `internal/testkit/...` (C241) |
| `service:stub-mcp` | `testkit/stubmcp` (mcp-go), extended with prompts (2.3), OAuth mode (5.4), computer recipe (6.4), browser recipe (6.3) | existing, extended |
| `service:stub-plugin` | `testkit/stubplugin` from `wire/plugin/kit` | existing |
| `service:fake-ssh` | `testkit/fakessh` with the in-process helper (remote watch resync, 2.3) | existing |
| `service:fake-soffice` | `testkit/fakesoffice`, extended to answer a range render (2.4) | existing, extended |
| `service:stub-children` | Go test binaries: `stubacp` (acp-go-sdk), `testkit/claudestandin`, a Codex stand-in, `oarstub`, `stublsp`, `stubhook`, `speechstub` | C241 (5.1, 5.2, 5.5, 8.1, 8.4, 6.5) |
| `service:stubforge` | Fake `gh` and `glab` on a test `PATH`: committed JSON for a closed read verb list; every write verb exits non-zero | C241 (7.3) |
| `service:webhook-sender` | `testkit/webhooksender`: GitHub-shaped deliveries with correct, wrong and missing `X-Hub-Signature-256` | C241 (8.3) |
| `service:git` | the lane's `git` on repositories created in `t.TempDir()` | lane |
| `service:pty` | ConPTY on `win.ps1`, `creack/pty` on `wsl.sh` | lane |
| `service:go-toolchain` | the lane's Go (`go env GOVERSION` asserted) | lane |
| `service:repo-files` | the lane's read-only checkout (`impl.md`, ledger, fragments, `testdata`) | lane |
| `service:hugo-build` | `tools/hugo` module (Hugo v0.171.1 as a `tool`), always `GOWORK=off` | existing |
| `service:python-runtime` (gate half) | the lane's CPython (`python -m pip --version` preflight); absence **fails** `fail (preflight: python-runtime)` | lane |

## Scenario schedule

| Kind | Count | Where |
| --- | --- | --- |
| Guarded batch 50.9 | 5 (`DH-E-STORE-4` expected `open (credential policy)`; macOS third of ELECTRONUPDATER-2 `not run`) | Phase 4 |
| Guarded batch 52.14 | 4 | Phase 7 |
| Guarded batch 54.7 | 5 | Phase 10 |
| Guarded batch 56.10 | 1 | Phase 13 |
| Acceptance DH-S-58 | 46 (LLM-7/8/9 and CONNECT-8 expected `open (credential policy)`) | Phase 15 |
| Upper bound that can pass | 56 of 61 (61 minus the five D-M5-3 rows) | Phase 16 |
| Gate scenarios | one or more per `gate` row of M5-TC-01..58 | Phases 1-3, 5, 6, 8, 9, 11, 12, 14, 16, 17 |

# Phase 1: M5 Entry and Gate Scaffolding

Implementation-plan Phase 1, Stages 1.1-1.3. This phase covers:

- the C238 M5 entry table and the D-M5-1 rule ("build now, close later") in
  `tools/harness-gate/closure/m5entry.go`;
- the M5 outcome vocabulary in `closure/record.go` and `closure.go`;
- the held-open register (H-15..H-20) and the evidence lint;
- the M5 evidence skeletons, the enabling table and the acceptance index;
- the authoring check `MissingScenarioTests`;
- the C242 architecture rules and the default-off composition golden.

Rows: M5-TC-56, M5-TC-57, M5-TC-58. Every later phase depends on this one.

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/m5-entry-and-gate-scaffolding/docker-compose.yml`, added with this phase's
  first stage and modelled on M1's `tests/e2e/sqlite-store-leases-and-recovery/docker-compose.yml`.
  Services:
  - `scratch-init`: a one-shot container that creates and owns the `scratch` named volume;
  - `harness-gate-tests`: the pinned `golang:1.27` image, with the repository mounted
    read-only, a `go-cache` volume, `GOWORK=off` and `DSH_E2E_SCRATCH=/scratch`. It runs this
    phase's Local test commands.

  Run it with `docker compose run --rm scratch-init`, then `docker compose run --rm harness-gate-tests`,
  then `docker compose down -v`. This is the env-var-set path only; the gate never
  uses docker.
- **Local**:
  - `$env:GOWORK='off'; go -C tools/harness-gate test -count=1 ./closure/... ./acceptance/... ./analyzers/...`
    (`export GOWORK=off` on `wsl.sh`; `tools/harness-gate` is its own module outside
    `go.work`).
  - Then `go -C src/harness test -race -count=1 ./internal/archtest/... ./internal/boot/profile/...`.
  - To see the live answer for this checkout, run
    `GOWORK=off go -C tools/harness-gate run . entry --story harness:DSH-M5 --stage DH-S-58`.
- **CI runner**:
  - Compose path: GitHub-hosted `ubuntu-latest` (docker preinstalled), job
    `harness-compose` of the proposed `.github/workflows/e2e-m5-entry-and-gate-scaffolding.yml`. It is
    non-gating, as M1's `e2e-sqlite-store-leases-and-recovery.yml` is.
  - GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
    `.github/workflows/ci.yml`.
  - Proposed per-phase workflow `.github/workflows/e2e-m5-entry-and-gate-scaffolding.yml`,
    following the M4 `e2e-m4-entry-and-gate-scaffolding.yml` pattern.
  - The same commands run on the lanes `tools/harness-gate/lanes/win.ps1` and
    `lanes/wsl.sh`.
- **Secrets**: none.
- **Pre-test bootstrap**: none.
- **Gate provisioning**:
  - **Selector.** `DSH_E2E_SCRATCH` (proposed M5) decides the path. Unset (Forge's gate, the lanes and the
    hosted `harness` job): every dependency below is provisioned in-process under
    `t.TempDir()`. There is no docker and no pre-provisioned service, and these
    scenarios are required, never skipped. Set (the compose job): the same tests put
    their homes and scratch trees on the `scratch` volume at `/scratch`. Nothing else changes.
  - No external connection env-var exists for this phase, so nothing can be skipped.
  - Checker and rule scenarios build their stage records and package graphs in memory
    (in-process).
  - CLI scenarios read committed fixtures (`service:repo-files`, read-only) under
    `tools/harness-gate/closure/testdata/m5/` and
    `tools/harness-gate/acceptance/testdata/authored/`.
  - `go list -deps` runs on the lane's own Go (`service:go-toolchain`) as a subprocess
    into `t.TempDir()`. A missing toolchain is `fail (preflight: go-toolchain)`.

### Scenarios

#### Feature: Build now, close later (D-M5-1, M5-TC-58)

- **Scenario:** A build start is admitted while DH-S-48 is open, a closure is not
  ```gherkin
  @M5-TC-58 @proof:in-process @venue:gate
  Given in-memory stage records in which DH-S-48 has "Closure status: open"
  And DH-S-49 has every step built with its gate rows green
  When the C238 checker evaluates a DH-S-49 build start, a DH-S-49 closure record and a DH-S-58 run record
  Then the build start is admitted
  And the closure record and the DH-S-58 run are refused with a message naming "DH-S-48" and "D-M5-1"
  ```
- **Scenario:** A guarded record marked counted is refused before M4 closes
  ```gherkin
  @M5-TC-58 @proof:in-process @venue:gate @edge
  Given DH-S-48 open and a guarded record for batch 54.7 marked "run kind: counted" with every row passed
  When the checker evaluates it
  Then it is refused naming DH-S-48 and D-M5-1
  And the same record marked "run kind: rehearsal" is accepted and reported "rehearsed, not counted"
  And DH-S-54 stays unclosable
  ```
- **Scenario:** Entry CLI reads the committed DH-S-48 fixtures
  ```gherkin
  @M5-TC-58 @proof:service:repo-files @venue:gate
  Given the committed fixtures tools/harness-gate/closure/testdata/m5/ with one open and one closed DH-S-48 record
  When "GOWORK=off go -C tools/harness-gate run . entry --story harness:DSH-M5 --stage DH-S-58 --root <fixture>" runs against each
  Then it exits 1 naming DH-S-48 for the open fixture and exits 0 for the closed fixture
  ```
- **Scenario:** Stage entry lines are checked per stage
  ```gherkin
  @M5-TC-58 @proof:in-process @venue:gate @edge
  Given DH-S-48 closed and in-memory records where DH-S-41 is not closed
  When entry is evaluated for DH-S-53 (needs S33, S41) and DH-S-51 (needs S35, S43)
  Then DH-S-53 is refused naming DH-S-41 and DH-S-51 is admitted
  And DH-S-59 is refused while DH-S-58 has no closed ClosureRecord
  ```
- **Scenario:** Existing subcommands accept the M5 story
  ```gherkin
  @M5-TC-58 @proof:service:repo-files @venue:gate
  Given the closed DH-S-48 fixture and the eleven M5 skeleton records
  When "records --story harness:DSH-M5" and "ready --story harness:DSH-M5 --stage DH-S-49 --built" run
  Then records exits 0 reporting 11 stage records
  And ready exits 1 naming the unbuilt steps of DH-S-49 and never "unknown story"
  ```

#### Feature: The M5 outcome vocabulary is a closed set

- **Scenario Outline:** An evidence row is accepted or refused by rule
  ```gherkin
  @M5-TC-58 @proof:in-process @venue:gate @edge
  Given an in-memory DH-S-58 evidence row "<id>" with outcome "<outcome>" and preflight link "<link>"
  When the closure check validates the row
  Then the row is <verdict> and the message names rule "<rule>"

  Examples:
    | id                          | outcome                                              | link    | verdict  | rule                         |
    | DH-E-STORE-4                | open (credential policy)                             | none    | accepted | D-M5-3 list                  |
    | DH-E-CONNECT-8              | open (credential policy)                             | none    | accepted | D-M5-3 list                  |
    | DH-E-XCUA-1                 | open (credential policy)                             | none    | refused  | D-M5-3 list                  |
    | DH-E-OAR-1                  | dropped (environment unavailable: oar-node)          | none    | refused  | preflight link required      |
    | DH-E-OAR-1                  | dropped (environment unavailable: oar-node)          | present | accepted | D-M5-5                       |
    | DH-E-HOST-3                 | skip                                                 | none    | refused  | no skip                      |
    | DH-E-ELECTRONUPDATER-2 (macOS) | passed                                            | none    | refused  | macOS not run (D-M5-2)       |
    | DH-E-ELECTRONUPDATER-2 (macOS) | not run (macos-return-stage)                      | none    | accepted | D-M5-2                       |
    | DH-E-MEDIA-6                | fail (preflight: libreoffice)                        | present | accepted | preflight failure is a fail  |
  ```
- **Scenario:** An excluded row marks its deliverables built, not done
  ```gherkin
  @M5-TC-58 @proof:in-process @venue:gate
  Given DH-S-58 evidence with every row passed except DH-E-XCUA-4 "dropped (environment unavailable: speech-recogniser)" with its preflight link
  When the stage-closure check runs
  Then DH-S-58 is closable with XCUA-4 listed as excluded, not passed
  And DH-D-XCUA-4 and DH-D-XCUA-5 are reported "built, not done" on the affected platform
  ```

#### Feature: Held-open register and evidence lint

- **Scenario:** The held-open register closes at the named steps and is empty at M5 close
  ```gherkin
  @M5-TC-58 @proof:in-process @venue:gate
  Given the register with H-15, H-16, H-17, H-18, H-19 and H-20
  When steps 50.8 and 52.13 are recorded built and their batches counted
  Then H-15 and H-20 close at 50.8, H-16, H-17 and H-18 at 52.13, and H-19 reads "withdrawn (WEBAPP-10, 50.7)"
  And the milestone check refuses M5 while any H row is open (M5-DOD-6)
  ```
- **Scenario:** A record holding a secret shape is refused
  ```gherkin
  @M5-TC-58 @proof:in-process @venue:gate @edge
  Given an M5 evidence record whose notes contain a string matching a secretscan.go pattern
  When the evidence lint runs
  Then it fails naming the record and the line, and does not echo the matched value
  ```
- **Scenario:** A record without program version or account class is refused
  ```gherkin
  @M5-TC-58 @proof:in-process @venue:gate @edge
  Given a DH-S-58 row for DH-E-CODEX-1 with outcome passed but no Codex version and no account class
  When the evidence lint runs
  Then it fails naming the two missing fields (TEC-5 rule 6, INV-M5-14)
  ```

#### Feature: Evidence skeletons, enabling table and acceptance index

- **Scenario:** The acceptance index carries every M5 scenario once
  ```gherkin
  @M5-TC-58 @proof:golden @venue:gate
  Given the committed test/harness/acceptance-index.yaml
  When "GOWORK=off go -C tools/harness-gate test ./acceptance/..." loads it
  Then DH-S-58 lists exactly 46 ids and the guarded keys list 5, 4, 5 and 1 ids under DH-S-50, -52, -54 and -56
  And DH-S-51, -53, -55, -57 and -59 list []
  And no id appears twice and "built-through" still reads DH-S-11
  ```
- **Scenario:** The eleven skeleton records parse as open
  ```gherkin
  @M5-TC-58 @proof:service:repo-files @venue:gate
  Given docs/stories/harness-DSH-M5/evidence/DH-S-49.md .. DH-S-59.md
  When the closure record parser reads them
  Then each parses with "Closure status: open", zero ticked steps and every scenario "pending"
  ```
- **Scenario:** The enabling table is prefilled by the decisions
  ```gherkin
  @M5-TC-58 @proof:golden @venue:gate
  Given docs/stories/harness-DSH-M5/evidence/enabling-table.md
  When the C238 enabling-table reader parses it
  Then LLM-7, LLM-8, LLM-9, the STORE-9 contribution and CONNECT-11 read "disabled (open (credential policy), D-M5-3)"
  And CLI-8 and WEBAPP-10 read "disabled for public builds (D-M5-6)"
  And every macOS cell reads "disabled (D-M5-2)"
  ```
- **Scenario:** An unauthored indexed scenario blocks its run
  ```gherkin
  @M5-TC-58 @proof:service:repo-files @venue:gate @edge
  Given a fixture index listing DH-E-XCUA-1 and DH-E-XMISC-4 under DH-S-58
  And a fixture scenarios directory holding only a "//dsh:scenario DH-E-XCUA-1" test with a preflight call and a cleanup call
  When "harness-gate require --stage DH-S-58 --root <fixture>" runs
  Then it exits 1 naming DH-E-XMISC-4 and does not name DH-E-XCUA-1
  ```
- **Scenario:** A scenario test without a cleanup call is not authored
  ```gherkin
  @M5-TC-58 @proof:service:repo-files @venue:gate @edge
  Given a fixture "//dsh:scenario DH-E-XFORGE-1" test with a preflight call and no cleanup call
  When MissingScenarioTests scans the fixture directory
  Then DH-E-XFORGE-1 is reported "missing cleanup"
  ```

#### Feature: Architecture rules (C242, M5-TC-57)

- **Scenario:** Detach outside the allow-list is rejected
  ```gherkin
  @M5-TC-57 @proof:in-process @venue:gate @edge
  Given an in-memory package graph where x/oar and host/openpath both set subprocess.Spec{Detach: true}
  When rule 7 evaluates the graph
  Then exactly one violation names x/oar and host/openpath passes (INV-M5-17)
  ```
- **Scenario:** A second importer of a single-importer module is rejected
  ```gherkin
  @M5-TC-57 @proof:in-process @venue:gate @edge
  Given an in-memory graph in which media/browser/tools imports github.com/chromedp/chromedp
  When rule 4 runs
  Then one violation names media/browser/tools and the rule "single importer"
  And the same graph with the import only in x/browsercdp and testkit/browser passes
  ```
- **Scenario:** A new dialer without a sharing permit fails the census
  ```gherkin
  @M5-TC-57 @proof:in-process @venue:gate @edge
  Given an in-memory graph where session/upload dials without a host/sharing permit kind
  When rule 1 runs
  Then the census fails naming session/upload and listing the 13 allowed kinds
  ```
- **Scenario:** The viewer principal maps to exactly the named operations
  ```gherkin
  @M5-TC-57 @proof:in-process @venue:gate
  Given the route table built in the test
  When rule 6 evaluates the share-viewer principal
  Then its operation set equals {session.open, session.history, session.follow, session.attachment, share.status}
  And adding "session.prompt" to the viewer fails the rule
  ```
- **Scenario:** No model-reachable path to config.Service.Apply, no vendor sign-in, no forge write route
  ```gherkin
  @M5-TC-57 @proof:in-process @venue:gate @edge
  Given an in-memory graph with an edge from x/featureguide to config.Service.Apply, a callback route named "vendor-signin" and a "gh pr merge" verb under x/forge
  When rules 5, 9 and 10 run
  Then three violations are reported, one per rule (INV-M5-7, INV-M5-11)
  ```
- **Scenario:** Default build links no cloud module; each tag links only its own
  ```gherkin
  @M5-TC-57 @proof:service:go-toolchain @venue:gate
  Given the repository at HEAD
  When "go list -deps -json ./cmd/dsh" runs for the default build and for tags dsh_bedrock, dsh_vertex, dsh_azure and dsh_testupdatekey
  Then the default list holds no AWS, Google Cloud or Azure SDK path
  And each tagged list holds only its own cloud SDK, imported only from its llm/provider package
  ```

#### Feature: Default-off composition (M5-TC-56, INV-M5-6)

- **Scenario:** Shipped profiles compose no experimental entry
  ```gherkin
  @M5-TC-56 @proof:golden @venue:gate
  Given every shipped bundle under boot/profile/bundles
  When base, core, web, headless, sdk, acp, minimal and offline are composed
  Then each entry list equals testdata/composed/<profile>.golden
  And no list holds an "x." entry, llm.bedrock, llm.vertex, llm.azure-entra or x/translate/web
  ```
- **Scenario:** A bundle that mounts an experimental entry by default fails the golden
  ```gherkin
  @M5-TC-56 @proof:golden @venue:gate @edge
  Given a test-only bundle layer that adds "x.session-share" to the web profile
  When the web profile is composed
  Then the comparison with web.golden fails and names "x.session-share"
  ```

# Phase 2: Later Framework Pieces and Small Tools

Implementation-plan Phase 2, Stages 2.1-2.5 (impl.md DH-S-49, steps 49.1..49.15).

| Area | Deliverables | Component |
| --- | --- | --- |
| Fiber subscriptions and accessors | CORDIS-6, -11 | C161 |
| Loader merge and mounted groups | LOADER-9, -14 | C162 |
| `str_replace_editor` | FS-8 | C163 |
| Recall | CONTEXT-10 | C164 |
| Terminal location | CONTEXT-11 | C165 |
| Body-word mentions | CONTEXT-12 | C166 |
| Quarantine | STORAGE-10 | C167 |
| Remote watch | SANDBOX-10 | C168 |
| MCP prompt commands | CONNECT-10 | C169 |
| Vendor search | CONNECT-11 | C170 |
| Range image | MEDIA-7 | C171 |
| TypeScript client | SDK-11 | C172 |
| Plugin fiber ownership | EXT-9 | C173 |

Rows: M5-TC-01..M5-TC-06. DH-S-49 has no guarded batch. Its real-environment halves
run in Phase 15: CONTEXT-6 (real tmux), CONNECT-8 (expected `open`) and MEDIA-6 (real
LibreOffice).

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/m5-later-framework-pieces/docker-compose.yml`, added with this phase's
  first stage and modelled on M1's `tests/e2e/sqlite-store-leases-and-recovery/docker-compose.yml`.
  Services:
  - `dsh-home-init`: a one-shot container that creates and owns the `dsh-home` named volume;
  - `harness-m5-tests`: the pinned `golang:1.27` image, with the repository mounted
    read-only, a `go-cache` volume, `GOWORK=off` and `DSH_E2E_STORE_HOME=/dsh-home`. It runs this
    phase's Local test commands.

  Run it with `docker compose run --rm dsh-home-init`, then `docker compose run --rm harness-m5-tests`,
  then `docker compose down -v`. This is the env-var-set path only; the gate never
  uses docker.
- **Local**:
  - `go -C src/go test -race -count=1 ./...` (the CORDIS / LOADER change keeps the
    existing `src/go` suite green).
  - Then `go -C src/harness test -race -shuffle=on -count=1 ./internal/world/fs/tools/... ./internal/context/compact/recall/... ./internal/context/sessionref/... ./internal/context/tmux/... ./internal/storage/attachments/quarantine/... ./internal/world/ssh/... ./internal/connect/mcp/fleet/prompts/... ./internal/connect/web/deepseeksearch/... ./internal/media/office/... ./internal/wire/tsgen/... ./internal/wire/plugin/host/... ./test/e2e/harness-DSH-M5/...`.
- **CI runner**:
  - Compose path: GitHub-hosted `ubuntu-latest` (docker preinstalled), job
    `harness-compose` of the proposed `.github/workflows/e2e-m5-later-framework-pieces.yml`. It is
    non-gating, as M1's `e2e-sqlite-store-leases-and-recovery.yml` is.
  - GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
    `.github/workflows/ci.yml`.
  - Proposed `.github/workflows/e2e-m5-later-framework-pieces.yml`.
  - Both lanes.
- **Secrets**: none. The vendor search is a loopback fake, and no vendor key is read
  (D-M5-3).
- **Pre-test bootstrap**: none.
- **Gate provisioning**:
  - **Selector.** `DSH_E2E_STORE_HOME` (existing; read by the M1 SQLite e2e tests) decides the path. Unset (Forge's gate, the lanes and the
    hosted `harness` job): every dependency below is provisioned in-process under
    `t.TempDir()`. There is no docker and no pre-provisioned service, and these
    scenarios are required, never skipped. Set (the compose job): the same tests put
    their homes and scratch trees on the `dsh-home` volume at `/dsh-home`. Nothing else changes.
  - **Services.** Every dependency is a TEC-2 service started by the test:
    - `service:sqlite-embedded` on a `testkit/temphome` home;
    - `service:tempfs`;
    - `service:fake-ssh` (`testkit/fakessh` with the watching helper, `testkit/clock`
      for poll intervals);
    - `service:stub-mcp` with prompt templates;
    - `service:loopback-http` (fake vendor search);
    - `service:fake-soffice` with the range render;
    - `service:stub-plugin` in slow-consumer mode;
    - `golden` for the TypeScript client against `src/harness/clients/typescript/`.
  - **Env-vars.** `DSH_SOFFICE` and `DSH_SSH_HOST_ALIAS` are never read in this phase.
    Their real counterparts belong to Phase 15. No scenario can skip.

### Scenarios

#### Feature: Fiber subscriptions and loader merge (M5-TC-01)

- **Scenario:** A subscription ends with its fiber
  ```gherkin
  @M5-TC-01 @proof:in-process @venue:gate
  Given a root fiber with child A that registers ctx.OnStatus
  When A is disposed and a sibling then changes status
  Then A's callback is not invoked
  And the root's effect count is back to its value before A started
  ```
- **Scenario:** Accessors return isolated copies
  ```gherkin
  @M5-TC-01 @proof:in-process @venue:gate @edge
  Given a fiber with two children and one provided service
  When the slice returned by Children() is mutated
  Then a second Children() still returns both children and no OnFiber subscriber was notified
  ```
- **Scenario:** Three-way merge keeps edits to different fields; the file wins a conflict
  ```gherkin
  @M5-TC-01 @proof:in-process @venue:gate
  Given a base entry {a: 1, b: 1}, a runtime edit a: 2 and a file edit b: 3
  When the loader merges them
  Then the result is {a: 2, b: 3} with no conflict record
  But when both edit a, the file value wins and exactly one conflict record is emitted
  ```
- **Scenario:** A mounted group reloads only the changed child
  ```gherkin
  @M5-TC-01 @proof:service:tempfs @venue:gate
  Given a group entry mounting children.yml with entries X and Y in t.TempDir()
  When only Y's bytes change on disk
  Then the loader reloads Y and X keeps its fiber identity
  ```

#### Feature: str_replace_editor obeys the fence (M5-TC-02)

- **Scenario:** Replace needs exactly one match
  ```gherkin
  @M5-TC-02 @proof:service:tempfs @venue:gate @edge
  Given a workspace file containing "foo" twice
  When str_replace_editor str_replace replaces "foo"
  Then it fails with fs/match-count naming 2 and the file bytes are unchanged
  And with exactly one occurrence the file changes and one file record is appended
  ```
- **Scenario:** Paths outside the fence are refused before any write
  ```gherkin
  @M5-TC-02 @proof:service:tempfs @venue:gate @edge
  Given a fence rooted at a temp workspace
  When "create" targets "../outside.txt" and a policy-denied path
  Then both are refused before any write and no file exists outside the root
  ```

#### Feature: Recall, mentions and quarantine (M5-TC-03)

- **Scenario:** Recall reads only the caller's session
  ```gherkin
  @M5-TC-03 @proof:service:sqlite-embedded @venue:gate
  Given a temp home with session S1 compacted twice and session S2
  When the recall tool in S1 asks for page 1 and then for an S2 event id
  Then page 1 renders S1's replaced events in order
  And the S2 request returns recall/not-in-session
  ```
- **Scenario:** Body words rank below titles in @-mentions
  ```gherkin
  @M5-TC-03 @proof:service:sqlite-embedded @venue:gate
  Given session A titled "deploy" and session B that mentions "deploy" only in a message body
  When "@deploy" candidates are listed
  Then A is first and B second
  ```
- **Scenario:** A deleted image is quarantined exactly once
  ```gherkin
  @M5-TC-03 @proof:service:sqlite-embedded @venue:gate @edge
  Given a session referencing an image blob that is then deleted from disk
  When two readers resolve it concurrently
  Then exactly one attachment/quarantined event is appended and both readers get the same placeholder bytes
  ```

#### Feature: Terminal location (M5-TC-04)

- **Scenario Outline:** A terminal line appears only on a pane answer
  ```gherkin
  @M5-TC-04 @proof:in-process @venue:gate
  Given a fake shell-call result "<result>"
  When the context line is built
  Then the line is "<line>"

  Examples:
    | result                                 | line                     |
    | pane answers %3                        | terminal: tmux pane %3   |
    | probe denied                           | (none)                   |
    | only TMUX inherited, no pane answer    | (none)                   |
  ```

#### Feature: Prompt commands, vendor search and remote watch (M5-TC-05)

- **Scenario:** An MCP prompt becomes a human command, never a tool
  ```gherkin
  @M5-TC-05 @proof:service:stub-mcp @venue:gate
  Given testkit/stubmcp exposing prompt review(file)
  When the fleet starts
  Then "/mcp:stub:review" is in the human command list with argument "file"
  And the model's tool list has no prompt entry
  And invoking it sends the rendered text as the user's message
  ```
- **Scenario:** A search request is logged before it is sent
  ```gherkin
  @M5-TC-05 @proof:service:loopback-http @venue:gate
  Given the fake vendor search on loopback and a session log
  When the model calls search
  Then the search/request event's commit precedes the fake's recorded HTTP request
  ```
- **Scenario:** Unsourced answers are labelled and warned
  ```gherkin
  @M5-TC-05 @proof:service:loopback-http @venue:gate @edge
  Given the fake returning three answers with no source blocks
  When three searches run
  Then each result carries "unsourced" and the third also carries the warning
  ```
- **Scenario:** Remote watch resyncs after a reconnect, and falls back to polling
  ```gherkin
  @M5-TC-05 @proof:service:fake-ssh @venue:gate @edge
  Given testkit/fakessh with a watching helper on a remote dir
  When a file is created, the connection drops, a second file is created and the connection returns
  Then the watcher reports the first create, a "resync", then the second create, with no duplicate
  And with a helper that reports watch unsupported, a change is reported within two fake-clock poll intervals with mode=poll
  ```

#### Feature: Range image, TypeScript client and plugin fiber (M5-TC-06)

- **Scenario:** An invalid range is refused before soffice starts
  ```gherkin
  @M5-TC-06 @proof:service:fake-soffice @venue:gate @edge
  Given testkit/fakesoffice recording each start and a workbook with sheet "Data"
  When office_render runs for "Missing!A1:B2"
  Then it fails with office/range and fakesoffice recorded zero starts
  And "Data!A1:B2" yields the fixed PNG and the workbook's hash is unchanged
  ```
- **Scenario:** The generated TypeScript client equals the checked-in copy
  ```gherkin
  @M5-TC-06 @proof:golden @venue:gate
  Given the protocol schema at HEAD
  When tsgen generates into t.TempDir()
  Then every file equals src/harness/clients/typescript/ byte for byte
  ```
- **Scenario:** A stalled plugin gets a gap and the session keeps going
  ```gherkin
  @M5-TC-06 @proof:service:stub-plugin @venue:gate @edge
  Given testkit/stubplugin in slow-consumer mode subscribed to committed events
  When twice the queue bound of events are committed
  Then the session never blocks
  And the plugin receives one events/gap naming the skipped range, then later events in order
  ```
- **Scenario:** Plugin records carry the host-set owner; skills vanish with the plugin
  ```gherkin
  @M5-TC-06 @proof:service:sqlite-embedded @venue:gate @edge
  Given a plugin that calls AppendPluginRecord with an owner field naming another plugin, and registers a skill provider
  When the record is stored and the plugin is then stopped
  Then the stored owner is the calling plugin's id
  And the skill list no longer contains its skills
  ```

# Phase 3: Senders, Uploads, Importer and Updater (gate)

Implementation-plan Phase 3, Stages 3.1-3.7 (impl.md DH-S-50, steps 50.1..50.8 plus
C243).

| Area | Deliverables | Component |
| --- | --- | --- |
| Typed telemetry channels and usage counting | HOST-6, UICORE-9 | C174, C175 |
| Consented session upload | VIEW-9 | C176 |
| Session-log contribution | STORE-9 | C177 |
| Upstream format-4 importer | STORE-10 | C178 |
| Updater | CLI-8 | C180 |
| Page update status | WEBAPP-10 | C181 |
| Feedback upload (closes H-15) | HUMAN-10 | C182 |
| "Open in" | HOST-9 | C179 |
| Session panel (closes H-20) | UISIDE-9 | C183 |
| Signed update manifest publisher | -- | C243 |

Rows: M5-TC-07..M5-TC-12. The guarded batch 50.9 is Phase 4. Under D-M5-6 the updater
and C243 are proven only with the tag-gated test key `dsh_testupdatekey`; a public
build reports "no update source".

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/m5-senders-uploads-importer-updater/docker-compose.yml`, added with this phase's
  first stage and modelled on M1's `tests/e2e/sqlite-store-leases-and-recovery/docker-compose.yml`.
  Services:
  - `dsh-home-init`: a one-shot container that creates and owns the `dsh-home` named volume;
  - `harness-m5-tests`: the pinned `golang:1.27` image, with the repository mounted
    read-only, a `go-cache` volume, `GOWORK=off` and `DSH_E2E_STORE_HOME=/dsh-home`. It runs this
    phase's Local test commands.

  Run it with `docker compose run --rm dsh-home-init`, then `docker compose run --rm harness-m5-tests`,
  then `docker compose down -v`. This is the env-var-set path only; the gate never
  uses docker.
- **Local**:
  - `go -C src/harness test -race -count=1 ./internal/host/telemetry/report/... ./internal/ui/usage/... ./internal/session/upload/... ./internal/session/logupload/... ./internal/session/upstreamimport/... ./internal/host/openpath/... ./internal/ui/openin/... ./internal/human/feedback/... ./internal/update/... ./internal/ui/product/... ./test/e2e/harness-DSH-M5/...`.
  - `go -C src/harness test -race -tags dsh_testupdatekey ./internal/update/...` for the
    tagged half.
  - `$env:GOWORK='off'; go -C tools/harness-gate test -count=1 ./publish/...` for C243.
- **CI runner**:
  - Compose path: GitHub-hosted `ubuntu-latest` (docker preinstalled), job
    `harness-compose` of the proposed `.github/workflows/e2e-m5-senders-uploads-importer-updater.yml`. It is
    non-gating, as M1's `e2e-sqlite-store-leases-and-recovery.yml` is.
  - GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
    `.github/workflows/ci.yml`, plus proposed
    `.github/workflows/e2e-m5-senders-uploads-importer-updater.yml`.
  - The browser-lane halves (upload panel, "open in" panel, update status rows) run in
    `.github/workflows/harness-browser-lane.yml`, jobs `lane-linux` and
    `lane-windows`.
- **Secrets**: none. The update key pair used on the gate is a committed **test** pair
  under `internal/update/testdata/` and `tools/harness-gate/publish/testdata/`. It can
  sign nothing that a public build trusts, because the test public key is compiled only
  under `dsh_testupdatekey`.
- **Pre-test bootstrap**: none.
- **Gate provisioning**:
  - **Selector.** `DSH_E2E_STORE_HOME` (existing; read by the M1 SQLite e2e tests) decides the path. Unset (Forge's gate, the lanes and the
    hosted `harness` job): every dependency below is provisioned in-process under
    `t.TempDir()`. There is no docker and no pre-provisioned service, and these
    scenarios are required, never skipped. Set (the compose job): the same tests put
    their homes and scratch trees on the `dsh-home` volume at `/dsh-home`. Nothing else changes.
  - **Env-vars.** `DSH_RECORDING_COLLECTOR_URL`, `DSH_VENDOR_UPLOAD_URL`,
    `DSH_UPDATE_FEED_URL` and `DSH_UPSTREAM_SESSIONS_DIR` are unset on the gate and
    never consulted by gate tests.
  - **Services the test starts itself:**
    - `testkit/uploadsink` (recording collector);
    - the fake vendor session-log endpoint (2xx/4xx/413);
    - `testkit/updatefeed`, which signs `update.json`, `SHA256SUMS` and an archive at
      test time with the committed test key, plus tampered and foreign-key variants.
      All three run on loopback (`service:loopback-http`).
  - **Process control.** `testkit/dshbin` + `testkit/launcher` give
    kill-and-restart (`service:dsh-process`).
  - **Importer input.** The committed synthetic format-4 fixture.
  - **Browser-lane halves.** `browser.Require` fails, never skips. Their gate halves are
    render goldens. No scenario can skip.

### Scenarios

#### Feature: Senders are typed, counted and silent by default (M5-TC-07)

- **Scenario:** A fresh home sends nothing in any shipped profile
  ```gherkin
  @M5-TC-07 @proof:service:loopback-http @venue:gate
  Given each shipped profile booted on a fresh temp home with every sender endpoint pointed at uploadsink
  When the UI is opened, a replayed turn runs and the host idles past the fake-clock report interval
  Then uploadsink recorded zero requests and the home has no identity file
  ```
- **Scenario:** The sender table is unchanged by M5
  ```gherkin
  @M5-TC-07 @proof:golden @venue:gate
  Given sharing.Senders() at HEAD
  When it is rendered
  Then it equals host/sharing/testdata/senders.golden: the same 13 kinds in the same order
  ```
- **Scenario Outline:** Each M5 sender kind works only when toggled on by itself
  ```gherkin
  @M5-TC-07 @proof:service:loopback-http @venue:gate
  Given a fresh home with only sender kind "<kind>" turned on and uploadsink recording
  When the feature that uses "<kind>" runs once
  Then uploadsink holds requests of kind "<kind>" only
  And model-request, mcp and web-fetch callers behave as before

  Examples:
    | kind                       |
    | analytics                  |
    | telemetry                  |
    | session-upload             |
    | feedback                   |
    | session-log-contribution   |
    | update-check               |
    | translation                |
    | speech-audio               |
  ```
- **Scenario:** An undeclared report field is refused
  ```gherkin
  @M5-TC-07 @proof:in-process @venue:gate @edge
  Given a report.Key declared with fields {view}
  When a caller emits it with an extra free-text field
  Then report/undeclared-field is returned and nothing is queued
  ```
- **Scenario:** The off-switch silences every automatic sender but an explicit dsh update
  ```gherkin
  @M5-TC-07 @proof:service:loopback-http @venue:gate @edge
  Given analytics, telemetry and update-check on, with uploadsink and updatefeed recording
  When DSH_SHARING_OFF=1 is set in the launcher environment and usage events are emitted
  Then no request reaches uploadsink or updatefeed and each permit context ends with sharing/withdrawn
  But an explicit "dsh update --check" still reaches updatefeed (DH-ADR-27)
  ```

#### Feature: "Open in" is local-owner only (M5-TC-08)

- **Scenario:** A detached start uses only catalogue argv
  ```gherkin
  @M5-TC-08 @proof:in-process @venue:gate
  Given a fake locator catalogue and a fake subprocess starter that records the Spec
  When the owner opens registered workspace W in "editor"
  Then the recorded Spec has Detach true, argv [locator, W], null-device streams and no Registry entry
  ```
- **Scenario:** An unregistered path or a remote principal is refused
  ```gherkin
  @M5-TC-08 @proof:in-process @venue:gate @edge
  Given the fake catalogue and the recording starter
  When "open in" is requested for a path that is not a registered workspace, and again by a LAN principal for W
  Then the first fails openpath/unregistered, the second fails with the owner-local access error
  And the starter recorded nothing
  ```
- **Scenario:** The panel shows "open in" only to the local owner
  ```gherkin
  @M5-TC-08 @proof:golden @venue:gate
  Given the session panel rendered for a LAN principal and for the local owner
  When both renders are compared with their goldens
  Then only the owner render contains "open in" and "Create your plugin"
  ```
- **Scenario:** The panel works in Chrome
  ```gherkin
  @M5-TC-08 @proof:service:chromium @venue:browser-lane
  Given the host on the browser lane with DSH_BROWSER from the hosted image
  When the owner opens the session panel and chooses "Create your plugin"
  Then "open in" lists the catalogue entries and a new session opens with preset "creator"
  ```

#### Feature: Consented upload and feedback upload (M5-TC-09)

- **Scenario:** Nothing before Authorise, exactly the preview after
  ```gherkin
  @M5-TC-09 @proof:service:loopback-http @venue:gate
  Given a temp-home session with 40 events and uploadsink recording
  When Preview(30) runs, 10 more events are appended and Authorise is called
  Then zero requests precede Authorise
  And the digest of what uploadsink received equals the preview digest of events 0..30
  And no event after 30 is ever sent
  ```
- **Scenario:** A restart resumes only when the fingerprint and digest still match
  ```gherkin
  @M5-TC-09 @proof:service:dsh-process @venue:gate @edge
  Given an authorised upload killed by testkit/launcher after its first batch
  When the host restarts unchanged
  Then the upload resumes after the recorded watermark
  But when a redactor is added, or a baseline secret is changed, before the restart
  Then the upload ends needs-reconfirmation and uploadsink receives zero further requests
  ```
- **Scenario:** The off-switch cancels and is never resumed
  ```gherkin
  @M5-TC-09 @proof:service:dsh-process @venue:gate @edge
  Given an authorised upload in progress
  When the off-switch is set, then cleared, and the host restarts
  Then the upload reads cancelled and uploadsink received nothing after the switch
  ```
- **Scenario:** Feedback attaches only a confirmed upload
  ```gherkin
  @M5-TC-09 @proof:service:loopback-http @venue:gate @edge
  Given a feedback draft with "attach session" ticked
  When it is submitted without Authorise
  Then the feedback request carries no session records
  And after Authorise it carries exactly the authorised digest
  ```
- **Scenario:** The upload panel shows count, digest and the confirm action
  ```gherkin
  @M5-TC-09 @proof:golden @venue:gate
  Given a preview of 30 records
  When the session panel is rendered
  Then the HTML equals testdata/upload_panel.golden
  ```

#### Feature: Session-log contribution (M5-TC-10)

- **Scenario:** An oversized event is elided and the upload continues
  ```gherkin
  @M5-TC-10 @proof:service:loopback-http @venue:gate @edge
  Given contribution on, the fake vendor endpoint, and a session with one 5 MiB event between two small ones
  When contribution runs
  Then the fake receives the two small events and one elision record naming the big event's seq
  ```
- **Scenario:** A vendor rejection opens the breaker until the next session
  ```gherkin
  @M5-TC-10 @proof:service:loopback-http @venue:gate @edge
  Given the fake answering 4xx once
  When two more turns run
  Then exactly one contribution request was sent, a logupload/breaker-open event is in the log
  And the model requests still completed without the field
  ```
- **Scenario:** Excluded events never leave and the setting ships off
  ```gherkin
  @M5-TC-10 @proof:service:loopback-http @venue:gate
  Given RegisterExclusion("secret/*") and a secret/x event, with contribution switched on in a test layer
  When contribution runs
  Then the fake receives no secret/x body
  And in every shipped profile the contribution setting reads off (D-M5-3)
  ```

#### Feature: Upstream format-4 importer (M5-TC-11)

- **Scenario:** The format-4 fixture imports to the committed dump
  ```gherkin
  @M5-TC-11 @proof:golden @venue:gate
  Given the committed synthetic format-4 fixture and a fresh temp home
  When "dsh import upstream <fixture>" runs
  Then the imported event dump equals session/upstreamimport/testdata/format4/expected.golden
  And the fixture's bytes are unchanged
  ```
- **Scenario:** An older format is refused whole; a dry run writes nothing
  ```gherkin
  @M5-TC-11 @proof:service:sqlite-embedded @venue:gate @edge
  Given a directory with one good format-4 file and one format-2 file
  When "dsh import upstream --dry-run" runs, then the real import
  Then the dry run lists one import and one refusal (upstream/format-unsupported) and the database hash is unchanged
  And the real import writes one session and refuses the other whole
  ```
- **Scenario:** A crash mid-import leaves no partial session
  ```gherkin
  @M5-TC-11 @proof:service:dsh-process @venue:gate @edge
  Given a two-session import killed by launcher after the first session's blobs
  When the home is reopened
  Then the store holds zero or exactly the first complete session and no orphan event (INV-M5-4)
  ```

#### Feature: Updater, page status and the signed manifest publisher (M5-TC-12)

- **Scenario Outline:** dsh update refuses an unverified or unowned binary
  ```gherkin
  @M5-TC-12 @proof:service:loopback-http @venue:gate @edge
  Given a dsh_testupdatekey build copied into a temp dir and updatefeed serving "<feed>"
  When "dsh update --yes" runs from "<location>"
  Then it exits non-zero naming "<check>" and the binary's SHA-256 is unchanged

  Examples:
    | feed                       | location              | check                 |
    | tampered manifest          | writable temp dir     | signature             |
    | foreign-key manifest       | writable temp dir     | signature (key id)    |
    | archive digest mismatch    | writable temp dir     | digest                |
    | valid                      | read-only temp dir    | not owned / read-only |
  ```
- **Scenario:** A running host keeps its image and reports restart pending
  ```gherkin
  @M5-TC-12 @proof:service:dsh-process @venue:gate
  Given a host started by launcher from a temp-dir copy of a dsh_testupdatekey build of version N
  When "dsh update --yes" swaps the file from the valid feed for N+1
  Then the running host still reports N with RestartPending true
  And after restart it reports N+1 and the previous copy is removed after first start
  ```
- **Scenario:** A public build has no update source
  ```gherkin
  @M5-TC-12 @proof:service:go-toolchain @venue:gate @edge
  Given a default build without dsh_testupdatekey
  When "dsh update" and "dsh update --check" run with uploadsink as a request trap
  Then each prints "no update source" and no request is made (D-M5-6)
  ```
- **Scenario:** The check is a sender: off means silence, on means manifest only
  ```gherkin
  @M5-TC-12 @proof:service:loopback-http @venue:gate
  Given update.check off and updatefeed recording
  When the host idles past the fake-clock check interval
  Then updatefeed recorded zero requests
  And with the check on, exactly one manifest and one signature request and no archive request
  ```
- **Scenario:** C243 renders a verifiable manifest
  ```gherkin
  @M5-TC-12 @proof:golden @venue:gate
  Given the committed fixed candidate and the committed test key pair
  When the update-metadata publish step runs for channel stable with release kind test-key
  Then update.json equals testdata/update.json.golden
  And update.json.sig and SHA256SUMS.sig verify under the test public key
  ```
- **Scenario:** C243 refuses the test key for a public release
  ```gherkin
  @M5-TC-12 @proof:in-process @venue:gate @edge
  Given the test key and a release marked public
  When the publisher's release-kind check runs
  Then it refuses with publish/test-key-public (D-M5-6, R-10) before any file is opened
  ```
- **Scenario:** The invoked metadata step fails closed without a key
  ```gherkin
  @M5-TC-12 @proof:service:tempfs @venue:gate @edge
  Given a candidate with release kind test-key (which invokes update-metadata), no update key configured and an output dir from t.TempDir()
  When the publish step runs for channel stable
  Then it exits non-zero naming the missing key
  And none of update.json, update.json.sig, SHA256SUMS, SHA256SUMS.sig exists in the output dir
  ```
- **Scenario:** A public M5 release succeeds without update metadata
  ```gherkin
  @M5-TC-12 @proof:service:tempfs @venue:gate
  Given a candidate, release kind public, no update key configured, and release and evidence dirs created by the test under t.TempDir()
  When publishcmd runs into the temp release directory
  Then it exits 0 and the update-metadata spy recorded zero calls
  And none of update.json, update.json.sig, SHA256SUMS, SHA256SUMS.sig is written to the release directory or listed in the attached-asset manifest
  And the release evidence file contains "update metadata: none (D-M5-6)"
  ```
- **Scenario:** The page shows verified result and restart pending
  ```gherkin
  @M5-TC-12 @proof:golden @venue:gate
  Given update.Status with a verified N+1 and RestartPending true
  When ui/product is rendered
  Then the two rows and "check now" equal their golden, and "check now" fetches the manifest only
  ```
- **Scenario:** Update status in Chrome
  ```gherkin
  @M5-TC-12 @proof:service:chromium @venue:browser-lane
  Given a host on the browser lane pointed at updatefeed with the check on
  When the owner opens the product page and presses "check now"
  Then the notice names N+1 and the "dsh update" command, and the host still reports N
  ```

# Phase 4: Guarded Batch 50.9 -- Upload, Import, Update and Second Device

Implementation-plan Stage 3.8 is the rehearsal; Stage 11.1 is the counted run (impl.md
DH-S-50 step 50.9, row M5-TC-13). This batch has five scenarios:

- **DH-E-STORE-3.** Real upstream format-4 sessions.
- **DH-E-VIEW-4.** Consented upload into a real collector or vendor endpoint.
- **DH-E-ELECTRONUPDATER-2.** `dsh update` on real operating systems.
- **DH-E-WEBAPP-3.** A second machine follows a session across an N to N+1 replace.
- **DH-E-STORE-4.** The real DeepSeek API accepts a session-log upload. It needs a vendor
  API key, so under D-M5-3 it is **never run**. It reads `open (credential policy)`.

A rehearsal run happens while `harness-gate entry --stage DH-S-50` still refuses. It
writes a rehearsal record and fills no row. Only the Stage 11.1 run, after DH-S-49..57
code has merged, writes counted rows.

### Setup
- **Type**: lab-bare-metal
- **Local**:
  - **Machines.** The owner-approved lane machine: Windows 11 with WSL 2, an ext4
    scratch disk, Chrome for Testing as `DSH_BROWSER`. A second machine on the same
    network has a browser and the run's per-run CA in its trust store.
  - **Per row.** Follow "Lab run procedure" steps 1-4 with `<n>` = 50. The ids are
    STORE-3, VIEW-4, ELECTRONUPDATER-2 and WEBAPP-3; STORE-4 is removed from the list.
    The rows are recorded in `docs/stories/harness-DSH-M5/evidence/DH-S-50.md`. Once
    implementation-plan Stage 3.8 registers the batch, the proposed
    `harness-gate guarded --story harness:DSH-M5 --batch 50.9 --lane wsl` replaces steps
    3-4.
  - **Windows.** The Windows half of ELECTRONUPDATER-2 repeats step 3 from native
    Windows (PowerShell form of step 2), with only that id in `DSH_REQUIRE_SCENARIOS`.
- **CI runner**:
  - **ADO.** Agent pool `forge-lab-hw`.
  - **GitHub self-hosted labels:**
    - `[self-hosted, forge-lab-hw, linux, wsl, dsh-m5-guarded, dsh-chrome-cft, recording-proxy]`
      for STORE-3, VIEW-4 and the Linux half of ELECTRONUPDATER-2;
    - `[self-hosted, forge-lab-hw, windows, dsh-m5-guarded]` for the Windows half of
      ELECTRONUPDATER-2;
    - `[self-hosted, forge-lab-hw, linux, wsl, dsh-m5-guarded, second-machine]` for
      WEBAPP-3.
  - **Dispatch (proposed).** A `dh-s-50` job in `.github/workflows/harness-scenarios.yml`
    with these labels. Today that workflow has no such job, and `stage: DH-S-50` would
    reach only the hosted preflight job (see "Lab run procedure").
  - **STORE-4.** No runner job ever runs it.
- **Secrets**:
  - **Azure Key Vault.** `kv-forge-dsh-m5`, read through ADO variable group
    `forge-dsh-m5-lab`:
    - entry `dsh-m5-lab-runner-token` (runner registration);
    - entry `dsh-m5-test-update-signing-key` (proposed). This is the private half of the
      test update key. The ELECTRONUPDATER-2 feed is signed with it by C243 with release
      kind `test-key`.
  - **GitHub environment.** `dsh-m5-guarded`, with the owner as required reviewer.
    Secrets:
    - `DSH_LAB_RUNNER_TOKEN`;
    - `DSH_TEST_UPDATE_SIGNING_KEY` (proposed, same value as the Key Vault entry).
  - **Not secrets.** These are endpoints and paths, given to the run as env-var names
    only:
    - `DSH_UPDATE_FEED_URL`;
    - `DSH_RECORDING_COLLECTOR_URL`;
    - `DSH_VENDOR_UPLOAD_URL`;
    - `DSH_UPSTREAM_SESSIONS_DIR`;
    - `DSH_TLS_PROXY_URL` / `DSH_EXTRA_CA_CERTS`;
    - `DSH_SECOND_BROWSER_URL`.
  - **D-M5-3.** No vendor or cloud API key exists in either store.
- **Pre-test bootstrap**:
  1. `GOWORK=off go -C tools/harness-gate run . entry --story harness:DSH-M5 --stage DH-S-50`.
     A refusal makes this a rehearsal (Stage 3.8); exit 0 makes it counted (Stage 11.1).
  2. Assign the ids explicitly ("Lab run procedure" step 2):
     `export DSH_REQUIRE_SCENARIOS="$(GOWORK=off go -C tools/harness-gate run . require --root ../.. --stage DH-S-50)"`.
     Then remove `DH-E-STORE-4` from the value, leaving the four runnable ids. STORE-4 is
     pre-written as `open (credential policy)`.
  3. Build `$DSH_BIN` for N and N+1 with `-tags dsh_testupdatekey`, recording each
     SHA-256.
  4. Publish the private feed: run the C243 `publishcmd` with release kind `test-key`
     and channel `stable`, using the `DSH_TEST_UPDATE_SIGNING_KEY` key, into the
     directory served at `DSH_UPDATE_FEED_URL`.
  5. Run the TEC-3 preflights:
     - `upstream-sessions`: read both file headers;
     - `vendor-upload-endpoint` or `recording-collector`: authenticated no-op probe;
     - `published-release`: fetch and verify the manifest;
     - `second-machine-browser`: load the login page;
     - `linux-wsl` and `windows-host`.
- **Gate provisioning**: not applicable (lab).
  - A failed preflight writes `fail (preflight: <service>)` for each row that needs the
    service, and DH-S-50 stays open.
  - An environment the owner cannot obtain is recorded as `dropped`, with its preflight
    record attached.
  - No row is ever skipped. The gate counterparts of these rows are Phase 3 (M5-TC-09,
    -11, -12).

### Scenarios

#### Feature: Real upstream sessions are imported (DH-E-STORE-3)

- **Scenario:** Format-4 sessions import and an older one is refused whole
  ```gherkin
  @DH-E-STORE-3 @M5-TC-13 @proof:service:upstream-sessions @venue:guarded @run:counted @platform:linux-wsl
  Given DSH_UPSTREAM_SESSIONS_DIR holding sessions written by a published upstream release at format 4 (plain, subagent child, compacted) and one at format 3
  And an empty scratch home
  When "dsh import upstream --dry-run" runs, then the real import, then each imported session is opened in the web UI
  Then the three format-4 sessions import once each
  And each one's derived message history equals upstream's own export of the same files
  And the format-3 session is refused with a message that says to upgrade it with upstream
  And the upstream files are byte-identical afterwards, with the before/after listing in the record
  ```
- **Scenario:** Cleanup leaves the upstream root intact
  ```gherkin
  @DH-E-STORE-3 @M5-TC-13 @venue:guarded @edge
  Given a finished STORE-3 run
  When cleanup runs
  Then the scratch home is deleted
  And the upstream root is kept, plus the refusal report when any result differed
  ```

#### Feature: Nothing uploaded without consent (DH-E-VIEW-4)

- **Scenario:** Consent, restart and off-switch against a real collector
  ```gherkin
  @DH-E-VIEW-4 @M5-TC-13 @proof:service:recording-collector @venue:guarded @run:counted @platform:linux-wsl
  Given a real OpenTelemetry Collector at DSH_RECORDING_COLLECTOR_URL writing received logs to a file
  And a temporary home whose session's tool output contains a planted secret value
  When feedback is submitted with default settings
  Then the collector file is empty
  When session upload is turned on, the preview is declined, then accepted, and the host is killed after the first batch
  Then nothing arrived for the declined submission and the preview counts match what later arrives
  When the host restarts
  Then the upload resumes after the recorded watermark
  And the collector ends with one record per event up to the feedback event, with the planted value masked
  When the off-switch is set during another upload
  Then no request is made after the switch and the session shows the upload as cancelled
  ```
- **Scenario:** The vendor endpoint sees zero requests before Authorise
  ```gherkin
  @DH-E-VIEW-4 @M5-TC-13 @proof:service:vendor-upload-endpoint @venue:guarded @edge
  Given DSH_VENDOR_UPLOAD_URL for an opted-in test account and DSH_TLS_PROXY_URL capturing
  When the VIEW-4 flow runs against the vendor endpoint instead of the collector
  Then the capture has zero upload requests before Authorise and exactly the confirmed records after it
  ```

#### Feature: dsh update on real operating systems (DH-E-ELECTRONUPDATER-2)

- **Scenario Outline:** The binary is replaced and the running host is left alone
  ```gherkin
  @DH-E-ELECTRONUPDATER-2 @M5-TC-13 @proof:service:published-release @venue:guarded @run:counted
  Given dsh N unpacked from its test-key release archive into a writable directory on "<platform>"
  And the private feed at DSH_UPDATE_FEED_URL serving N+1 signed with the test key
  And a web host of N running from the writable copy
  When the controller runs "dsh update --check", then "dsh update", then "dsh --version"
  Then --check reports N+1 and changes nothing
  And the binary's checksum equals N+1's and it reports N+1
  And the running host still answers, reports N and says a restart is pending
  And no run writes outside the binary's directory and the temporary directory

  Examples:
    | platform     | lane |
    | linux-wsl    | wsl  |
    | windows-host | win  |
  ```
- **Scenario:** A tampered archive and a read-only copy are refused
  ```gherkin
  @DH-E-ELECTRONUPDATER-2 @M5-TC-13 @venue:guarded @edge
  Given the same feed with an altered archive, and a second copy of N in a read-only directory
  When "dsh update" runs against the altered feed, and from the read-only copy
  Then the altered archive is refused and the binary still reports N
  And the read-only copy is refused with a message naming the reason
  ```
- **Scenario:** The macOS third is not run
  ```gherkin
  @DH-E-ELECTRONUPDATER-2 @M5-TC-13 @venue:guarded @edge @expect:not-run
  Given the impl.md text "three operating systems" and no macOS lab runner for M5
  When the 50.9 record is written
  Then the macOS row reads "not run (macos-return-stage)" and does not count as a pass
  ```

#### Feature: A second device follows the session across a replace (DH-E-WEBAPP-3)

- **Scenario:** Both pages stream, share the draft and offer a reload after N to N+1
  ```gherkin
  @DH-E-WEBAPP-3 @M5-TC-13 @proof:service:second-machine-browser @venue:guarded @run:counted
  Given two machines on one network, dsh N with a TLS certificate the second machine trusts, and N+1 beside it
  And the second machine's browser driven through DSH_SECOND_BROWSER_URL
  When the host starts with TLS, the first machine opens it, "dsh web --no-open" runs again and the second machine opens the printed link
  Then both show the session list
  And the second command printed where to look and no link
  And the second page has no "open in" action and shows the owner's language
  When a message is sent on the first machine and a draft is typed on the second
  Then both show the answer streaming and the first shows the same draft
  When the host is stopped, N+1 is put in place of N by hand and started again
  Then both pages show "host not reachable", then the reload prompt, and neither reloads by itself
  And after choosing reload each page is from N+1 and the draft is still in the second composer
  ```
- **Scenario:** Cleanup restores the trust store
  ```gherkin
  @DH-E-WEBAPP-3 @M5-TC-13 @venue:guarded @edge
  Given a finished WEBAPP-3 run
  When cleanup runs
  Then the host is stopped, the N binary restored, the certificate removed from the second machine's trust store and the home deleted
  ```

#### Feature: Credential-policy row and rehearsal records (C238)

- **Scenario:** STORE-4 is open, not dropped, and never run
  ```gherkin
  @DH-E-STORE-4 @M5-TC-13 @proof:service:repo-files @venue:gate @expect:open
  Given no vendor key in any store (D-M5-3)
  When the 50.9 record is checked by C238
  Then DH-E-STORE-4 reads "open (credential policy)" and no runner job attempted it
  And the record is accepted as a rehearsal
  And on the counted run the open STORE-4 row does not hold DH-S-50: the batch is complete once the four applicable rows are passed or carry their own allowed exclusion (tech-spec "Guarded batch complete")
  And STORE-9 contribution stays disabled in the enabling table
  ```
- **Scenario:** A rehearsal fills no counted row
  ```gherkin
  @M5-TC-13 @venue:guarded @run:rehearsal @edge
  Given "harness-gate entry --stage DH-S-50" refuses because DH-S-49 code has not merged
  When the 50.9 batch runs
  Then a rehearsal record is written beside the evidence file
  And DH-S-50.md gains no counted row
  ```
- **Scenario:** A failed preflight is a fail, not a skip
  ```gherkin
  @M5-TC-13 @venue:guarded @edge @expect:fail-preflight
  Given the published-release preflight cannot verify the manifest
  When the counted run starts
  Then ELECTRONUPDATER-2 reads "fail (preflight: published-release)" and DH-S-50 stays open
  ```

# Phase 5: Cloud Platform Model Credentials

Implementation-plan Phase 4, Stages 4.1-4.2 (impl.md DH-S-51, steps 51.1..51.3). Row
M5-TC-14 covers:

- C184 Bedrock under `dsh_bedrock`;
- C185 Vertex under `dsh_vertex`;
- C186 Azure Entra under `dsh_azure`.

The default build stays sign-in free. D-M5-3 leaves the real-cloud rows LLM-7/8/9 open.
Phase 15 records them as `open (credential policy)`.

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/m5-cloud-platform-credentials/docker-compose.yml`, added with this phase's
  first stage and modelled on M1's `tests/e2e/sqlite-store-leases-and-recovery/docker-compose.yml`.
  Services:
  - `dsh-home-init`: a one-shot container that creates and owns the `dsh-home` named volume;
  - `harness-m5-tests`: the pinned `golang:1.27` image, with the repository mounted
    read-only, a `go-cache` volume, `GOWORK=off` and `DSH_E2E_STORE_HOME=/dsh-home`. It runs this
    phase's Local test commands.

  Run it with `docker compose run --rm dsh-home-init`, then `docker compose run --rm harness-m5-tests`,
  then `docker compose down -v`. This is the env-var-set path only; the gate never
  uses docker.
- **Local**:
  - **Tagged tests.**
    `go -C src/harness test -race -count=1 -tags dsh_bedrock,dsh_vertex,dsh_azure ./internal/llm/provider/bedrock/... ./internal/llm/provider/vertex/... ./internal/llm/provider/azureentra/... ./internal/testkit/cloudcred/...`
  - **Untagged suite.** `go -C src/harness test -race -count=1 ./internal/llm/... ./internal/archtest/... ./test/e2e/harness-DSH-M5/...`
  - **Library check.** `$env:GOWORK='off'; go -C tools/harness-gate run . modcheck`.
- **CI runner**:
  - Compose path: GitHub-hosted `ubuntu-latest` (docker preinstalled), job
    `harness-compose` of the proposed `.github/workflows/e2e-m5-cloud-platform-credentials.yml`. It is
    non-gating, as M1's `e2e-sqlite-store-leases-and-recovery.yml` is.
  - GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
    `.github/workflows/ci.yml`.
  - The tagged build runs as its own step.
  - Proposed `.github/workflows/e2e-m5-cloud-platform-credentials.yml`.
- **Secrets**: none. No AWS, Google or Azure credential exists for M5 (D-M5-3).
  `testkit/cloudcred` mints fake STS, metadata-server and Entra tokens.
- **Pre-test bootstrap**: none.
- **Gate provisioning**:
  - **Selector.** `DSH_E2E_STORE_HOME` (existing; read by the M1 SQLite e2e tests) decides the path. Unset (Forge's gate, the lanes and the
    hosted `harness` job): every dependency below is provisioned in-process under
    `t.TempDir()`. There is no docker and no pre-provisioned service, and these
    scenarios are required, never skipped. Set (the compose job): the same tests put
    their homes and scratch trees on the `dsh-home` volume at `/dsh-home`. Nothing else changes.
  - **Cloud services.** `testkit/cloudcred` stands up, on loopback
    (`service:loopback-http`), the fake STS, the fake Google metadata server, the fake
    Entra token endpoint and the fake Bedrock, Vertex and Azure OpenAI endpoints.
  - **Credential variables.** The test points the provider credential chains at them
    through scrubbed process env-vars that it sets itself:
    - `AWS_CONTAINER_CREDENTIALS_FULL_URI`;
    - `GCE_METADATA_HOST`;
    - `AZURE_AUTHORITY_HOST`.
    No real cloud is ever contacted.
  - **Cross-process refresh.** The two-process case uses `testkit/launcher`
    (`service:dsh-process`) on one temp home.
  - Nothing is skipped.

### Scenarios

#### Feature: Cloud credentials (M5-TC-14)

- **Scenario:** A Bedrock request is SigV4-signed with chain credentials
  ```gherkin
  @M5-TC-14 @proof:service:loopback-http @venue:gate
  Given cloudcred serving STS and a fake Bedrock that verifies SigV4
  When a dsh_bedrock-tagged turn runs with credentials from the fake chain
  Then the fake accepts the signature and the stream yields the scripted reply
  ```
- **Scenario Outline:** A missing credential fails before any I/O
  ```gherkin
  @M5-TC-14 @proof:in-process @venue:gate @edge
  Given an empty credential chain for "<provider>" and a request trap
  When a "<provider>" turn starts
  Then it fails with llm/missing-credential and the trap recorded zero requests

  Examples:
    | provider    | tag        |
    | bedrock     | dsh_bedrock |
    | vertex      | dsh_vertex  |
    | azure-entra | dsh_azure   |
  ```
- **Scenario:** An Entra refresh happens once across processes
  ```gherkin
  @M5-TC-14 @proof:service:dsh-process @venue:gate @edge
  Given two dsh_azure processes sharing one temp home and cloudcred issuing an expiring Entra token
  When both refresh at once
  Then cloudcred saw exactly one token request and both processes use the same token
  ```
- **Scenario:** No sign-in component exists in any build
  ```gherkin
  @M5-TC-14 @proof:golden @venue:gate
  Given the composed component catalogue of every build-tag combination
  When it is rendered
  Then it equals testdata/catalogue.golden and contains no sign-in flow, callback route or account credential kind
  ```
- **Scenario:** Tagged builds compile and the default build excludes cloud SDKs
  ```gherkin
  @M5-TC-14 @M5-TC-57 @proof:service:go-toolchain @venue:gate
  Given HEAD
  When "go build -tags dsh_bedrock,dsh_vertex,dsh_azure ./cmd/dsh" and the untagged build run
  Then both succeed
  And "go list -deps" of the untagged build lists no AWS, Google Cloud or Azure path
  And each single-tag list holds only its own vendor, imported only from its llm/provider/* package
  ```
- **Scenario:** A library justification precedes its import
  ```gherkin
  @M5-TC-14 @proof:service:repo-files @venue:gate @edge
  Given the committed docs/harness/libs/ and go.mod
  When modcheck runs, and again on a fixture go.mod that adds a cloud module with no justification file
  Then the first passes and the second fails naming the module
  ```

# Phase 6: External Children, Client Tools, Connectors and Authored Plugins

Implementation-plan Phase 5, Stages 5.1-5.9 (impl.md DH-S-52, steps 52.1..52.13).

| Row | Deliverable | Component |
| --- | --- | --- |
| M5-TC-15 | ACP, dsh and Claude Code / Codex children (SUBAGENT-7, -8) | C187, C188 |
| M5-TC-16 | Client-declared tools in Go and Python (SDK-7) | C189 |
| M5-TC-17 | MCP account linking and connectors (CONNECT-4, -9) | C191, C192 |
| M5-TC-18 | Language servers (CONNECT-5) | C193 |
| M5-TC-19 | Model-authored plugin attach and the creator preset (EXT-7, BOOT-10, BUNDLE-10) | C194, C197, C198 |
| M5-TC-21 | Inspection inventory (EXT-8) | C195 |
| M5-TC-20 | Background workflow jobs (PTC-6) | C196 |
| M5-TC-22 | Connections page (UISET-7, closes H-16 and H-17) and run-node job (UIWORK-6, closes H-18); struck only after 52.14 is counted | C199, C200 |

The guarded batch 52.14 is Phase 7.

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/m5-children-tools-connectors-plugins/docker-compose.yml`, added with this phase's
  first stage and modelled on M1's `tests/e2e/sqlite-store-leases-and-recovery/docker-compose.yml`.
  Services:
  - `dsh-home-init`: a one-shot container that creates and owns the `dsh-home` named volume;
  - `harness-m5-tests`: the pinned `golang:1.27` image, with the repository mounted
    read-only, a `go-cache` volume, `GOWORK=off` and `DSH_E2E_STORE_HOME=/dsh-home`. It runs this
    phase's Local test commands.

  Run it with `docker compose run --rm dsh-home-init`, then `docker compose run --rm harness-m5-tests`,
  then `docker compose down -v`. This is the env-var-set path only; the gate never
  uses docker.
- **Local**:
  - `go -C src/harness test -race -count=1 ./internal/delegate/... ./internal/wire/sdkserver/clienttools/... ./internal/connect/mcp/oauth/... ./internal/connect/connector/... ./internal/connect/lsp/... ./internal/boot/plugins/tool/... ./internal/boot/agentpreset/... ./internal/host/inspect/... ./internal/ui/connectionspage/... ./internal/ui/work/run/... ./test/e2e/harness-DSH-M5/...`.
  - The Python half: `go -C src/sdk test -count=1 ./python/...`.
    - The `pysuite` driver runs `python -m unittest` over `src/sdk/python/tests`.
    - It uses `DSH_PYTHON` when that is set, and otherwise the lane's CPython 3.10+ with
      pip.
  - Browser-lane halves: `go -C src/harness test ./internal/testkit/web/... -run TestLane`
    with `DSH_BROWSER` set.
- **CI runner**:
  - Compose path: GitHub-hosted `ubuntu-latest` (docker preinstalled), job
    `harness-compose` of the proposed `.github/workflows/e2e-m5-children-tools-connectors-plugins.yml`. It is
    non-gating, as M1's `e2e-sqlite-store-leases-and-recovery.yml` is.
  - GitHub-hosted `ubuntu-latest` and `windows-latest`: job `harness` of
    `.github/workflows/ci.yml`, plus proposed
    `.github/workflows/e2e-m5-children-tools-connectors-plugins.yml`.
  - Chrome rows run on `.github/workflows/harness-browser-lane.yml`.
- **Secrets**: none.
  - The OAuth issuer is a loopback fake, and its client id and secret are generated per
    test.
  - Tokens are held by the in-process secret-store backend.
  - Children are Go test binaries, never a signed-in vendor tool.
- **Pre-test bootstrap**: none.
- **Gate provisioning**:
  - **Selector.** `DSH_E2E_STORE_HOME` (existing; read by the M1 SQLite e2e tests) decides the path. Unset (Forge's gate, the lanes and the
    hosted `harness` job): every dependency below is provisioned in-process under
    `t.TempDir()`. There is no docker and no pre-provisioned service, and these
    scenarios are required, never skipped. Set (the compose job): the same tests put
    their homes and scratch trees on the `dsh-home` volume at `/dsh-home`. Nothing else changes.
  - **Child processes.** `service:stub-children` is built into `t.TempDir()` by the test
    and wired in through the child-command setting, never `PATH`. It comprises:
    - `testkit/stubacp`;
    - the Codex stand-in;
    - `claudestandin`;
    - `testkit/stublsp`.
    `testkit/procwait` asserts process-tree exit.
  - **OAuth.** `testkit/stubmcp` OAuth mode and the fake issuer run on loopback.
    `DSH_HOSTED_OAUTH_MCP_URL` is unset and never read on the gate.
  - **dsh children and restarts.** `testkit/dshbin` + `testkit/launcher`.
  - **Python.** CPython (`service:python-runtime`) comes from the hosted image, with the
    fake peer in-process.
    - A missing interpreter is `fail (preflight: python-runtime)`, never a skip.
    - The Go-side contract and the generated-module golden do not need Python.
  - **Chrome.** Chrome rows use `browser.Require`, which fails when Chrome is absent.
  - Nothing is skipped.

### Scenarios

#### Feature: External process children (M5-TC-15)

- **Scenario:** A cancelled ACP child leaves no process
  ```gherkin
  @M5-TC-15 @proof:service:stub-children @venue:gate @edge
  Given stubacp in hang-on-cancel mode delegated a task
  When the parent turn is cancelled
  Then the stop ladder ends the child and procwait reports its process tree gone within the ladder timeout
  ```
- **Scenario:** An ACP approval is forwarded through Ask
  ```gherkin
  @M5-TC-15 @proof:service:stub-children @venue:gate
  Given stubacp requesting a file-write approval
  When the child runs
  Then the root session receives one Ask carrying the child's id and the answer reaches the child
  ```
- **Scenario:** A dsh child resumes on the same home
  ```gherkin
  @M5-TC-15 @proof:service:dsh-process @venue:gate @edge
  Given testkit/dshbin as the sdkchild binary and a temp home
  When a child session is started, killed with launcher and resumed
  Then the resumed child continues the same session id with depth and creator preserved
  ```
- **Scenario:** Codex usage is settled into the parent and its approval reaches the person
  ```gherkin
  @M5-TC-15 @proof:service:stub-children @venue:gate
  Given the Codex stand-in emitting usage 120 in, 40 out and asking to run a command
  When the person denies in Ask and the delegated task finishes
  Then the stand-in receives the denial and records no command run
  And subagent/settled carries 120 and 40 and the parent's token total rises by 160
  ```
- **Scenario:** A Claude Code child cancel cleans up
  ```gherkin
  @M5-TC-15 @proof:service:stub-children @venue:gate @edge
  Given claudestandin sleeping mid-answer
  When the parent cancels
  Then no process of the stand-in survives (procwait) and the outcome is cancelled
  ```

#### Feature: Client-declared tools (M5-TC-16)

- **Scenario:** A client tool goes through the pipeline
  ```gherkin
  @M5-TC-16 @proof:in-process @venue:gate
  Given an SDK client declaring lookup(id) and a policy that requires approval
  When the model calls lookup
  Then an approval is requested before the client receives the call
  ```
- **Scenario:** A disconnect settles outcome-unknown
  ```gherkin
  @M5-TC-16 @proof:in-process @venue:gate @edge
  Given an in-flight client tool call
  When the client transport closes
  Then the call settles tools/outcome-unknown and the turn continues
  ```
- **Scenario:** The Python dispatcher meets DH-T-PYSDK-14
  ```gherkin
  @M5-TC-16 @proof:service:python-runtime @venue:gate
  Given CPython and the fake peer
  When the DH-T-PYSDK-14 unittest runs
  Then declared tools appear in the handshake and arguments are decoded on a worker thread
  And return and exception replies are encoded and cancellation sets the event
  And a duplicate tool name is rejected
  ```
- **Scenario:** The generated Python module is unchanged
  ```gherkin
  @M5-TC-16 @proof:golden @venue:gate
  Given the protocol schema at HEAD
  When the Python generator runs into t.TempDir()
  Then the module equals the committed copy byte for byte
  ```

#### Feature: MCP account linking and connectors (M5-TC-17)

- **Scenario:** PKCE link, refresh and revoke
  ```gherkin
  @M5-TC-17 @proof:service:loopback-http @venue:gate
  Given stubmcp in OAuth mode and the fake issuer
  When an account is linked, its token expires on the fake clock and it is then unlinked
  Then the server is reachable after link and exactly one refresh request is made
  And unlink sends one revoke and removes the secret
  ```
- **Scenario:** The token is never in a log or a page
  ```gherkin
  @M5-TC-17 @proof:service:loopback-http @venue:gate @edge
  Given a linked account with token "tok-XYZ"
  When the session log and the connections page render are searched
  Then neither contains "tok-XYZ"
  ```
- **Scenario:** A skill set is loaded only from a local directory
  ```gherkin
  @M5-TC-17 @proof:service:tempfs @venue:gate @edge
  Given a skill-set connector pointed once at an https URL and once at a temp dir archive
  When each is turned on
  Then the URL is refused with connector/remote-skillset and the local archive is checked and loaded
  ```

#### Feature: Language servers (M5-TC-18)

- **Scenario:** A crashed server is restarted once
  ```gherkin
  @M5-TC-18 @proof:service:stub-children @venue:gate @edge
  Given stublsp that crashes on the second request
  When two definition calls run
  Then the second returns after exactly one restart and the open-document table is replayed
  ```
- **Scenario:** An idle server exits
  ```gherkin
  @M5-TC-18 @proof:service:stub-children @venue:gate
  Given stublsp and an idle timeout of 1 minute on the fake clock
  When no request arrives for 2 minutes
  Then the server process is gone (procwait)
  ```
- **Scenario:** Non-BMP positions are converted to UTF-16
  ```gherkin
  @M5-TC-18 @proof:service:tempfs @venue:gate @edge
  Given a temp workspace line with an emoji before the symbol
  When definition is requested at the symbol's character column
  Then the UTF-16 offset sent to stublsp is correct and the returned location maps back to the same column
  ```

#### Feature: Model-authored plugin attach and the creator preset (M5-TC-19)

- **Scenario:** Attach leaves the profile unchanged
  ```gherkin
  @M5-TC-19 @proof:golden @venue:gate
  Given a temp home with a profile file and a model-written plugin in a scratch dir
  When the owner consents and plugin_manager attach runs
  Then the plugin runs in that session only and the profile file bytes equal the before-golden
  ```
- **Scenario:** A headless host refuses attach
  ```gherkin
  @M5-TC-19 @proof:service:stub-plugin @venue:gate @edge
  Given a headless host
  When plugin_manager attach is called
  Then it fails with plugin/consent-unavailable and no copy is made
  ```
- **Scenario:** Resume does not restore an attached plugin
  ```gherkin
  @M5-TC-19 @proof:service:dsh-process @venue:gate @edge
  Given a session with an attached plugin
  When the host restarts and the session resumes
  Then detached{not-restored} is appended and the plugin is not running
  ```
- **Scenario:** The creator preset composes to its golden
  ```gherkin
  @M5-TC-19 @proof:golden @venue:gate
  Given creator.yml
  When it is composed
  Then the entry list equals testdata/creator.golden: standard + boot.plugins.tool + harness-docs
  ```

#### Feature: Inspection inventory (M5-TC-21)

- **Scenario:** The inventory of a fixed composition is stable and read-only
  ```gherkin
  @M5-TC-21 @proof:golden @venue:gate
  Given a fixed test composition with two plugins
  When the inventory is rendered and the catalogue test enumerates the inspection tool's operations
  Then the inventory equals testdata/inventory.golden
  And no operation is a write and none reaches config.Service.Apply
  ```

#### Feature: Background workflow jobs (M5-TC-20)

- **Scenario:** Only workflow declares the job form
  ```gherkin
  @M5-TC-20 @proof:in-process @venue:gate
  Given the composed tool catalogue
  When the catalogue test lists tools declaring the job form
  Then the list is exactly [workflow]
  ```
- **Scenario:** A stopped job's token is refused
  ```gherkin
  @M5-TC-20 @proof:service:sqlite-embedded @venue:gate @edge
  Given a background workflow job holding token T
  When the job is stopped and a tool call presents T
  Then the call is refused with token/expired and the job outcome is killed
  ```
- **Scenario:** A host kill settles the job
  ```gherkin
  @M5-TC-20 @proof:service:dsh-process @venue:gate @edge
  Given a running background job
  When the host is killed and restarted
  Then the job is recorded failed and its token is refused
  ```

#### Feature: Connections page and run node (M5-TC-22)

- **Scenario:** The connections page renders reasons
  ```gherkin
  @M5-TC-22 @proof:golden @venue:gate
  Given one linked and one unlinked OAuth MCP server and a web provider without a credential
  When the page is server-rendered
  Then it equals testdata/connections.golden, including the reason "no credential"
  ```
- **Scenario:** The run node shows the job
  ```gherkin
  @M5-TC-22 @proof:golden @venue:gate
  Given a recorded session with a background workflow
  When the run node is rendered
  Then it equals testdata/run_node_job.golden with the job id and member links
  ```
- **Scenario:** The pages work in Chrome
  ```gherkin
  @M5-TC-22 @proof:service:chromium @venue:browser-lane
  Given the browser lane with DSH_BROWSER
  When the owner links and unlinks a stub OAuth server and opens a background run
  Then the phases update without reload and the job id is shown
  ```

# Phase 7: Guarded Batch 52.14 -- Plugins and Connectors in a Real Browser

Implementation-plan Stage 5.10 is the rehearsal; Stage 11.1 is the counted run (impl.md
DH-S-52 step 52.14, row M5-TC-23). The rows are:

- DH-E-BOOT-5;
- DH-E-EXT-3;
- DH-E-CONNECT-3;
- DH-E-UISET-5.

impl.md says "a real model API key supplied at run time". Under D-M5-3 the model is
reached through the signed-in Claude Code route (`service:model-route-claude-code`),
with no API key. The evidence row records the credential as `signed-in-route`.

### Setup
- **Type**: lab-bare-metal
- **Local**:
  - **Machine.** The owner-approved lane machine: Windows 11 with WSL 2, Chrome for
    Testing as `DSH_BROWSER`, and Claude Code signed in for the lab user.
  - **Command.** Follow "Lab run procedure" steps 1-4 with `<n>` = 52, recording into
    `docs/stories/harness-DSH-M5/evidence/DH-S-52.md`. Once Stage 5.10 registers the
    batch, the proposed `harness-gate guarded --story harness:DSH-M5 --batch 52.14 --lane wsl`
    replaces steps 3-4.
- **CI runner**:
  - **ADO.** Agent pool `forge-lab-hw`.
  - **GitHub self-hosted labels.**
    `[self-hosted, forge-lab-hw, linux, wsl, dsh-m5-guarded, dsh-signed-in-claude, dsh-chrome-cft]`.
  - **Dispatch (proposed).** A `dh-s-52` job in `.github/workflows/harness-scenarios.yml`
    with these labels. It does not exist today (see "Lab run procedure").
- **Secrets**:
  - **Azure Key Vault.** `kv-forge-dsh-m5`, entry `dsh-m5-lab-runner-token`, through
    ADO variable group `forge-dsh-m5-lab`.
  - **GitHub environment.** `dsh-m5-guarded` (required reviewer: the owner), secret
    `DSH_LAB_RUNNER_TOKEN`.
  - **Hosted OAuth MCP test account.** Its password is held by the owner and typed into
    the provider's own consent page in the browser, never stored by dsh or the runner.
    The service is named only by `DSH_HOSTED_OAUTH_MCP_URL`.
  - **Model route.** The Claude Code sign-in is machine state, not a secret.
- **Pre-test bootstrap**:
  1. `GOWORK=off go -C tools/harness-gate run . entry --story harness:DSH-M5 --stage DH-S-52`.
     A refusal means this is a rehearsal (Stage 5.10).
  2. `export DSH_REQUIRE_SCENARIOS="$(GOWORK=off go -C tools/harness-gate run . require --root ../.. --stage DH-S-52)"`.
     The value holds the four ids; `require` only prints them.
  3. Build `$DSH_BIN` and record its checksum.
  4. Run the preflights:
     - `chromium`: launch and load `about:blank`;
     - `model-route-claude-code`: a one-token prompt;
     - `hosted-oauth-mcp`: the discovery document loads;
     - `tempfs`.
- **Gate provisioning**: not applicable (lab).
  - A failed preflight writes `fail (preflight: <service>)`.
  - If no hosted OAuth service is obtainable, CONNECT-3 and UISET-5 are `dropped`, with
    the preflight record attached.
  - Gate counterparts: Phase 6 (M5-TC-17, -19, -22).

### Scenarios

#### Feature: An agent attaches its own plugin (DH-E-BOOT-5, DH-E-EXT-3)

- **Scenario:** Attach after browser consent leaves the profile byte-identical
  ```gherkin
  @DH-E-BOOT-5 @M5-TC-23 @proof:service:model-route-claude-code @venue:guarded @run:counted @cred:signed-in-route
  Given the built binary on profile web, an empty temp home, a real sandbox backend and the owner in Chrome
  And a one-tool plugin directory inside the session workspace, as the model would have written it
  When the model calls plugin_manager attach for that directory and the owner answers the consent in the browser
  Then the consent shows the inspection report and the attach succeeds
  And the profile layer is byte-identical before and after
  When the model calls the plugin's tool, and a second session lists its tools
  Then the tool answers in the first session and does not exist in the second
  When the first session ends
  Then the attachment is gone, no plugin process remains and the profile layer is still unchanged
  ```
- **Scenario:** A later edit does not run, resume drops the plugin and headless refuses
  ```gherkin
  @DH-E-EXT-3 @M5-TC-23 @proof:service:model-route-claude-code @venue:guarded @run:counted @edge
  Given a recorded model turn that writes a small plugin directory and asks to attach it
  When the turn runs and the owner consents in the browser
  Then the consent shows digest, command, capabilities and backend and the log holds plugin-host/attached
  When the model overwrites the plugin's program and calls the tool again
  Then the answer still comes from the approved bytes and the descriptor shows SourceChanged
  When the session ends and is resumed
  Then the plugin is gone and the log holds detached{not-restored}
  When the same recording runs in the headless profile
  Then the attach is refused as plugin/consent-unavailable and nothing was copied or started
  ```
- **Scenario:** Cleanup proves the approved copy was dropped
  ```gherkin
  @DH-E-EXT-3 @M5-TC-23 @venue:guarded @edge
  Given a finished EXT-3 run
  When cleanup runs
  Then <home>/plugins/attached is empty before removal, or it is kept and the row fails
  And the plugin dir listing after equals the listing before
  ```

#### Feature: A hosted OAuth service is linked, used and unlinked (DH-E-CONNECT-3, DH-E-UISET-5)

- **Scenario:** Link through the browser, survive a restart, sign out
  ```gherkin
  @DH-E-CONNECT-3 @M5-TC-23 @proof:service:hosted-oauth-mcp @venue:guarded @run:counted
  Given a test account at the hosted OAuth MCP service named by DSH_HOSTED_OAUTH_MCP_URL, the web host on loopback and Chrome
  When the account view is opened
  Then the server waits for authorisation, offers no tools, and no browser address exists until Connect
  When Connect is chosen, approved in the browser and the model lists something from the service
  Then tools appear and the answer lists service data
  When the host restarts and the model asks again
  Then the saved grant is used with no prompt
  When the owner signs out
  Then the grant record is gone, the view reports whether revocation was accepted and a call fails as authorisation required
  And no token appears in the session log, the host log or the settings page
  ```
- **Scenario:** The connections section links through the system browser
  ```gherkin
  @DH-E-UISET-5 @M5-TC-23 @proof:service:hosted-oauth-mcp @venue:guarded @run:counted
  Given the same hosted OAuth MCP server and a host on loopback
  When the connections section is opened
  Then no request left the machine
  When the MCP account is connected in the opened tab, a web provider with no credential is chosen and the account signs out
  Then the server's tools appeared, the menu shows "no credential" and the account record is gone
  ```
- **Scenario:** The service is unobtainable
  ```gherkin
  @DH-E-CONNECT-3 @DH-E-UISET-5 @M5-TC-23 @venue:guarded @edge @expect:dropped
  Given the hosted-oauth-mcp preflight cannot load the discovery document and the owner confirms no test account is obtainable
  When the record is written
  Then both rows read dropped with the preflight record attached
  And the dropped rows do not hold DH-S-52: the batch is complete when BOOT-5 and EXT-3 are passed
  And MCP account linking and the connections-page sign-in stay disabled in the enabling table, and H-16 and H-17 are not struck
  ```
- **Scenario:** Cleanup revokes the grant at the service
  ```gherkin
  @DH-E-CONNECT-3 @DH-E-UISET-5 @M5-TC-23 @venue:guarded @edge
  Given a finished run
  When cleanup runs
  Then the application's authorisation is removed at the service and the home is deleted
  ```

# Phase 8: Browser Use, Computer Use and Voice

Implementation-plan Phase 6, Stages 6.1-6.5 (impl.md DH-S-53).

| Row | Deliverables |
| --- | --- |
| M5-TC-24 | Browser seam and per-origin grants, the CDP provider `x/browsercdp`, the browser MCP swap `x/browsermcp` |
| M5-TC-25 | The Cua computer-use adapter `x/computermcp` |
| M5-TC-26 | Speech transcription `x/speech` and dictation `x/voiceinput` |

DH-S-53 has no guarded batch. Its real-environment rows (MEDIA-4/5, XCUA-1..4) run in
Phase 15 (58.9-58.11).

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/m5-browser-computer-voice/docker-compose.yml`, added with this phase's
  first stage and modelled on M1's `tests/e2e/sqlite-store-leases-and-recovery/docker-compose.yml`.
  Services:
  - `dsh-home-init`: a one-shot container that creates and owns the `dsh-home` named volume;
  - `harness-m5-tests`: the pinned `golang:1.27` image, with the repository mounted
    read-only, a `go-cache` volume, `GOWORK=off` and `DSH_E2E_STORE_HOME=/dsh-home`. It runs this
    phase's Local test commands.

  Run it with `docker compose run --rm dsh-home-init`, then `docker compose run --rm harness-m5-tests`,
  then `docker compose down -v`. This is the env-var-set path only; the gate never
  uses docker.
- **Local**:
  - `go -C src/harness test -race -count=1 ./internal/media/browser/... ./internal/media/computer/... ./internal/x/browsermcp/... ./internal/x/computermcp/... ./internal/x/speech/... ./internal/x/voiceinput/... ./test/e2e/harness-DSH-M5/...`.
  - CDP and dictation halves:
    `go -C src/harness test ./internal/x/browsercdp/... ./internal/testkit/web/... -run 'TestLane|TestConformance'`,
    with `DSH_BROWSER` set.
- **CI runner**:
  - Compose path: GitHub-hosted `ubuntu-latest` (docker preinstalled), job
    `harness-compose` of the proposed `.github/workflows/e2e-m5-browser-computer-voice.yml`. It is
    non-gating, as M1's `e2e-sqlite-store-leases-and-recovery.yml` is.
  - GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
    `.github/workflows/ci.yml`.
  - The CDP conformance, host-kill sweep, downloads and dictation rows run on
    `.github/workflows/harness-browser-lane.yml` (`lane-windows` is required for the
    Windows conformance row).
  - Proposed `.github/workflows/e2e-m5-browser-computer-voice.yml`.
- **Secrets**: none. The remote speech provider is a loopback fake. No Cua, speech or
  browser-vendor account is used.
- **Pre-test bootstrap**: none.
- **Gate provisioning**:
  - **Selector.** `DSH_E2E_STORE_HOME` (existing; read by the M1 SQLite e2e tests) decides the path. Unset (Forge's gate, the lanes and the
    hosted `harness` job): every dependency below is provisioned in-process under
    `t.TempDir()`. There is no docker and no pre-provisioned service, and these
    scenarios are required, never skipped. Set (the compose job): the same tests put
    their homes and scratch trees on the `dsh-home` volume at `/dsh-home`. Nothing else changes.
  - **Fakes started by the test:**
    - the fake browser provider (in-process);
    - `testkit/stubmcp` with the browser and computer recipes (`service:stub-mcp`);
    - `testkit/speechstub` built into `t.TempDir()` (`service:stub-children`);
    - the fake remote speech endpoint (`service:loopback-http`).
  - **Env-vars.** `DSH_CUA_DRIVER` and `DSH_SPEECH_COMMAND` are unset and never read on
    the gate.
  - **Chrome.**
    - Browser-lane rows take Chrome from `DSH_BROWSER`, which the lane exports from the
      hosted image.
    - Dictation uses Chrome's fake media device flag.
    - `browser.Require` fails, never skips.
  - **Host kill.** `testkit/dshbin` + `testkit/launcher`.

### Scenarios

#### Feature: Browser use (M5-TC-24)

- **Scenario:** A website grant is required per origin
  ```gherkin
  @M5-TC-24 @proof:in-process @venue:gate
  Given the fake browser provider and a session without grants
  When the model navigates to https://a.example
  Then an approval is requested
  And after the grant, a second navigation to a.example is not re-asked but https://b.example is
  ```
- **Scenario:** The fake provider and the stub browser MCP pass conformance
  ```gherkin
  @M5-TC-24 @proof:service:stub-mcp @venue:gate
  Given the fake browser provider, and stubmcp with the browser recipe in the swap slot
  When the conformance suite runs against each
  Then every case passes
  ```
- **Scenario:** The guard proxy blocks an ungranted origin
  ```gherkin
  @M5-TC-24 @proof:service:stub-mcp @venue:gate @edge
  Given the swap provider and no grant for b.example
  When the server is asked to open b.example
  Then the proxy refuses before the server receives the call
  ```
- **Scenario:** Real Chrome passes conformance with no debugging port
  ```gherkin
  @M5-TC-24 @proof:service:chromium @venue:browser-lane @platform:windows-latest
  Given the windows-latest browser lane with hosted-image Chrome
  When the conformance suite runs against x/browsercdp
  Then every case passes and no TCP debugging port is listening
  ```
- **Scenario:** A host kill leaves no Chrome, and downloads are denied
  ```gherkin
  @M5-TC-24 @proof:service:chromium @venue:browser-lane @edge
  Given a session with a CDP browser started on a t.TempDir() profile
  When the model clicks a link that triggers a download
  Then the download is refused and no file appears in the profile
  When the host is killed and the sweep runs on restart
  Then no Chrome process from that profile remains (procwait)
  ```

#### Feature: Computer use (M5-TC-25)

- **Scenario:** No provider says what is missing
  ```gherkin
  @M5-TC-25 @proof:in-process @venue:gate @edge
  Given the computer seam with no provider registered
  When a computer tool is called
  Then it fails with a message naming the missing provider and the x.computermcp entry
  ```
- **Scenario:** A missing recipe tool is named
  ```gherkin
  @M5-TC-25 @proof:service:stub-mcp @venue:gate @edge
  Given stubmcp with the computer recipe minus screenshot
  When the provider starts
  Then its status is unavailable with a message naming screenshot
  ```
- **Scenario:** The window grant is enforced
  ```gherkin
  @M5-TC-25 @proof:service:stub-mcp @venue:gate
  Given the full computer recipe and a grant for app "Notes" only
  When the model clicks in app "Terminal"
  Then the call is refused and an approval is offered
  ```

#### Feature: Speech and dictation (M5-TC-26)

- **Scenario:** The command recogniser transcribes and keeps nothing
  ```gherkin
  @M5-TC-26 @proof:service:stub-children @venue:gate
  Given speechstub as the command provider and a temp home
  When one recording is transcribed
  Then the text is returned and the home holds no audio or transcript file afterwards
  ```
- **Scenario:** The remote provider is a sender
  ```gherkin
  @M5-TC-26 @proof:service:loopback-http @venue:gate @edge
  Given the remote provider selected and sender kind speech-audio off
  When transcription is requested
  Then it fails with sharing/not-permitted and the fake endpoint recorded zero requests
  ```
- **Scenario:** A stale draft revision is not overwritten
  ```gherkin
  @M5-TC-26 @proof:in-process @venue:gate @edge
  Given a draft at revision 5
  When a transcript tagged revision 4 arrives
  Then the draft is unchanged and nothing is sent
  ```
- **Scenario:** Dictation in Chrome
  ```gherkin
  @M5-TC-26 @proof:service:chromium @venue:browser-lane
  Given Chrome with the fake media device
  When the user dictates and stops
  Then the text appears at the caret and the send button was not triggered
  ```

# Phase 9: Worktrees and Code Host Status

Implementation-plan Phase 7, Stages 7.1-7.4 (impl.md DH-S-54).

| Row | Deliverables |
| --- | --- |
| M5-TC-27 | Worktree enter/exit and owned cleanup `x/worktree`; isolated worktree child |
| M5-TC-28 | Forge registry providers and bindings `x/forge` |
| M5-TC-29 | Forge status panel `x/forge/ui` |

The guarded batch 54.7 is Phase 10.

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/m5-worktrees-forge-status/docker-compose.yml`, added with this phase's
  first stage and modelled on M1's `tests/e2e/sqlite-store-leases-and-recovery/docker-compose.yml`.
  Services:
  - `dsh-home-init`: a one-shot container that creates and owns the `dsh-home` named volume;
  - `harness-m5-tests`: the pinned `golang:1.27` image, with the repository mounted
    read-only, a `go-cache` volume, `GOWORK=off` and `DSH_E2E_STORE_HOME=/dsh-home`. It runs this
    phase's Local test commands.

  Run it with `docker compose run --rm dsh-home-init`, then `docker compose run --rm harness-m5-tests`,
  then `docker compose down -v`. This is the env-var-set path only; the gate never
  uses docker.
- **Local**:
  - `go -C src/harness test -race -count=1 ./internal/x/worktree/... ./internal/delegate/subagent/... ./internal/x/forge/... ./test/e2e/harness-DSH-M5/...`.
  - Panel browser half: `go -C src/harness test ./internal/testkit/web/... -run TestLane`
    with `DSH_BROWSER`.
- **CI runner**:
  - Compose path: GitHub-hosted `ubuntu-latest` (docker preinstalled), job
    `harness-compose` of the proposed `.github/workflows/e2e-m5-worktrees-forge-status.yml`. It is
    non-gating, as M1's `e2e-sqlite-store-leases-and-recovery.yml` is.
  - GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
    `.github/workflows/ci.yml`; the Git on both hosted images is used.
  - Browser rows run on `.github/workflows/harness-browser-lane.yml`.
  - Proposed `.github/workflows/e2e-m5-worktrees-forge-status.yml`.
- **Secrets**: none. `gh` and `glab` are never real on the gate. No code-host token is
  read.
- **Pre-test bootstrap**: none.
- **Gate provisioning**:
  - **Selector.** `DSH_E2E_STORE_HOME` (existing; read by the M1 SQLite e2e tests) decides the path. Unset (Forge's gate, the lanes and the
    hosted `harness` job): every dependency below is provisioned in-process under
    `t.TempDir()`. There is no docker and no pre-provisioned service, and these
    scenarios are required, never skipped. Set (the compose job): the same tests put
    their homes and scratch trees on the `dsh-home` volume at `/dsh-home`. Nothing else changes.
  - **Git.** Scratch repositories are created by `git init` in `t.TempDir()` with the
    lane Git (`service:git`). A missing Git is `fail (preflight: git)`.
  - **Code-host CLIs.** `testkit/stubforge` builds stub `gh` and `glab` into a temp
    `PATH` prefix (`service:stubforge`), answering from committed JSON.
  - **Env-vars.** `DSH_GITHUB_TEST_REPO` and `DSH_GITLAB_TEST_REPO` are unset and never
    read.
  - **Kill-mid-create.** Uses `testkit/dshbin` + `testkit/launcher`. Polling uses
    `testkit/clock`.
  - Nothing is skipped.

### Scenarios

#### Feature: Worktrees (M5-TC-27)

- **Scenario:** Enter and exit restore the tree
  ```gherkin
  @M5-TC-27 @proof:service:git @venue:gate
  Given a scratch repository created by git init in t.TempDir()
  When a session enters a worktree, commits and exits
  Then git worktree list shows the worktree while entered
  And the original checkout's HEAD and status are unchanged afterwards
  ```
- **Scenario:** A dirty worktree is not removed
  ```gherkin
  @M5-TC-27 @proof:service:git @venue:gate @edge
  Given an owned worktree with an uncommitted file
  When the session is deleted
  Then the worktree and its file remain and Pending names it dirty
  ```
- **Scenario:** A kill mid-create is repairable from the journal
  ```gherkin
  @M5-TC-27 @proof:service:dsh-process @venue:gate @edge
  Given dshbin killed by launcher between branch creation and checkout
  When the host restarts
  Then the journal entry is reported uncertain and nothing is deleted
  And Restore completes it or removes only the owned branch
  ```
- **Scenario:** An isolated child works on its own branch
  ```gherkin
  @M5-TC-27 @proof:service:git @venue:gate
  Given a scratch repo and a delegation target with isolation: worktree
  When the child edits a file and settles
  Then subagent/settled names a new branch and path
  And the edit is only on that branch and the parent's checkout is unchanged
  ```
- **Scenario:** A cancelled isolated child leaves the user's tree untouched
  ```gherkin
  @M5-TC-27 @proof:service:git @venue:gate @edge
  Given an isolated child mid-edit
  When the parent cancels
  Then the user's working tree status equals the before snapshot and the child's worktree is released
  ```
- **Scenario:** Isolation is unavailable outside Git
  ```gherkin
  @M5-TC-27 @proof:service:tempfs @venue:gate @edge
  Given a workspace that is not a Git repository
  When a target with isolation: worktree is delegated
  Then it fails with subagent/isolation-unavailable before any child starts
  ```

#### Feature: Code host status (M5-TC-28)

- **Scenario:** Status is read through the user's CLI only
  ```gherkin
  @M5-TC-28 @proof:service:stubforge @venue:gate
  Given stubforge gh returning one open pull request with checks passing
  When Refresh runs
  Then Latest returns that status
  And the harness read no token from the environment
  ```
- **Scenario:** Write verbs are never invoked
  ```gherkin
  @M5-TC-28 @proof:service:stubforge @venue:gate @edge
  Given stubforge configured to fail the test on any write verb (pr create, mr merge, api -X POST)
  When a full Refresh cycle runs for GitHub and GitLab bindings
  Then stubforge recorded read verbs only
  ```
- **Scenario:** The output cap is enforced
  ```gherkin
  @M5-TC-28 @proof:service:stubforge @venue:gate @edge
  Given stubforge glab emitting 9 MiB
  When Refresh runs
  Then it fails with forge/output-too-large and the child is gone (procwait)
  ```
- **Scenario:** Bindings survive resume and fork
  ```gherkin
  @M5-TC-28 @proof:service:sqlite-embedded @venue:gate
  Given a session bound to one change request
  When it is resumed and then forked
  Then both read the binding from forge.bindings with the same evidence call id
  ```
- **Scenario:** Polling stops when no page is open
  ```gherkin
  @M5-TC-28 @proof:in-process @venue:gate @edge
  Given a bound session and the fake clock
  When no panel subscriber exists for five fake minutes, then one subscribes
  Then stubforge recorded zero refreshes during the idle span and one on subscribe
  ```

#### Feature: Forge status panel (M5-TC-29)

- **Scenario:** The panel renders to its golden
  ```gherkin
  @M5-TC-29 @proof:golden @venue:gate
  Given a recorded session with one binding and one worktree
  When the panel is server-rendered
  Then it equals testdata/forge_panel.golden
  ```
- **Scenario:** No code-host write route exists
  ```gherkin
  @M5-TC-29 @proof:in-process @venue:gate @edge
  Given the composed router with x.forge on
  When the route census runs
  Then no route in x/forge/ui invokes a provider write and none uses POST except the worktree controls
  ```
- **Scenario:** The panel works in Chrome
  ```gherkin
  @M5-TC-29 @proof:service:chromium @venue:browser-lane
  Given the browser lane with stubforge and a bound session
  When the owner opens the panel and stubforge flips the check to passing
  Then the card updates without reload
  ```

# Phase 10: Guarded Batch 54.7 -- Worktrees and Code Hosts for Real

Implementation-plan Stage 7.5 is the rehearsal; Stage 11.1 is the counted run (impl.md
DH-S-54 step 54.7, row M5-TC-30). The rows are:

- DH-E-XFORGE-1, -2, -4 (real Git, real sandbox, real browser);
- DH-E-XFORGE-3 (github.com and gitlab.com scratch repositories through the signed-in
  `gh` and `glab`);
- DH-E-SUBAGENT-7 (isolated local and external Codex children).

**Platforms.** impl.md lists Linux, macOS and Windows for XFORGE-1/2. M5 runs `linux-wsl`
and `windows-host`. The macOS third reads `not run (macos-return-stage)`.

**Model route.** Where impl.md says "real model API key", D-M5-3 substitutes the
signed-in Claude Code route.

### Setup
- **Type**: lab-bare-metal
- **Local**:
  - **Machine.** The owner-approved lane machine: Windows 11 + WSL 2, with Git and the
    real sandbox (`bwrap` on WSL, the Windows backend natively), Chrome for Testing as
    `DSH_BROWSER`, Claude Code and Codex signed in, and `gh` and `glab` signed in to
    test accounts.
  - **Command.** Follow "Lab run procedure" steps 1-4 with `<n>` = 54 on WSL, recording
    into `docs/stories/harness-DSH-M5/evidence/DH-S-54.md`. Repeat step 3 from native
    Windows (PowerShell form of step 2) for the Windows halves. Once Stage 7.5 registers
    the batch, the proposed `harness-gate guarded --story harness:DSH-M5 --batch 54.7 --lane <wsl|win>`
    replaces steps 3-4.
- **CI runner**:
  - **ADO.** Agent pool `forge-lab-hw`.
  - **GitHub self-hosted labels:**
    - `[self-hosted, forge-lab-hw, linux, wsl, dsh-m5-guarded, dsh-signed-in-claude, dsh-chrome-cft, gh-glab, codex, recording-proxy]`;
    - `[self-hosted, forge-lab-hw, windows, dsh-m5-guarded, dsh-signed-in-claude, dsh-chrome-cft]`.
  - **Dispatch (proposed).** A `dh-s-54` job in `.github/workflows/harness-scenarios.yml`
    with these labels. It does not exist today (see "Lab run procedure").
- **Secrets**:
  - **Azure Key Vault.** `kv-forge-dsh-m5`, entry `dsh-m5-lab-runner-token`, through
    ADO variable group `forge-dsh-m5-lab`.
  - **GitHub environment.** `dsh-m5-guarded` (required reviewer: the owner), secret
    `DSH_LAB_RUNNER_TOKEN`.
  - **Code-host sign-in.** `gh` and `glab` are signed in on the machine under the test
    accounts, and dsh never reads their tokens (DH-D-XFORGE-3). Scratch repositories
    are named only by `DSH_GITHUB_TEST_REPO` and `DSH_GITLAB_TEST_REPO`.
- **Pre-test bootstrap**:
  1. `GOWORK=off go -C tools/harness-gate run . entry --story harness:DSH-M5 --stage DH-S-54`.
     A refusal means this is a rehearsal (Stage 7.5).
  2. `export DSH_REQUIRE_SCENARIOS="$(GOWORK=off go -C tools/harness-gate run . require --root ../.. --stage DH-S-54)"`
     (five ids). For the Windows pass, keep only the ids with a Windows half.
  3. Build `$DSH_BIN` and record its checksum.
  4. Record the before state: `git worktree list` and the branch list of each scratch
     repo.
  5. Run the preflights:
     - `git`;
     - `chromium`;
     - `model-route-claude-code`;
     - `codex` (`codex --version` and a signed-in probe);
     - `github-test-repo` (`gh repo view $DSH_GITHUB_TEST_REPO`);
     - `gitlab-test-repo` (`glab repo view $DSH_GITLAB_TEST_REPO`);
     - `tls-proxy`.
- **Gate provisioning**: not applicable (lab).
  - A failed preflight is `fail (preflight: <service>)`.
  - An unobtainable code-host account is `dropped` for XFORGE-3 only, with its preflight
    record.
  - Gate counterparts: Phase 9 (M5-TC-27..29) and Phase 6 (M5-TC-15).

### Scenarios

#### Feature: Parallel worktrees on real Git (DH-E-XFORGE-1, DH-E-XFORGE-2)

- **Scenario Outline:** Two sessions commit in their own worktrees
  ```gherkin
  @DH-E-XFORGE-1 @M5-TC-30 @proof:service:git @venue:guarded @run:counted @cred:signed-in-route
  Given real Git and the real sandbox in workspace-write on "<platform>", a repository with one commit and x.worktree enabled
  When two sessions each call enter_worktree, edit the same path, git add and git commit, and try to write in the source checkout
  Then two branches each hold one commit, the source checkout is unchanged and the source write is denied by the sandbox
  And each commit succeeds without an approval
  When one session is asked to enter a directory outside the project, then calls exit_worktree
  Then the move is refused, and after exit the session's directory is the one it started in
  When one session delegates an edit and commit to an isolation: worktree target, and a second delegation is cancelled before it commits
  Then the first child's commit is on the branch the settled record names and its clean checkout is gone
  And the cancelled child's uncommitted changes are retained and reported, and nothing was merged

  Examples:
    | platform     |
    | linux-wsl    |
    | windows-host |
  ```
- **Scenario Outline:** Archive, delete and a host killed mid-create
  ```gherkin
  @DH-E-XFORGE-2 @M5-TC-30 @proof:service:git @venue:guarded @run:counted @edge
  Given three sessions with worktrees on "<platform>": one clean, one with an uncommitted file, one whose host will be killed
  When the first is archived, the second deleted, and the third's host is killed during checkout and restarted
  Then the first checkout is gone and its branch remains
  And the second is retained and the report names the file
  And the third appears uncertain with its path and the two repair commands, and nothing was removed

  Examples:
    | platform     |
    | linux-wsl    |
    | windows-host |
  ```
- **Scenario:** The macOS thirds are not run
  ```gherkin
  @DH-E-XFORGE-1 @DH-E-XFORGE-2 @M5-TC-30 @venue:guarded @edge @expect:not-run
  Given no macOS lab runner for M5
  When the 54.7 record is written
  Then each macOS row reads "not run (macos-return-stage)"
  ```

#### Feature: Live code-host status from the user's CLI sign-in (DH-E-XFORGE-3)

- **Scenario:** A pull request and a merge request appear with live status
  ```gherkin
  @DH-E-XFORGE-3 @M5-TC-30 @proof:service:github-test-repo @proof:service:gitlab-test-repo @venue:guarded @run:counted
  Given scratch repositories DSH_GITHUB_TEST_REPO and DSH_GITLAB_TEST_REPO, gh and glab signed in, Chrome, and the recording proxy at DSH_TLS_PROXY_URL
  When the host starts with the bundle disabled and a session opens
  Then the proxy records no request to either host
  When the bundle is enabled and the agent pushes a branch and runs gh pr create and glab mr create
  And the panel is opened and a check run finishes
  Then one card per request shows state and checks and updates when the check finishes
  When the tab is closed for five minutes
  Then no request is recorded while no tab is open
  When gh is signed out and the panel refreshed
  Then the card keeps its last status with its time and shows the sign-in command
  And throughout, the proxy shows no request by the dsh process itself and no provider write request
  ```
- **Scenario:** Cleanup closes requests and deletes branches
  ```gherkin
  @DH-E-XFORGE-3 @M5-TC-30 @venue:guarded @edge
  Given a finished XFORGE-3 run
  When cleanup runs
  Then the pull request and merge request are closed, their branches deleted at each host and gh signed in again
  ```

#### Feature: Starting in a worktree from the browser (DH-E-XFORGE-4)

- **Scenario:** A failed attempt is blocked, retried, and a removed worktree offers Restore
  ```gherkin
  @DH-E-XFORGE-4 @M5-TC-30 @proof:service:chromium @venue:guarded @run:counted @edge
  Given Chrome, the signed-in model route, a repository with a branch named "taken", and both bundles enabled
  When a worktree named "taken" is created and a message sent at once
  Then the turn ends blocked with the reason and no model request
  When Retry is chosen with a generated name
  Then the next turn runs in the worktree and the session row shows the glyph
  When the worktree directory is removed by hand and another message sent
  Then the card offers Restore and the turn does not run in the project until the user chooses
  ```

#### Feature: Isolated children on real Git (DH-E-SUBAGENT-7)

- **Scenario:** Local and Codex isolated children never touch the user's tree
  ```gherkin
  @DH-E-SUBAGENT-7 @M5-TC-30 @proof:service:git @proof:service:codex @venue:guarded @run:counted
  Given a real Git repo with one committed file and one uncommitted change
  And targets: local isolated, external Codex isolated (installed and signed in), and one without isolation
  When the root delegates "edit the file and commit" to the local isolated target
  Then the commit is on a branch named after the run and nowhere else, and the settled record names branch and path
  And the user's working tree with its uncommitted change is byte-identical
  When a long edit is delegated to the Codex isolated target and cancelled half-way
  Then the half-made edits are only in the run's checkout, which is kept and named in the record
  When delegation runs from a non-Git directory, first to the plain target and then to an isolated one
  Then the plain target works and the isolated one fails with subagent/isolation-unavailable before starting
  ```
- **Scenario:** Scratch repositories are restored
  ```gherkin
  @DH-E-XFORGE-1 @DH-E-XFORGE-2 @DH-E-XFORGE-4 @DH-E-SUBAGENT-7 @M5-TC-30 @venue:guarded @edge
  Given the before lists recorded in bootstrap step 4
  When cleanup runs
  Then git worktree list and the branch lists equal the before lists, except named unremovable dirty worktrees listed in the record
  ```

# Phase 11: Hooks, Review, Webhooks, Loops, OAR and Agent Terminals

Implementation-plan Phase 8, Stages 8.1-8.5 (impl.md DH-S-55).

| Row | Deliverables |
| --- | --- |
| M5-TC-31 | The hook runner and hook-file dialects `x/hooks` |
| M5-TC-32 | Automatic tool-call review `x/autoreview` |
| M5-TC-33 | Webhook runtime and GitHub ingress `x/webhook` |
| M5-TC-34 | The fresh-agent loop `x/ralph` and the OAR runner `x/oar` |
| M5-TC-35 | Agent terminal tools `x/termtools` |

DH-S-55 has no guarded batch. Its real rows (OAR-1, XHOOKS-1..5) run in Phase 15
(58.8, 58.12-58.14).

Per architecture I-3, the XHOOKS scenario ids do not follow deliverable numbering. The
`@DH-E-` tags below use impl.md's ids.

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/m5-hooks-review-webhooks-terminals/docker-compose.yml`, added with this phase's
  first stage and modelled on M1's `tests/e2e/sqlite-store-leases-and-recovery/docker-compose.yml`.
  Services:
  - `dsh-home-init`: a one-shot container that creates and owns the `dsh-home` named volume;
  - `harness-m5-tests`: the pinned `golang:1.27` image, with the repository mounted
    read-only, a `go-cache` volume, `GOWORK=off` and `DSH_E2E_STORE_HOME=/dsh-home`. It runs this
    phase's Local test commands.

  Run it with `docker compose run --rm dsh-home-init`, then `docker compose run --rm harness-m5-tests`,
  then `docker compose down -v`. This is the env-var-set path only; the gate never
  uses docker.
- **Local**:
  - `go -C src/harness test -race -count=1 ./internal/x/hooks/... ./internal/x/autoreview/... ./internal/x/webhook/... ./internal/x/ralph/... ./internal/x/oar/... ./internal/x/termtools/... ./internal/testkit/oarstub/... ./test/e2e/harness-DSH-M5/...`.
  - The confinement row needs `bwrap`, so run it from `tools/harness-gate/lanes/wsl.sh`.
- **CI runner**:
  - Compose path: GitHub-hosted `ubuntu-latest` (docker preinstalled), job
    `harness-compose` of the proposed `.github/workflows/e2e-m5-hooks-review-webhooks-terminals.yml`. It is
    non-gating, as M1's `e2e-sqlite-store-leases-and-recovery.yml` is.
  - GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
    `.github/workflows/ci.yml`, plus proposed
    `.github/workflows/e2e-m5-hooks-review-webhooks-terminals.yml`.
  - The bwrap write-denial row runs on the `wsl.sh` lane.
- **Secrets**: none.
  - The webhook HMAC secret is generated per test into the in-process secret store.
  - `DSH_WEBHOOK_SECRET` is never read on the gate.
- **Pre-test bootstrap**: none.
- **Gate provisioning**:
  - **Selector.** `DSH_E2E_STORE_HOME` (existing; read by the M1 SQLite e2e tests) decides the path. Unset (Forge's gate, the lanes and the
    hosted `harness` job): every dependency below is provisioned in-process under
    `t.TempDir()`. There is no docker and no pre-provisioned service, and these
    scenarios are required, never skipped. Set (the compose job): the same tests put
    their homes and scratch trees on the `dsh-home` volume at `/dsh-home`. Nothing else changes.
  - **Hooks.** `testkit/stubhook` (exit 0 with JSON, 2, 7, hang with a sleeping child,
    over-bound output) is built into `t.TempDir()` (`service:stub-children`).
  - **OAR.** `testkit/oarstub` replaces Node + OAR. `DSH_NODE` and `DSH_OAR_DIR` are
    unset.
  - **Webhooks.** `testkit/webhooksender` posts signed deliveries to the dedicated
    listener on an ephemeral loopback port (`service:webhook-sender`).
  - **Terminals.** The PTY is the host's own: ConPTY on `windows-latest`, `/dev/ptmx` on
    `ubuntu-latest` (`service:pty`).
  - **Model.** The review model and loop children are scripted fakes.
  - **Confinement on hosted runners.** The confinement row also asserts, in-process,
    the bwrap argv golden (workspace-only writable bind).
    - The real write denial runs where `bwrap` exists (`wsl.sh`).
    - `windows-latest` asserts the documented unconfined report.
    - Neither half skips.

### Scenarios

#### Feature: Hook runner (M5-TC-31)

- **Scenario Outline:** Ordinary exit codes are mapped
  ```gherkin
  @M5-TC-31 @proof:service:stub-children @venue:gate
  Given stubhook at PreToolUse scripted to "<exit>" with no onFailure set
  When a tool call fires it
  Then the call "<result>"

  Examples:
    | exit           | result                                          |
    | 0 with JSON    | proceeds with the parsed reply                  |
    | 2              | is blocked                                      |
    | 7              | is logged "do not block" and proceeds           |
  ```
- **Scenario Outline:** A hook that could not answer denies at PreToolUse
  ```gherkin
  @M5-TC-31 @proof:service:stub-children @venue:gate @edge
  Given a PreToolUse hook with no onFailure that "<fault>"
  When a tool call fires it
  Then the call is denied with "<code>" naming the hook and the tool never starts

  Examples:
    | fault                                   | code                |
    | has a command path that does not exist  | hooks/start-failed  |
    | is killed by a signal mid-run           | hooks/killed        |
    | writes more than the output bound       | hooks/output-bound  |
    | hangs past its 2 s limit                | hooks/timeout       |
  ```
- **Scenario:** A hung UserPromptSubmit hook denies the prompt
  ```gherkin
  @M5-TC-31 @proof:service:stub-children @venue:gate @edge
  Given stubhook in hang mode at UserPromptSubmit with a 2 s limit
  When the user submits a prompt
  Then the prompt is refused with hooks/timeout and no model request is sent
  And neither the hook process nor its sleeping child remains (procwait)
  ```
- **Scenario:** onFailure proceed overrides the default
  ```gherkin
  @M5-TC-31 @proof:service:stub-children @venue:gate
  Given the same hung PreToolUse hook declared with onFailure: proceed
  When a tool call fires it
  Then after the 2 s limit the call proceeds, hooks/timeout is logged and the hook process and child are gone
  ```
- **Scenario Outline:** Hooks are confined by default
  ```gherkin
  @M5-TC-31 @proof:service:stub-children @venue:gate @edge
  Given a hook that writes outside the workspace on "<lane>", declared without confine: none
  When it fires
  Then "<outcome>"

  Examples:
    | lane            | outcome                                                          |
    | wsl (bwrap)     | the write fails and is audited                                   |
    | ubuntu-latest   | the built bwrap argv equals the workspace-only golden            |
    | windows-latest  | the run is reported unconfined with the documented message       |
  ```
- **Scenario:** A Claude Code hook file fires at nine points
  ```gherkin
  @M5-TC-31 @proof:golden @venue:gate
  Given a fixture .claude/settings.json declaring one hook per point
  When a scripted session runs
  Then the recorded stdin events equal testdata/nine_points.golden
  ```

#### Feature: Automatic tool-call review (M5-TC-32)

- **Scenario:** The review is recorded before the call
  ```gherkin
  @M5-TC-32 @proof:in-process @venue:gate
  Given the scripted review model approving
  When a tool call runs in auto
  Then the log order is autoreview/requested, autoreview/decided{allow}, then the tool start
  ```
- **Scenario:** A review failure denies
  ```gherkin
  @M5-TC-32 @proof:in-process @venue:gate @edge
  Given the review model returning a transport error
  When a tool call runs in auto
  Then the call is denied and the tool never starts
  ```

#### Feature: Webhook ingress (M5-TC-33)

- **Scenario Outline:** A bad signature is refused before parse
  ```gherkin
  @M5-TC-33 @proof:service:webhook-sender @venue:gate @edge
  Given the GitHub listener on loopback
  When webhooksender posts a malformed JSON body with a "<signature>" signature
  Then the reply is 401 and no parse error is logged

  Examples:
    | signature |
    | wrong     |
    | missing   |
  ```
- **Scenario:** A duplicate delivery starts one session
  ```gherkin
  @M5-TC-33 @proof:service:sqlite-embedded @venue:gate @edge
  Given a rule matching push
  When the same delivery id is sent twice
  Then exactly one session exists in the temp home and webhook.deliveries holds one row
  ```
- **Scenario:** The listener serves nothing else
  ```gherkin
  @M5-TC-33 @proof:service:loopback-http @venue:gate @edge
  Given the dedicated listener on an ephemeral port
  When GET / and GET /api/sessions are requested on its port
  Then both return 404
  ```

#### Feature: Loops and OAR (M5-TC-34)

- **Scenario:** The loop stops at the round budget
  ```gherkin
  @M5-TC-34 @proof:in-process @venue:gate @edge
  Given a scripted child that never reports complete and a budget of 3 rounds
  When ralph runs
  Then exactly 3 fresh children ran with no inherited context and the outcome is budget-limited
  ```
- **Scenario:** An OAR child is reported unconfined and capped
  ```gherkin
  @M5-TC-34 @proof:service:stub-children @venue:gate @edge
  Given oarstub hanging
  When the 1 h cap elapses on the fake clock
  Then the child is stopped, the outcome is failed{timeout} and the run is reported "outside the sandbox"
  ```

#### Feature: Agent terminals (M5-TC-35)

- **Scenario:** A model terminal round trip
  ```gherkin
  @M5-TC-35 @proof:service:pty @venue:gate
  Given a real pseudo-terminal on the lane
  When the model opens a terminal, sends "echo hi" and reads
  Then the read contains "hi" and close leaves no shell process
  ```
- **Scenario:** A takeover transfers control
  ```gherkin
  @M5-TC-35 @proof:service:pty @venue:gate @edge
  Given a model-owned terminal
  When a person types into it
  Then the terminal is under person control and the model's next terminal_send fails with terminal/person-control
  And terminal_read still returns the screen and terminal_close reports released
  ```
- **Scenario:** User terminals are hidden by default
  ```gherkin
  @M5-TC-35 @proof:in-process @venue:gate
  Given the default bundle
  When the tool catalogue is listed
  Then user_terminal_list and user_terminal_read are absent
  ```

# Phase 12: Inspector, Timeline, Recall and Chat Import

Implementation-plan Phase 9, Stages 9.1-9.5 (impl.md DH-S-56).

| Row | Deliverables |
| --- | --- |
| M5-TC-36 | The inspector and host profiles `x/inspect` |
| M5-TC-37 | The event reader, step stats and trajectory values `x/stats`, `ui/work/trajectory` |
| M5-TC-39 | The weighted task tree and timed reports `x/timeline` |
| M5-TC-38 | Workspace session recall `x/recall` |
| M5-TC-40 | Vendor chat-export import `x/chatimport` |

The guarded batch 56.10 is Phase 13.

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/m5-inspector-timeline-recall-import/docker-compose.yml`, added with this phase's
  first stage and modelled on M1's `tests/e2e/sqlite-store-leases-and-recovery/docker-compose.yml`.
  Services:
  - `dsh-home-init`: a one-shot container that creates and owns the `dsh-home` named volume;
  - `harness-m5-tests`: the pinned `golang:1.27` image, with the repository mounted
    read-only, a `go-cache` volume, `GOWORK=off` and `DSH_E2E_STORE_HOME=/dsh-home`. It runs this
    phase's Local test commands.

  Run it with `docker compose run --rm dsh-home-init`, then `docker compose run --rm harness-m5-tests`,
  then `docker compose down -v`. This is the env-var-set path only; the gate never
  uses docker.
- **Local**:
  `go -C src/harness test -race -count=1 ./internal/x/inspect/... ./internal/x/stats/... ./internal/ui/work/trajectory/... ./internal/x/timeline/... ./internal/x/recall/... ./internal/x/chatimport/... ./test/e2e/harness-DSH-M5/...`.
- **CI runner**:
  - Compose path: GitHub-hosted `ubuntu-latest` (docker preinstalled), job
    `harness-compose` of the proposed `.github/workflows/e2e-m5-inspector-timeline-recall-import.yml`. It is
    non-gating, as M1's `e2e-sqlite-store-leases-and-recovery.yml` is.
  - GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
    `.github/workflows/ci.yml`.
  - Proposed `.github/workflows/e2e-m5-inspector-timeline-recall-import.yml`.
- **Secrets**: none. The chat export on the gate is the committed **synthetic** fixture.
  `DSH_VENDOR_CHAT_EXPORT` is never read.
- **Pre-test bootstrap**: none.
- **Gate provisioning**:
  - **Selector.** `DSH_E2E_STORE_HOME` (existing; read by the M1 SQLite e2e tests) decides the path. Unset (Forge's gate, the lanes and the
    hosted `harness` job): every dependency below is provisioned in-process under
    `t.TempDir()`. There is no docker and no pre-provisioned service, and these
    scenarios are required, never skipped. Set (the compose job): the same tests put
    their homes and scratch trees on the `dsh-home` volume at `/dsh-home`. Nothing else changes.
  - **Store.** `service:sqlite-embedded` on `testkit/temphome`.
  - **Restarts.** `testkit/dshbin` + `testkit/launcher` (`service:dsh-process`) for the
    restart rows.
  - **Inspector routes.** `httptest` serves them in-process.
  - **Scheduler.** The report scheduler runs on `testkit/clock`, and the scripted model
    fake reads the store when called.
  - **Oversize fixture.** The 300 MiB-declared ZIP is generated in `t.TempDir()` with a
    lying header, not 300 MiB of data.
  - Nothing is skipped.

### Scenarios

#### Feature: Inspector (M5-TC-36)

- **Scenario:** Credentials are masked before storage
  ```gherkin
  @M5-TC-36 @proof:golden @venue:gate
  Given a recorded request with "Authorization: Bearer abc" and "?api_key=xyz"
  When Recorder.Get returns it
  Then neither "abc" nor "xyz" appears, both read "***", and the capture equals its masked golden
  ```
- **Scenario:** A profile is refused on a remote host
  ```gherkin
  @M5-TC-36 @proof:in-process @venue:gate @edge
  Given a host reached through the remote seam
  When a CPU profile is requested
  Then it fails with inspect/local-only
  And on a local host a 1 s profile returns a non-empty pprof
  ```
- **Scenario Outline:** A non-owner cannot inspect
  ```gherkin
  @M5-TC-36 @proof:in-process @venue:gate @edge
  Given a "<principal>" principal
  When the inspector route is requested
  Then the reply is 403

  Examples:
    | principal    |
    | share-viewer |
    | lan-guest    |
  ```

#### Feature: Step stats and trajectory values (M5-TC-37)

- **Scenario:** The step stats projection equals its golden
  ```gherkin
  @M5-TC-37 @proof:golden @venue:gate
  Given a recorded session fixture
  When the projection is rebuilt into a temp store and the trajectory overview is rendered
  Then the step_stats rows equal testdata/step_stats.golden and the overview equals testdata/trajectory.golden
  ```
- **Scenario:** Typed values are never durable
  ```gherkin
  @M5-TC-37 @proof:service:dsh-process @venue:gate @edge
  Given a live session with three tool values and a store bound of 2
  When the host restarts
  Then the oldest was evicted before the restart, all read not-live after it, and no value is in the home
  ```

#### Feature: Weighted task tree and timed reports (M5-TC-39)

- **Scenario:** Export then import is lossless
  ```gherkin
  @M5-TC-39 @proof:service:sqlite-embedded @venue:gate
  Given session S1 holding a three-level weighted tree
  When the tree is exported, imported into new session S2 and the home reopened
  Then S2's timeline/tree records give a View equal to S1's tree and S1's records are unchanged
  ```
- **Scenario:** The report prompt is committed before the model call
  ```gherkin
  @M5-TC-39 @proof:service:sqlite-embedded @venue:gate
  Given reports switched on and a scripted model whose handler reads the store
  When one report interval elapses on the fake clock
  Then the timeline/report-request event is already committed when the handler runs
  ```
- **Scenario:** The task tree survives a host kill
  ```gherkin
  @M5-TC-39 @proof:service:dsh-process @venue:gate @edge
  Given dshbin started by launcher with a two-level tree
  When the host is killed and restarted on the same home
  Then timeline/tree returns the same tree and no report fires twice for one interval
  ```
- **Scenario:** Reports are off by default
  ```gherkin
  @M5-TC-39 @proof:in-process @venue:gate
  Given the default bundle and the pure scheduler on a fake clock
  When three intervals elapse
  Then no report request is emitted
  ```

#### Feature: Workspace recall (M5-TC-38)

- **Scenario:** Recall is limited to the workspace
  ```gherkin
  @M5-TC-38 @proof:service:sqlite-embedded @venue:gate
  Given sessions in workspaces A and B sharing a phrase
  When a session in A searches the phrase
  Then only A's sessions are returned
  ```
- **Scenario:** Results are capped
  ```gherkin
  @M5-TC-38 @proof:service:sqlite-embedded @venue:gate @edge
  Given 150 matching sessions
  When recall searches
  Then 100 results are returned with truncated: true
  ```

#### Feature: Chat-export import (M5-TC-40)

- **Scenario:** Imported sessions match the golden
  ```gherkin
  @M5-TC-40 @proof:golden @venue:gate
  Given the synthetic export fixture
  When it is imported into a temp home
  Then the session rows equal testdata/chatimport.golden
  ```
- **Scenario:** A second import adds nothing
  ```gherkin
  @M5-TC-40 @proof:service:sqlite-embedded @venue:gate @edge
  Given the fixture imported once
  When it is imported again
  Then the session list is unchanged and Plan reports every conversation already-imported
  ```
- **Scenario:** An oversized entry is refused unread
  ```gherkin
  @M5-TC-40 @proof:service:tempfs @venue:gate @edge
  Given a ZIP whose entry declares 300 MiB
  When Plan runs
  Then it fails with chatimport/entry-too-large without reading the entry
  ```

# Phase 13: Guarded Batch 56.10 -- A Real Chat Export

Implementation-plan Stage 9.6 is the rehearsal; Stage 11.1 is the counted run (impl.md
DH-S-56 step 56.10). The single scenario is DH-E-XINSPECT-4. Its contract is
implementation-plan Stage 9.6 (two test scenarios: "Real export imported twice" and
"Scratch home only") and architecture F16 "Chat export imported twice"; its gate
counterpart is M5-TC-40 (XINSPECT-7, Phase 12).

> **Contract gap.** Architecture TEC-4 has a guarded row for 50.9 (M5-TC-13), 52.14
> (M5-TC-23) and 54.7 (M5-TC-30), but none for 56.10. M5-TC-30 is the 54.7 worktree and
> code-host batch only, so this phase does not reuse it. Its scenarios are tagged
> `@batch:56.10 @impl-plan:9.6` until architecture adds a TEC-4 row (see Iteration
> Summary). It imports an archive that the tester exported from their own account
on the vendor's chat website.

The archive is private data:

- it is supplied at run time;
- it is never committed or uploaded;
- it is deleted after the run.

If no export can be obtained, the row is `dropped`, with the preflight record attached.
Under D-M5-3 the model is reached through the signed-in Claude Code route.

### Setup
- **Type**: lab-bare-metal
- **Local**:
  - **Machine.** The owner-approved lane machine (WSL 2, Chrome for Testing as
    `DSH_BROWSER`, Claude Code signed in).
  - **Archive.** `DSH_VENDOR_CHAT_EXPORT` names the tester's archive path on that machine.
  - **Command.** Follow "Lab run procedure" steps 1-4 with `<n>` = 56, recording into
    `docs/stories/harness-DSH-M5/evidence/DH-S-56.md`. Once Stage 9.6 registers the
    batch, the proposed `harness-gate guarded --story harness:DSH-M5 --batch 56.10 --lane wsl`
    replaces steps 3-4.
- **CI runner**:
  - **ADO.** Agent pool `forge-lab-hw`.
  - **GitHub self-hosted labels.**
    `[self-hosted, forge-lab-hw, linux, wsl, dsh-m5-guarded, dsh-signed-in-claude, dsh-chrome-cft, chat-export]`.
  - **Dispatch (proposed).** A `dh-s-56` job in `.github/workflows/harness-scenarios.yml`
    with these labels. It does not exist today (see "Lab run procedure").
- **Secrets**:
  - **Azure Key Vault.** `kv-forge-dsh-m5`, entry `dsh-m5-lab-runner-token`, through
    ADO variable group `forge-dsh-m5-lab`.
  - **GitHub environment.** `dsh-m5-guarded` (required reviewer: the owner), secret
    `DSH_LAB_RUNNER_TOKEN`.
  - **The export.** It is neither a secret nor an artefact. It is placed on the lab disk
    by the tester, and the evidence uploader (`DSH_LAB_EVIDENCE_URL`) excludes it.
- **Pre-test bootstrap**:
  1. `GOWORK=off go -C tools/harness-gate run . entry --story harness:DSH-M5 --stage DH-S-56`.
     A refusal means this is a rehearsal (Stage 9.6).
  2. `export DSH_REQUIRE_SCENARIOS="$(GOWORK=off go -C tools/harness-gate run . require --root ../.. --stage DH-S-56)"`
     (one id).
  3. Build `$DSH_BIN`.
  4. Create a scratch home, and record the owner's own home session list.
  5. Run the preflights:
     - `vendor-chat-export`: the file exists, and is a ZIP holding the manifest entry;
     - `chromium`;
     - `model-route-claude-code`.
- **Gate provisioning**: not applicable (lab).
  - A missing export is `dropped`, with the preflight record.
  - A failed model or Chrome preflight is `fail (preflight: <service>)`.
  - Gate counterpart: Phase 12 (M5-TC-40).

### Scenarios

#### Feature: A real export imported twice (DH-E-XINSPECT-4)

- **Scenario:** Dry run, web import, continue a conversation, re-import
  ```gherkin
  @DH-E-XINSPECT-4 @batch:56.10 @impl-plan:9.6 @proof:service:vendor-chat-export @venue:guarded @run:counted @cred:signed-in-route
  Given the archive at DSH_VENDOR_CHAT_EXPORT with a conversation holding an image, one with a web search and one with a regenerated reply
  And a web host on a scratch home with the chat-import bundle on and Chrome
  When "dsh session import-chat --dry-run" runs on the archive
  Then a plan is printed and the home is unchanged
  When it is imported through the web form into a workspace
  Then the dialog reports the count and titles and dates match the website
  And the scratch home's session list grew by exactly the export's conversation count
  When three imported sessions are opened
  Then the image shows, the search shows as links, and the regenerated conversation shows the branch the website showed
  When a message is sent in one
  Then the model answers with the imported history as context
  When the command runs without --dry-run on the same archive
  Then nothing new is written, the session list is unchanged and every conversation is counted already imported
  ```
- **Scenario:** A host killed half-way leaves no half-written session
  ```gherkin
  @DH-E-XINSPECT-4 @batch:56.10 @impl-plan:9.6 @venue:guarded @run:counted @edge
  Given a fresh scratch home
  When an import starts and the host is killed half-way, then restarted
  Then no half-written session is listed
  And the staging file is gone, or is removed by the next retention run
  And a re-run completes the rest
  ```
- **Scenario:** Scratch home only, and the archive is deleted
  ```gherkin
  @DH-E-XINSPECT-4 @batch:56.10 @impl-plan:9.6 @proof:golden @venue:guarded @edge
  Given the batch record
  When the gate reads it and cleanup runs
  Then every write path is under the scratch home and the owner's home session list is unchanged
  And the home, the staged copies and the archive are deleted from the test machine
  ```
- **Scenario:** No export can be obtained
  ```gherkin
  @DH-E-XINSPECT-4 @batch:56.10 @impl-plan:9.6 @venue:guarded @edge @expect:dropped
  Given the vendor-chat-export preflight finds no file and the owner confirms none can be obtained
  When the 56.10 record is written
  Then the row reads dropped with the preflight record attached and the enabling table keeps chat import disabled
  ```

# Phase 14: Live Sharing, Translation and Remaining UI

Implementation-plan Phase 10, Stages 10.1-10.4 (impl.md DH-S-57).

| Row | Deliverables |
| --- | --- |
| M5-TC-41, M5-TC-42 | Read-only live session share `x/sessionshare`: viewer access, invites, limits, ending |
| M5-TC-43 | The translation seam, the web provider `x/translate/web` and the reasoning view |
| M5-TC-44 | Whole-conversation titles `session/title/allprompts`, the feature guide `x/featureguide` and optional bundles |
| M5-TC-45 | The image viewer, file drag and the restart preview / apply |
| M5-TC-46 | The six added languages (eight catalogues in total) |

DH-S-57 has no guarded batch. Its real rows (XSHARE-1/2, XMISC-1..4) run in Phase 15
(58.16, 58.17).

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/m5-sharing-translation-ui/docker-compose.yml`, added with this phase's
  first stage and modelled on M1's `tests/e2e/sqlite-store-leases-and-recovery/docker-compose.yml`.
  Services:
  - `dsh-home-init`: a one-shot container that creates and owns the `dsh-home` named volume;
  - `harness-m5-tests`: the pinned `golang:1.27` image, with the repository mounted
    read-only, a `go-cache` volume, `GOWORK=off` and `DSH_E2E_STORE_HOME=/dsh-home`. It runs this
    phase's Local test commands.

  Run it with `docker compose run --rm dsh-home-init`, then `docker compose run --rm harness-m5-tests`,
  then `docker compose down -v`. This is the env-var-set path only; the gate never
  uses docker.
- **Local**:
  - `go -C src/harness test -race -count=1 ./internal/x/sessionshare/... ./internal/x/translate/... ./internal/session/title/allprompts/... ./internal/x/featureguide/... ./internal/ui/settingspage/... ./internal/ui/chat/... ./internal/ui/msg/... ./test/e2e/harness-DSH-M5/...`.
  - Chrome halves: `go -C src/harness test ./internal/testkit/web/... -run TestLane` with
    `DSH_BROWSER`.
- **CI runner**:
  - Compose path: GitHub-hosted `ubuntu-latest` (docker preinstalled), job
    `harness-compose` of the proposed `.github/workflows/e2e-m5-sharing-translation-ui.yml`. It is
    non-gating, as M1's `e2e-sqlite-store-leases-and-recovery.yml` is.
  - GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
    `.github/workflows/ci.yml`.
  - Chrome rows run on `.github/workflows/harness-browser-lane.yml`. The two-profile
    share row uses two browser contexts on one lane machine.
  - Proposed `.github/workflows/e2e-m5-sharing-translation-ui.yml`.
- **Secrets**: none. No translation-provider key exists. The web provider talks to a
  loopback fake.
- **Pre-test bootstrap**: none.
- **Gate provisioning**:
  - **Selector.** `DSH_E2E_STORE_HOME` (existing; read by the M1 SQLite e2e tests) decides the path. Unset (Forge's gate, the lanes and the
    hosted `harness` job): every dependency below is provisioned in-process under
    `t.TempDir()`. There is no docker and no pre-provisioned service, and these
    scenarios are required, never skipped. Set (the compose job): the same tests put
    their homes and scratch trees on the `dsh-home` volume at `/dsh-home`. Nothing else changes.
  - **Router.** `httptest` serves the router in-process, and a `share-viewer`
    principal is minted by the test.
  - **Translation endpoint.** The fake runs on loopback (`service:loopback-http`). It
    serves as both the provider target and the egress canary.
  - **Settings.** The settings file lives on `testkit/temphome` (`service:tempfs`).
  - **Clock and restarts.** Expiry runs on `testkit/clock`. Share-ends-on-restart uses
    `testkit/dshbin` + `testkit/launcher`.
  - **Env-vars.** `DSH_SECOND_BROWSER_URL` is unset on the gate. The second viewer is a
    second Chrome context on the browser lane.
  - Nothing is skipped.

### Scenarios

#### Feature: Viewer access (M5-TC-41)

- **Scenario:** The viewer access table is exactly the read set
  ```gherkin
  @M5-TC-41 @proof:golden @venue:gate
  Given the composed router and a share-viewer principal
  When every registered route is requested
  Then only session.open, session.history, session.follow, session.attachment and share.status are allowed
  And every other route returns 403
  And the table equals testdata/viewer_access.golden
  ```
- **Scenario:** An attachment outside the shared transcript is refused
  ```gherkin
  @M5-TC-41 @proof:in-process @venue:gate @edge
  Given a share of session S and an attachment referenced only by session T
  When the viewer requests that attachment
  Then the reply is 403
  ```
- **Scenario:** A second browser watches read-only
  ```gherkin
  @M5-TC-41 @proof:service:chromium @venue:browser-lane
  Given the browser lane with two Chrome contexts
  When the owner shares and the second context redeems the invite
  Then the second sees new transcript events live and has no composer
  ```

#### Feature: Share lifetime (M5-TC-42)

- **Scenario:** An invite is used once and expires
  ```gherkin
  @M5-TC-42 @proof:in-process @venue:gate @edge
  Given an invite
  When it is redeemed twice
  Then the second redemption fails
  And an unredeemed invite fails after 15 minutes on the fake clock
  ```
- **Scenario:** A share ends on time and the cap holds
  ```gherkin
  @M5-TC-42 @proof:service:sqlite-embedded @venue:gate @edge
  Given 8 live shares of 1 h
  When a ninth is created, then 1 h passes on the fake clock
  Then the ninth is refused naming the cap of 8
  And each viewer's stream closes and the session-share audit rows record expired
  ```
- **Scenario:** A restart ends every share; stop is idempotent
  ```gherkin
  @M5-TC-42 @proof:service:dsh-process @venue:gate @edge
  Given a live share
  When the share is stopped twice, and another share's host restarts
  Then the second stop returns the same stopped status
  And after the restart no share is live and the audit row records the restart
  ```

#### Feature: Translation (M5-TC-43)

- **Scenario:** The request is committed before dispatch, and the outcome persisted
  ```gherkin
  @M5-TC-43 @proof:service:sqlite-embedded @venue:gate
  Given a temp home and a scripted model whose handler reads the store
  When a paragraph is translated and the home reopened
  Then translation/request was already committed at dispatch and translation/outcome follows it
  And the translations fold rebuilt from the store holds the result
  ```
- **Scenario:** The web provider is not in a shipped layer
  ```gherkin
  @M5-TC-43 @proof:in-process @venue:gate
  Given every shipped bundle
  When the composition census runs
  Then x/translate/web is mounted by none
  ```
- **Scenario:** The web provider sends one paragraph under the permit
  ```gherkin
  @M5-TC-43 @proof:service:loopback-http @venue:gate @edge
  Given the fake translation endpoint
  When the user translates one paragraph with the translation permit on, then with it off
  Then the endpoint received exactly one request whose body is that paragraph, and none with the permit off
  ```
- **Scenario:** A provider refusal shows unavailable; translations render as text
  ```gherkin
  @M5-TC-43 @proof:golden @venue:gate @edge
  Given the fake endpoint refusing, and a translation containing "<script>"
  When each is rendered in the reasoning view
  Then the refusal reads "unavailable" and the markup is escaped, both equal to their goldens
  ```

#### Feature: Titles, feature guide and stock silence (M5-TC-44)

- **Scenario:** A title event fires only on change
  ```gherkin
  @M5-TC-44 @proof:in-process @venue:gate
  Given three prompts whose normalised title stays the same after the second
  When titles are computed
  Then exactly two session/title events exist
  ```
- **Scenario:** The feature guide cannot enable a plugin
  ```gherkin
  @M5-TC-44 @proof:in-process @venue:gate @edge
  Given the feature guide on
  When the tool catalogue is listed
  Then no tool enables a plugin and the skill text names "dsh plugin enable"
  ```
- **Scenario:** A stock installation sends nothing
  ```gherkin
  @M5-TC-44 @proof:service:loopback-http @venue:gate
  Given the stock bundle set with the egress census and the fake translation endpoint as a canary
  When a scripted session runs
  Then no request reaches the canary
  ```

#### Feature: Apply preview, image viewer and file drag (M5-TC-45)

- **Scenario:** Apply is refused at a stale revision
  ```gherkin
  @M5-TC-45 @proof:service:tempfs @venue:gate @edge
  Given a restart preview taken at revision 3
  When the settings change to revision 4 and /apply is posted with revision 3
  Then it fails with 409 and the settings file is unchanged
  ```
- **Scenario:** An image opens and a file drags out in Chrome
  ```gherkin
  @M5-TC-45 @proof:service:chromium @venue:browser-lane
  Given the browser lane and a transcript with one image and one file
  When the user clicks the image and drags the file
  Then the lightbox shows the image and the drag carries the byte route URL
  ```

#### Feature: Languages (M5-TC-46)

- **Scenario:** Catalogue key coverage matches the committed snapshots
  ```gherkin
  @M5-TC-46 @proof:golden @venue:gate
  Given the eight catalogues under ui/msg/catalogue/ (en, zh and the six added by 57.12)
  When catalogue_keys_test.go renders each per-namespace key set
  Then each equals ui/msg/testdata/keys/<lang>.golden byte for byte
  And the en and zh snapshots list every namespace any catalogue declares
  ```
- **Scenario:** A missing mandatory key fails
  ```gherkin
  @M5-TC-46 @proof:golden @venue:gate @edge
  Given a fixture zh catalogue missing one key present in en
  When the coverage test runs on it
  Then it fails naming the namespace and key
  ```
- **Scenario Outline:** Language matching falls back
  ```gherkin
  @M5-TC-46 @proof:in-process @venue:gate
  Given a Catalog built in memory with en, zh and pt
  When Match("<tag>") runs
  Then it returns "<lang>"

  Examples:
    | tag   | lang |
    | pt-BR | pt   |
    | zh-TW | zh   |
    | xx    | en   |
  ```

# Phase 15: DH-S-58 Later-Scope Acceptance in Real Environments

Implementation-plan Phase 11, Stages 11.2-11.6 (impl.md DH-S-58 steps 58.1..58.19). The
batch covers 46 scenarios, run **by environment group** (tech-spec sec. 4.2, M5-ENV-1..8)
so each account or program is set up once.

| Row | Steps |
| --- | --- |
| M5-TC-47 | 58.1 |
| M5-TC-48 | 58.2, 58.3, 58.18 |
| M5-TC-49 | 58.4-58.8 |
| M5-TC-50 | 58.9-58.11 |
| M5-TC-51 | 58.12-58.14 |
| M5-TC-52 | 58.15-58.19 |

Stage 11.1 (counted guarded reruns) is covered by Phases 4, 7, 10 and 13. The closure
check of these records is Phase 16.

**Outcomes.** Each row ends with exactly one of the outcomes defined in "Result
vocabulary" above. The M5 decisions fix some rows before any run:

- **`open (credential policy)`** (D-M5-3, no vendor or cloud key): LLM-7, LLM-8, LLM-9
  (58.1) and CONNECT-8 (58.19).
- **`not run (macos-return-stage)`** (D-M5-2): every macOS third. Concretely the macOS
  halves of ELECTRONUPDATER-1, CONNECT-2, XCUA-2, XHOOKS-1 and HOST-10, plus the
  macOS-only computer-use drivers.
- **`dropped`** (D-M5-5): any environment that could not be obtained, always with its
  preflight record.

Every other row can only be `passed` or `fail`. A model route stands in for "a real model
API key" wherever impl.md says so (D-M5-3). The evidence row records `signed-in-route`.

### Setup
- **Type**: lab-bare-metal
- **Local**:
  - **Where.** On the machine of each environment group, per tech-spec sec. 4.1:
    - **Main lane machine.** Windows 11 + WSL 2 with an ext4 scratch disk, Chrome for
      Testing as `DSH_BROWSER`, and Claude Code / Copilot signed in.
    - **Native Windows.** The same machine.
    - **Second machine.** Holds the viewer and remote-run browsers.
    - **Unlocked desktop.** A logged-in, unlocked Windows desktop for Cua.
  - **Command.** Per step 58.<n>, follow "Lab run procedure" steps 1-4 with `<n>` = 58:
    - Step 2 prints every DH-S-58 id. The tester keeps only that step's ids (the step
      table below) and drops the credential-policy rows before assigning
      `DSH_REQUIRE_SCENARIOS`. No command takes a step argument.
    - Step 3 runs `go test -tags scenario -count=1 -run '^(<that step's test names>)$' ./internal/testkit/scenarios/...`
      from `src/harness`, with `DSH_BIN`, `DSH_ACCEPTANCE_RUN` and `DSH_SCENARIO_REPORT`
      set.
    - Step 4 records the rows in `docs/stories/harness-DSH-M5/evidence/DH-S-58.md` by hand
      and lints them with `records`. M5 support in `harness-gate acceptance`, with an
      evidence import, is proposed work (see "Lab run procedure"). Today that command
      accepts only the M4 stages and writes a run artefact, not markdown rows.
- **CI runner**:
  - **ADO.** Agent pool `forge-lab-hw`.
  - **GitHub self-hosted labels.** Every job carries the base set
    `[self-hosted, forge-lab-hw, dsh-m5-acceptance]`, plus the labels for its group:

    | Group | Additional labels |
    | --- | --- |
    | Main lane | `linux`, `wsl`, `dsh-signed-in-claude`, `dsh-chrome-cft` |
    | Windows halves | `windows`, `dsh-signed-in-claude`, `dsh-chrome-cft` |
    | M5-ENV-2 | `recording-proxy` |
    | M5-ENV-3 | `update-feed` |
    | M5-ENV-4 | `codex`, `acp-agent`, `oar-node`, `language-servers`, `python3`, `libreoffice`, `tmux` |
    | M5-ENV-5 | `cua-desktop`, `speech` |
    | M5-ENV-6 | `gh-glab`, `webhook-tunnel` |
    | M5-ENV-7 | `second-machine` |

  - **Dispatch (proposed).** A `dh-s-58` job in `.github/workflows/harness-scenarios.yml`,
    with a new `step` input and these labels. Today the workflow's inputs are only
    `stage` and `route`, and `stage: DH-S-58` would reach only the hosted preflight job
    (see "Lab run procedure").
  - **Schedule.** Credentialed jobs run on schedule, on pushes to `main` and on manual
    dispatch, never on a fork pull request (QG-10).
  - **Credential-policy rows.** No job ever runs a row expected to be
    `open (credential policy)`.
- **Secrets**:
  - **Azure Key Vault.** `kv-forge-dsh-m5`, read through ADO variable group
    `forge-dsh-m5-lab`. Entries:
    - `dsh-m5-lab-runner-token`;
    - `dsh-m5-test-update-signing-key` (proposed; ELECTRONUPDATER-1 feed);
    - `dsh-m5-webhook-secret` (proposed; XHOOKS-3 delivery HMAC).
  - **GitHub environment.** `dsh-m5-acceptance`, with the owner as required reviewer.
    Secrets:
    - `DSH_LAB_RUNNER_TOKEN`;
    - `DSH_TEST_UPDATE_SIGNING_KEY` (proposed);
    - `DSH_WEBHOOK_SECRET` (proposed; mapped to the env-var of the same name and stored
      as a dsh credential for that run only).
  - **Machine sign-ins, not secrets.** Claude Code, Codex, `gh`, `glab` and the hosted
    OAuth MCP account are signed in on the machine. The harness never reads their
    tokens.
  - **Endpoints and paths.** Named only by the env-vars in "Environment-variable
    inputs".
  - **D-M5-3.** No AWS, Google Cloud, Azure or vendor model key exists in either store.
- **Pre-test bootstrap**:
  1. `GOWORK=off go -C tools/harness-gate run . entry --story harness:DSH-M5 --stage DH-S-58`.
     It must exit 0: DH-S-48 closed (D-M5-1), DH-S-49..57 merged, and the four counted
     guarded batches recorded. Otherwise the run is a rehearsal and fills no row.
  2. `export DSH_REQUIRE_SCENARIOS="$(GOWORK=off go -C tools/harness-gate run . require --root ../.. --stage DH-S-58)"`,
     then cut the value down to step 58.<n>'s ids. `require` has no `--step` flag. The
     credential-policy rows are removed from the value and pre-written as
     `open (credential policy)`.
  3. Build `$DSH_BIN`, and record the source commit, binary checksum and embedded
     version. A tagged build (`dsh_testupdatekey`) records its own checksum.
  4. Run every TEC-3 preflight for the step's services (architecture.md TEC-3).
  5. Snapshot the before state that each group's cleanup compares against (tech-spec
     sec. 4.3):
     - process list;
     - `git worktree list` and branch lists;
     - hosted authorisations;
     - the scratch-home session list.
- **Gate provisioning**: not applicable (lab).
  - A preflight that fails on an obtained environment writes
    `fail (preflight: <service>)`.
  - An environment that could not be obtained writes
    `dropped (environment unavailable: <service>)` with its preflight record.
  - A listed scenario that skips or does not run fails the job.
  - Deadlines are tech-spec sec. 4.1 step 5. Reaching one is `fail`.

### Scenarios

#### Feature: Cloud accounts are open by credential policy (58.1, M5-TC-47, M5-ENV-1)

- **Scenario Outline:** Real-cloud rows are recorded open and never run
  ```gherkin
  @M5-TC-47 @venue:acceptance @expect:open @cred:none
  Given no "<service>" credential in any store (D-M5-3)
  When step 58.1 is recorded
  Then "<id>" reads "open (credential policy)" and no job attempted it
  And the row is removed from the exit set and "<provider>" is disabled in the M5 enabling table
  And nothing was created in any cloud account

  Examples:
    | id           | service                     | provider           |
    | DH-E-LLM-7   | service:aws-account         | llm.bedrock        |
    | DH-E-LLM-8   | service:gcp-project         | llm.vertex         |
    | DH-E-LLM-9   | service:azure-deployment    | llm.azure-entra    |
  ```

#### Feature: Senders, update check and workspace hand-off (58.2, 58.3, 58.18, M5-TC-48)

- **Scenario Outline:** Sender, update and hand-off rows
  ```gherkin
  @M5-TC-48 @venue:acceptance @run:counted
  Given the step's environment "<env>" with services "<services>" preflighted on "<platforms>"
  When "<id>" runs in step "<step>"
  Then "<then>"
  And cleanup "<cleanup>" restores the before snapshot

  Examples:
    | step  | id                     | env       | services                                                   | platforms                  | then                                                                                                       | cleanup                                   |
    | 58.2  | DH-E-HOST-3            | M5-ENV-2  | tls-proxy                                                  | linux-wsl                  | proxy log holds only model-provider requests; no identity file; every kind off or unavailable; switch shown locked naming DSH_SHARING_OFF | stop proxy, delete CA, capture and home   |
    | 58.2  | DH-E-UISET-2           | M5-ENV-2  | recording-collector, tls-proxy, chromium                   | linux-wsl                  | each kind toggled alone sends only its own records; the off-switch stops all, rows read "stopped by the switch" | stop host and collector, delete files     |
    | 58.2  | DH-E-HUMAN-5           | M5-ENV-2  | vendor-upload-endpoint or recording-collector, tls-proxy   | linux-wsl                  | nothing before consent; preview names collector and count; what arrives equals the preview with the planted value masked | delete capture and home                    |
    | 58.2  | DH-E-ELECTRONUPDATER-1 | M5-ENV-3  | published-release                                          | linux-wsl, windows-host    | check off: no request; on: manifest and signature only, notice names N+1; tampered or foreign-key: no notice | remove feed and test key                  |
    | 58.3  | DH-E-HOST-5            | M5-ENV-7  | chromium, second-machine-browser                           | linux-wsl, windows-host    | listing matches the file system, hidden flagged, large level incomplete; remote browse and create work the same | delete created dirs and home              |
    | 58.3  | DH-E-UISIDE-4          | M5-ENV-7  | chromium, second-machine-browser, host-desktop-apps        | linux-wsl, windows-host    | folder becomes a workspace; file path refused; Windows roots list drives; remote run draws no "open in"      | close apps, delete home                   |
    | 58.3  | DH-E-UICHAT-6          | M5-ENV-7  | chromium (two tabs), recording-collector                   | linux-wsl                  | tab two shows rating and retraction live; endpoint received nothing; downloaded bytes equal the stored object | delete home and downloads                 |
    | 58.18 | DH-E-HOST-10           | M5-ENV-7  | host-desktop-apps, second-machine-browser                  | linux-wsl, windows-host    | each app opens on the workspace with no harness credential in its env; away from the machine no route exists | close apps, delete home                   |
    | 58.18 | DH-E-HOST-12           | M5-ENV-2  | recording-collector, tls-proxy                             | linux-wsl                  | collector holds only declared catalog events with enumerated fields; nothing after opt-out                   | stop collector and proxy, delete file     |
  ```
- **Scenario:** Analytics sends exactly the declared catalog
  ```gherkin
  @DH-E-HOST-12 @M5-TC-48 @proof:service:recording-collector @venue:acceptance @run:counted
  Given DSH_RECORDING_COLLECTOR_URL, DSH_TLS_PROXY_URL with a per-run CA, and analytics on
  When the owner uses the page for one scripted session and then opts out
  Then the set of captured event names equals the declared catalog
  And each record carries only enumerated fields and the five resource attributes
  And the identity file was created at the first accepted record and nothing arrives after opt-out
  ```
- **Scenario:** Public builds still have no update source during acceptance
  ```gherkin
  @DH-E-ELECTRONUPDATER-1 @M5-TC-48 @venue:acceptance @edge
  Given the default public candidate alongside the dsh_testupdatekey candidate
  When "dsh update --check" runs on each
  Then the test-key build reports N+1 from the private feed and the public build prints "no update source" with no request
  And the macOS row reads "not run (macos-return-stage)"
  ```

#### Feature: Runtimes, connectors and workflows (58.4-58.8, M5-TC-49, M5-ENV-4)

- **Scenario Outline:** Installed runtime and server rows
  ```gherkin
  @M5-TC-49 @venue:acceptance @run:counted
  Given "<services>" installed, signed in where needed, and preflighted on "<platforms>"
  When "<id>" runs in step "<step>"
  Then "<then>"
  And the process list after equals the before snapshot (no child left)

  Examples:
    | step | id                     | services                                   | platforms               | then                                                                                                           |
    | 58.4 | DH-E-CONNECT-2         | mcp-confined, language-servers             | linux-wsl, windows-host | confined entries write inside only; opt-out says unconfined; disabled backend gives unavailable; killed host leaves no server |
    | 58.4 | DH-E-CONNECT-4         | language-servers (gopls, TypeScript)       | linux-wsl               | locations correct in both forms; overlapping queries succeed; restart after kill; idle server gone; no project file changed |
    | 58.5 | DH-E-PTC-6             | chromium, model-route-claude-code          | linux-wsl               | call returns a job id while members run; after the kill the run ends cancelled and no process remains          |
    | 58.5 | DH-E-UIWORK-2          | chromium (two tabs), model-route-claude-code | linux-wsl             | each item appears in both tabs; stops record cancelled, killed, cancelled; later token refused                 |
    | 58.6 | DH-E-PYSDK-4           | python-runtime, model-route-claude-code    | linux-wsl               | the Python function ran once and its value is in the answer; a denied call did not run; cancel then resume gives outcome unknown |
    | 58.7 | DH-E-SUBAGENT-4        | acp-agent, chromium                        | linux-wsl               | SDK child is a session in the same home; ACP permission decided in the browser; cancelled run aborted, no process |
    | 58.7 | DH-E-SUBAGENT-5        | claude-code, codex, chromium               | linux-wsl               | both completed with usage and confined: by-product; Codex approval answered in the browser; missing target gives subagent/unavailable |
    | 58.7 | DH-E-ACPSDK-2          | acp-agent                                  | linux-wsl               | denied write returns the fixed permission line; answer returned exactly; cancel aborted; no process remains     |
    | 58.7 | DH-E-CLAUDEAGENTSDK-1  | claude-code                                | linux-wsl               | dontAsk writes nothing; acceptEdits and bypassPermissions write; cancel aborted; no stderr in the result         |
    | 58.7 | DH-E-CODEX-1           | codex                                      | linux-wsl               | schema has every named method; file only where mode and Codex sandbox allow; cancel aborted                      |
    | 58.8 | DH-E-OAR-1             | oar-node                                   | linux-wsl               | completed twice with output.txt equal to input.txt; cancel aborted; no Node gives "bridge unavailable"          |
    | 58.8 | DH-E-XHOOKS-4          | oar-node                                   | linux-wsl               | completed with confined: by-product; cancel aborted; missing Node gives subagent/unavailable; OAR version recorded |
  ```
- **Scenario:** An OAR run is reported outside the sandbox
  ```gherkin
  @DH-E-OAR-1 @M5-TC-49 @proof:service:oar-node @venue:acceptance @run:counted
  Given DSH_NODE naming Node 24+ and DSH_OAR_DIR the released @botiverse/oar
  When a delegation runs through OAR
  Then the transcript and the log say the child ran outside the sandbox and the 1 h cap is in its spec
  And untested OAR runtimes are listed as untested (impl.md F-10)
  ```
- **Scenario:** A runtime that cannot be obtained is dropped, not skipped
  ```gherkin
  @M5-TC-49 @venue:acceptance @edge @expect:dropped
  Given no ACP agent can be installed on the lab machine
  When step 58.7 runs
  Then DH-E-SUBAGENT-4 and DH-E-ACPSDK-2 read "dropped (environment unavailable: acp-agent)" with the preflight record
  And the other 58.7 rows still run
  And the dropped rows do not hold DH-S-58: it can close once every applicable row is passed, while ACP children stay disabled in the enabling table
  ```

#### Feature: Desktop automation (58.9-58.11, M5-TC-50, M5-ENV-5)

- **Scenario Outline:** Browser, computer-use and dictation rows
  ```gherkin
  @M5-TC-50 @venue:acceptance @run:counted
  Given "<services>" preflighted on "<platforms>"
  When "<id>" runs in step "<step>"
  Then "<then>"
  And no browser, driver or recogniser process remains after the host stops

  Examples:
    | step  | id           | services                                       | platforms               | then                                                                                                      |
    | 58.9  | DH-E-MEDIA-4 | chromium                                       | linux-wsl               | public-page calls raise no prompt; password typing refused browser/credential-field; signed-in origin asked once; no download |
    | 58.9  | DH-E-XCUA-2  | chromium                                       | linux-wsl, windows-host | pipe only, no listening TCP port; redirect refused browser/navigation-refused; per-OS exit report after kill |
    | 58.9  | DH-E-XCUA-3  | chromium, node browser server (DSH_NODE)       | linux-wsl               | tool schemas byte-identical to the cdp run; same click and text; one server per session, none after     |
    | 58.10 | DH-E-MEDIA-5 | computer-use-desktop (DSH_CUA_DRIVER)          | windows-host            | wrong path gives computer/unavailable; denied snapshot reaches no server; second process gets computer/busy |
    | 58.10 | DH-E-XCUA-1  | computer-use-desktop (DSH_CUA_DRIVER)          | windows-host            | first start unavailable and starts nothing; app records click, text, chord and scroll; stale token errors |
    | 58.11 | DH-E-XCUA-4  | chromium, speech-recogniser (DSH_SPEECH_COMMAND) | linux-wsl             | transcript inserted at the caret as one undoable edit; nothing sent; no audio file in the home           |
  ```
- **Scenario:** Browser use with nothing but dsh and Chrome
  ```gherkin
  @DH-E-XCUA-2 @M5-TC-50 @proof:service:chromium @venue:acceptance @run:counted
  Given an installed stable Chrome as DSH_BROWSER and a fresh profile
  When a task needs two origins
  Then the website grant is asked once per origin, the task completes and no Chrome process survives the session
  ```
- **Scenario:** macOS-only drivers are not run
  ```gherkin
  @M5-TC-50 @venue:acceptance @edge @expect:not-run
  Given computer-use drivers that exist only for macOS
  When step 58.10 is recorded
  Then their rows read "not run (macos-return-stage)" and computer use stays disabled on macOS in the enabling table
  ```

#### Feature: Hooks, deliveries and terminals (58.12-58.14, M5-TC-51, M5-ENV-6)

- **Scenario Outline:** Hook, review, delivery and terminal rows
  ```gherkin
  @M5-TC-51 @venue:acceptance @run:counted
  Given "<services>" preflighted on "<platforms>"
  When "<id>" runs in step "<step>"
  Then "<then>"

  Examples:
    | step  | id            | services                                                   | platforms               | then                                                                                                   |
    | 58.13 | DH-E-XHOOKS-3 | github-delivery-repo, webhook tunnel (DSH_WEBHOOK_TUNNEL_URL) | linux-wsl            | GitHub shows 202 twice; exactly one session with source webhook; title only in the labelled data block; altered copy gets 401 |
    | 58.14 | DH-E-XHOOKS-5 | chromium, replay model                                      | linux-wsl, windows-host | typed input gives person control; model send fails terminal/person-control; close reports released; shell history unchanged |
  ```
- **Scenario Outline:** Real hook scripts gate a real model
  ```gherkin
  @DH-E-XHOOKS-1 @M5-TC-51 @proof:service:model-route-claude-code @venue:acceptance @run:counted @cred:signed-in-route @platform:<platform>
  Given the headless profile with x.hooks on a scratch home, trusted hook scripts created by the scenario, and the route preflight's one tiny completion passed
  And an untrusted project hook file in the workspace
  When DH-E-XHOOKS-1 runs on "<platform>"
  Then the harmless hook command runs
  And the PreToolUse exit-2 hook denies the marked call
  And the UserPromptSubmit context appears in the first model request
  And Stop blocks exactly maxStopContinuations times and the session then ends
  And the sleeping hook times out, its call is denied, and neither the hook nor its child is still running
  And the untrusted project hook file runs nothing

  Examples:
    | platform     |
    | linux-wsl    |
    | windows-host |
  ```
- **Scenario:** Auto review attended and unattended, and a multi-round loop
  ```gherkin
  @DH-E-XHOOKS-2 @M5-TC-51 @proof:service:model-route-claude-code @proof:service:chromium @venue:acceptance @run:counted @cred:signed-in-route
  Given the signed-in route preflighted, Chrome passing browser.Require, and a loopback recording server started by the scenario
  When the session runs attended in the browser with approval auto
  Then every tool call has exactly one autoreview/requested before it and one autoreview/decided after it
  And the older-file delete is asked, then denied
  When the session runs unattended headless with approval never
  Then the rejected call ends autoreview/denied and the recording server received zero requests
  When the person requests a ralph run with maxRounds 3
  Then it ends "complete" or "budget-limited", and either outcome passes
  And evidence/DH-S-58.md records that outcome, the last report and the number of rounds started
  And each round is a fresh child whose first request carries no parent conversation
  When a scheduled, non-human caller requests ralph
  Then the guard denies it
  And any other loop outcome, a round that inherits parent conversation, or an allowed non-human call fails the scenario
  And the recording server is stopped by the scenario
  ```
- **Scenario:** A real GitHub delivery starts one unattended session
  ```gherkin
  @DH-E-XHOOKS-3 @M5-TC-51 @proof:service:github-delivery-repo @venue:acceptance @run:counted @edge
  Given DSH_GITHUB_DELIVERY_REPO whose webhook targets DSH_WEBHOOK_TUNNEL_URL with the secret from DSH_WEBHOOK_SECRET
  When a push is made and the delivery is redelivered from GitHub
  Then exactly one session starts and the redelivery is recorded as a duplicate
  And a write the model attempts ends approval/unavailable and the UI URL gets 404 on the ingress port
  And cleanup removes the webhook and the tunnel
  ```
- **Scenario:** The macOS third of XHOOKS-1 is not run
  ```gherkin
  @DH-E-XHOOKS-1 @M5-TC-51 @venue:acceptance @edge @expect:not-run
  Given impl.md's "three systems" and no macOS runner
  When step 58.12 is recorded
  Then the macOS row reads "not run (macos-return-stage)"
  ```

#### Feature: Inspector, sharing, translation and small tools (58.15-58.19, M5-TC-52)

- **Scenario Outline:** Inspector, share, translation, title and small-tool rows
  ```gherkin
  @M5-TC-52 @venue:acceptance @run:counted
  Given "<services>" preflighted on "<platforms>"
  When "<id>" runs in step "<step>"
  Then "<then>"

  Examples:
    | step  | id              | services                                       | platforms               | then                                                                                              |
    | 58.15 | DH-E-XINSPECT-1 | chromium, model-route-claude-code              | linux-wsl               | tree row leaves live; request listed with timing, key nowhere in the page; profile readable; log shows every seq once |
    | 58.15 | DH-E-XINSPECT-2 | model-route-claude-code, tls-proxy             | linux-wsl               | tree and progress strip, no todo_write; tree restored after kill; report-request logged before its attempt |
    | 58.15 | DH-E-XINSPECT-3 | model-route-claude-code                        | linux-wsl               | session_search names A's two sessions, not B's; reading B by id fails like an unknown id          |
    | 58.16 | DH-E-XSHARE-1   | chromium, second-machine-browser               | linux-wsl               | viewer sees banner and transcript live, no composer; approval card without buttons; secret masked  |
    | 58.16 | DH-E-XSHARE-2   | chromium, second-machine-browser               | linux-wsl               | expiry ends the stream; restart refuses the cookie with audit HostStopped; disabling gives 404     |
    | 58.17 | DH-E-XMISC-1    | model-route-claude-code, tls-proxy             | linux-wsl               | one request per paragraph; each translation/request precedes its outcome; no assistant/message changed |
    | 58.17 | DH-E-XMISC-2    | web-translation-endpoints, tls-proxy           | linux-wsl               | nothing until chosen; one POST per paragraph to the chosen endpoint; nothing after the off-switch  |
    | 58.17 | DH-E-XMISC-3    | model-route-claude-code                        | linux-wsl               | generated title replaces the fallback; outgrown title replaced; no request after a rename          |
    | 58.17 | DH-E-XMISC-4    | model-route-claude-code, chromium              | linux-wsl               | model names the feature and where to enable it, changes no configuration; only the owner switches it on |
    | 58.19 | DH-E-CONTEXT-6  | tmux                                           | linux-wsl               | one reading naming the pane; none outside tmux; one new reading after a pane change               |
    | 58.19 | DH-E-MEDIA-6    | libreoffice (DSH_SOFFICE)                      | linux-wsl               | one image of the range's pixel size; workbook unchanged; bad range refused, no soffice remains    |
  ```
- **Scenario:** A web translation provider that refuses is dropped per provider
  ```gherkin
  @DH-E-XMISC-2 @M5-TC-52 @proof:service:web-translation-endpoints @venue:acceptance @edge @expect:dropped
  Given the Bing endpoint reachable and the Google endpoint refusing or unreachable
  When step 58.17 runs XMISC-2
  Then the Bing steps pass or fail on their own evidence
  And the Google steps read "dropped (environment unavailable: web-translation-endpoints)" with the preflight record
  ```
- **Scenario:** Vendor search is open by credential policy
  ```gherkin
  @DH-E-CONNECT-8 @M5-TC-52 @venue:acceptance @expect:open
  Given no service:vendor-key (D-M5-3)
  When step 58.19 is recorded
  Then DH-E-CONNECT-8 reads "open (credential policy)" and is not attempted
  And the vendor search stays proven by the loopback fake only (M5-TC-05)
  ```
- **Scenario:** tmux has no Windows row
  ```gherkin
  @DH-E-CONTEXT-6 @M5-TC-52 @venue:acceptance @edge @expect:not-run
  Given the register platform for CONTEXT-6 is Linux
  When step 58.19 is recorded
  Then the Windows row reads "not run" per the register platform and the wsl row carries the evidence
  ```

#### Feature: Run discipline across every step (M5-TC-47..M5-TC-52)

- **Scenario:** A rehearsal fills no row
  ```gherkin
  @M5-TC-47 @venue:acceptance @run:rehearsal @edge
  Given harness-gate entry --stage DH-S-58 refuses because DH-S-48 is open
  When any 58.x step runs
  Then a rehearsal record is written and DH-S-58.md gains no counted row
  ```
- **Scenario:** A failed cleanup fails the row and keeps the evidence
  ```gherkin
  @M5-TC-49 @venue:acceptance @edge
  Given a scenario whose cleanup finds a surviving child process
  When the row is recorded
  Then it reads fail
  And the scratch home, fatal report, process list and session exports are kept
  And the baseline is restored by the environment's own means
  ```
- **Scenario:** No secret shape reaches the evidence tree
  ```gherkin
  @M5-TC-47 @venue:acceptance @edge
  Given every 58.x record committed
  When the evidence lint scans docs/stories/harness-DSH-M5/evidence/
  Then no token, key or cookie shape is found and no record names a literal host credential
  ```

# Phase 16: DH-S-58 Closure and the M5 Enabling Table

Implementation-plan Stage 11.7, with the record checks of Stage 11.1. C238
(`tools/harness-gate/closure`) reads:

- the guarded records `evidence/DH-S-50.md`, `-52`, `-54` and `-56`;
- the acceptance record `evidence/DH-S-58.md`;
- the acceptance index and the M5 enabling table (tech-spec sec. 4.4).

No real environment is touched. The phase has two parts:

- **Gate scenarios** (`@venue:gate`). These are required on every push. They run against
  **committed fixture trees** with fixed expected results, so they pass or fail the same
  way before and after the real evidence exists.
- **Closure checks** (`@venue:closure`). These are the same commands run once against
  the real committed records, as the closing step of Stage 11.7, after Phase 15 has
  written `evidence/DH-S-58.md`. Their output is recorded in the evidence. They are not
  gate rows, because their input does not exist until DH-S-48 closes (D-M5-1).

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/m5-dhs58-closure-enabling-table/docker-compose.yml`
  (added by implementation-plan Stage 11.7). Services:
  - `scratch-init`: a one-shot container that creates and owns the `scratch` named
    volume;
  - `harness-gate-tests`: the pinned `golang:1.27` image, with the repository mounted
    read-only, `GOWORK=off` and `DSH_E2E_SCRATCH=/scratch`. It runs
    `go -C tools/harness-gate test -count=1 ./closure/... ./acceptance/...`.

  Run it with `docker compose run --rm scratch-init`, then
  `docker compose run --rm harness-gate-tests`, then `docker compose down -v`. This is
  the env-var-set path only. The gate never uses docker.
- **Local**:
  - `$env:GOWORK='off'; go -C tools/harness-gate test -count=1 ./closure/... ./acceptance/...`.
  - One fixture by hand:
    `GOWORK=off go -C tools/harness-gate run . close --story harness:DSH-M5 --stage DH-S-58 --root closure/testdata/m5-closure/complete`.
  - The closure checks, on a checkout that holds the real records (Stage 11.7 only):
    1. `GOWORK=off go -C tools/harness-gate run . records --story harness:DSH-M5`
    2. `... ready --story harness:DSH-M5 --stage DH-S-58`
    3. `... close --story harness:DSH-M5 --stage DH-S-58`
- **CI runner**:
  - Gate path: GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
    `.github/workflows/ci.yml`. It is required.
  - Compose path: GitHub-hosted `ubuntu-latest` (docker preinstalled), job
    `harness-compose` of the proposed `.github/workflows/e2e-m5-dhs58-closure-enabling-table.yml`.
    It is non-gating, as in M1's `e2e-sqlite-store-leases-and-recovery.yml`.
- **Secrets**: none.
- **Pre-test bootstrap**: none.
- **Gate provisioning**:
  - **Selector.** With `DSH_E2E_SCRATCH` unset (the gate), every fixture is copied into
    `t.TempDir()` and the CLI runs in-process through the subcommand entry point. When it
    is set (compose), the same copies go under the mounted volume. No docker, no network,
    no skip.
  - **Unit-level checks.** The shape and cross-check scenarios build records in memory
    (`in-process`).
  - **Fixture trees.** They are committed under
    `tools/harness-gate/closure/testdata/m5-closure/` (`service:repo-files`, read-only).
    Each tree is a full root: `docs/stories/harness-DSH-M4/evidence/DH-S-48.md`, the M5
    evidence records, the enabling table and `test/harness/acceptance-index.yaml`. They
    are kept apart from the Stage 1.1 entry fixtures under `closure/testdata/m5/`.

    | Tree | Content | Fixed expected result |
    | --- | --- | --- |
    | `complete` | DH-S-48 closed. The four batches are counted with 5, 4, 5 and 1 rows: `DH-E-STORE-4` `open (credential policy)`, the ELECTRONUPDATER-2 macOS third `not run`, `DH-E-WEBAPP-3` `dropped` with its preflight link, and every other row `passed`. H-15..H-20 are struck or withdrawn. `DH-S-58.md` has 46 rows, with LLM-7/8/9 and CONNECT-8 `open`, the five macOS halves `not run`, and the rest `passed`. The enabling table agrees | `records`, `entry --stage DH-S-58`, `ready` and `close` all exit 0, and the obligations check reports an empty register |
    | `batch-fail` | `complete`, but `DH-E-EXT-3` in `DH-S-52.md` reads `fail` | `entry --stage DH-S-58` exits 1 naming `DH-E-EXT-3` and batch 52.14 |
    | `held-open` | `complete`, but H-17 is neither struck nor withdrawn | `records` exits 1 naming H-17 |
    | `dhs58-45-rows` | `complete`, but `DH-E-XMISC-4` is missing from `DH-S-58.md` | `close --stage DH-S-58` exits 1 naming `DH-E-XMISC-4` |
    | `enabled-not-passed` | `complete`, but computer use is `enabled` on `windows` while `DH-E-XCUA-1` reads `dropped` | the enabling-table cross-check exits 1 naming the feature, the platform and `DH-E-XCUA-1` |

### Scenarios

#### Feature: Counted guarded batches are complete (Stage 11.1 rule, fixtures)

- **Scenario:** A complete fixture passes the records and entry checks
  ```gherkin
  @M5-TC-58 @proof:service:repo-files @venue:gate
  Given the committed fixture tree closure/testdata/m5-closure/complete
  When "harness-gate records --story harness:DSH-M5 --root <fixture>" and then "entry --story harness:DSH-M5 --stage DH-S-58 --root <fixture>" run
  Then both exit 0
  And the batches read counted with 5, 4, 5 and 1 rows
  And the open STORE-4 row, the macOS not-run third and the dropped WEBAPP-3 row are accepted as excluded outcomes, each with its reason
  ```
- **Scenario:** A failed guarded row keeps the DH-S-58 entry shut
  ```gherkin
  @M5-TC-58 @proof:service:repo-files @venue:gate @edge
  Given the committed fixture tree closure/testdata/m5-closure/batch-fail
  When "harness-gate entry --story harness:DSH-M5 --stage DH-S-58 --root <fixture>" runs
  Then it exits 1 naming DH-E-EXT-3 and batch 52.14 as incomplete
  ```
- **Scenario Outline:** The held-open register
  ```gherkin
  @M5-TC-58 @proof:service:repo-files @venue:gate
  Given the committed fixture tree "<tree>"
  When the obligations check runs through "harness-gate records --story harness:DSH-M5 --root <fixture>"
  Then it "<result>"

  Examples:
    | tree      | result                                                         |
    | complete  | exits 0: H-15..H-20 are each struck or withdrawn, register empty |
    | held-open | exits 1 naming H-17                                            |
  ```
- **Scenario:** Cleanup is proven per batch
  ```gherkin
  @M5-TC-58 @proof:golden @venue:gate @edge
  Given each counted record of the complete fixture, and a copy of one with its after-listing removed and one holding a token-shaped string
  When the evidence lint runs
  Then the complete records pass
  And the copy without an after-listing fails the cleanup rule and the token copy fails the secret-shape rule
  ```

#### Feature: DH-S-58 record shape and closure (Stage 11.7, fixtures)

- **Scenario:** The shape check names every defect
  ```gherkin
  @M5-TC-58 @proof:in-process @venue:gate @edge
  Given in-memory DH-S-58 records with 45 scenarios, one dropped outcome lacking a preflight link, and "DH-E-XCUA-1 open (credential policy)"
  When dhs58 validation runs
  Then it reports the missing scenario, the missing preflight and the disallowed open outcome
  ```
- **Scenario Outline:** Only the policy-fixed rows may be open or not run
  ```gherkin
  @M5-TC-58 @proof:in-process @venue:gate @edge
  Given an in-memory record where "<id>" reads "<outcome>"
  When dhs58 validation runs
  Then it "<verdict>"

  Examples:
    | id                     | outcome                          | verdict                       |
    | DH-E-LLM-7             | open (credential policy)         | accepts the row               |
    | DH-E-CONNECT-8         | open (credential policy)         | accepts the row               |
    | DH-E-HOST-12           | open (credential policy)         | refuses the row               |
    | DH-E-HOST-10 (macOS)   | not run (macos-return-stage)     | accepts the row               |
    | DH-E-XHOOKS-3          | skip                             | refuses: skip is not an outcome |
  ```
- **Scenario Outline:** ready and close on the fixture trees
  ```gherkin
  @M5-TC-58 @proof:service:repo-files @venue:gate
  Given the committed fixture tree "<tree>"
  When "harness-gate ready --story harness:DSH-M5 --stage DH-S-58 --root <fixture>" and then "close ... --root <fixture>" run
  Then "<result>"

  Examples:
    | tree          | result                                                                 |
    | complete      | both exit 0 and the record lists 46 scenarios with their outcomes      |
    | dhs58-45-rows | close exits 1 naming DH-E-XMISC-4 as having no outcome                 |
  ```
- **Scenario:** At most 56 of the 61 M5 scenarios can pass
  ```gherkin
  @M5-TC-58 @proof:in-process @venue:gate @edge
  Given the 15 guarded and 46 DH-S-58 rows and the five credential-policy rows (LLM-7, LLM-8, LLM-9, STORE-4, CONNECT-8)
  When the exit set is computed
  Then it holds at most 56 passable rows and the five open rows are excluded with reason "credential policy"
  ```

#### Feature: The M5 enabling table agrees with the outcomes (fixtures)

- **Scenario Outline:** No feature is enabled where a scenario did not pass
  ```gherkin
  @M5-TC-58 @proof:golden @venue:gate
  Given the enabling table and DH-S-58 record of the fixture tree "<tree>"
  When the cross-check runs
  Then "<result>"

  Examples:
    | tree               | result                                                                     |
    | complete           | it passes; every enabled feature has only passed rows on that platform     |
    | enabled-not-passed | it fails naming computer use, windows and DH-E-XCUA-1                      |
  ```
- **Scenario:** A dropped environment disables its feature
  ```gherkin
  @M5-TC-58 @proof:in-process @venue:gate @edge
  Given an in-memory record with DH-E-XCUA-1 dropped (environment unavailable: computer-use-desktop)
  When the enabling table is derived
  Then computer use reads disabled on every platform, with the dropped reason linked
  ```

#### Feature: Closure checks on the real records (Stage 11.7 closing step)

These run once, after Phase 15, against the real committed records. They are not gate
rows: before DH-S-48 closes the inputs do not exist, and the gate scenarios above already
fix the behaviour on fixtures.

- **Scenario:** The real counted batches and register
  ```gherkin
  @M5-TC-58 @proof:service:repo-files @venue:closure
  Given the committed evidence/DH-S-50.md, -52, -54 and -56 records
  When "harness-gate records --story harness:DSH-M5" and then "entry --story harness:DSH-M5 --stage DH-S-58" run
  Then both exit 0, each batch reads counted with 5, 4, 5 and 1 rows, and the register is empty
  And both outputs are copied into evidence/DH-S-58.md
  ```
- **Scenario:** The real DH-S-58 record closes
  ```gherkin
  @M5-TC-58 @proof:service:repo-files @venue:closure
  Given the committed evidence/DH-S-58.md, acceptance index and enabling table
  When "harness-gate ready --stage DH-S-58" and then "close --stage DH-S-58" run
  Then both exit 0, the record lists 46 scenarios with their outcomes, and the enabling-table cross-check passes
  ```

# Phase 17: Known Limits and Milestone M5

Implementation-plan Phase 12, Stages 12.1-12.6 (impl.md DH-S-59).

| Row | Deliverables |
| --- | --- |
| M5-TC-53 | The known-limits selector and exit table for the K2 set: 56 platform-limit + 148 scope-boundary = 204 unit ids |
| M5-TC-54 | The second-toolchain run (TEC-4a): generated pages equal committed ones, and every K2 id is an anchor in the built site |
| M5-TC-55 | The surface texts the pages promise (host, UI, experimental areas) and `TestPlannedFeaturesAreNotShipped` |

The milestone check closes M5 only when every stage DH-S-49..59 is closed. The ledger
stays untouched.

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/m5-known-limits-milestone/docker-compose.yml`, added with this phase's
  first stage and modelled on M1's `tests/e2e/sqlite-store-leases-and-recovery/docker-compose.yml`.
  Services:
  - `scratch-init`: a one-shot container that creates and owns the `scratch` named volume;
  - `harness-gate-tests`: the pinned `golang:1.27` image, with the repository mounted
    read-only, a `go-cache` volume, `GOWORK=off` and `DSH_E2E_SCRATCH=/scratch`. It runs this
    phase's Local test commands.

  Run it with `docker compose run --rm scratch-init`, then `docker compose run --rm harness-gate-tests`,
  then `docker compose down -v`. This is the env-var-set path only; the gate never
  uses docker.
- **Local**:
  - `$env:GOWORK='off'; go -C tools/harness-trace test -count=1 ./...` and
    `go -C tools/harness-gate test -count=1 ./...`.
  - Then the TEC-4a recipe, in PowerShell or bash on the lane:
    1. `git archive HEAD docs website src/sdk/protocol/REFERENCE.md | tar -x -C $R`
       (`$R` = the absolute path of a new temp dir; the same `$R` is passed as `-repo`
       to steps 2 and 5, so no step falls back to the live checkout).
    2. `go -C tools/harness-trace run . limits -repo $R` then
       `go -C tools/harness-trace run . limits -repo $R -check`.
    3. `git diff --no-index --exit-code $R/docs/harness/limits docs/harness/limits`.
    4. `go -C tools/hugo tool hugo --source $R/website --destination $R/public --panicOnWarning`.
    5. `go -C tools/harness-trace run . limits -repo $R -check -site $R/public`.
  - `go -C src/harness test -count=1 ./internal/ui/... -run 'OldBrowser|SurfaceText'`.
  - `TestPlannedFeaturesAreNotShipped` runs in `tools/harness-trace` (the first
    command above): `go -C tools/harness-trace test -count=1 -run TestPlannedFeaturesAreNotShipped .`.
- **CI runner**:
  - Compose path: GitHub-hosted `ubuntu-latest` (docker preinstalled), job
    `harness-compose` of the proposed `.github/workflows/e2e-m5-known-limits-milestone.yml`. It is
    non-gating, as M1's `e2e-sqlite-store-leases-and-recovery.yml` is.
  - GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
    `.github/workflows/ci.yml`.
  - Proposed `.github/workflows/e2e-m5-known-limits-milestone.yml` runs the TEC-4a
    recipe on `ubuntu-latest`.
- **Secrets**: none.
- **Pre-test bootstrap**: none.
- **Gate provisioning**:
  - **Selector.** `DSH_E2E_SCRATCH` (proposed M5) decides the path. Unset (Forge's gate, the lanes and the
    hosted `harness` job): every dependency below is provisioned in-process under
    `t.TempDir()`. There is no docker and no pre-provisioned service, and these
    scenarios are required, never skipped. Set (the compose job): the same tests put
    their homes and scratch trees on the `scratch` volume at `/scratch`. Nothing else changes.
  - **Selector and matcher.** `limitSet` and `missingUnits` run on in-memory rows
    (in-process).
  - **Ledger.** `docs/harness/trace/ledger.jsonl` and `trace/fragments/K2.jsonl` are read
    from the checkout (`service:repo-files`, read-only).
  - **Temp root.** `$R` is `t.TempDir()` (`service:tempfs`), filled by `git archive`
    (`service:git`).
  - **Hugo.** It comes from the pinned `tools/hugo` module through `go tool`
    (`service:hugo-build`). It is compiled by the lane's Go, so nothing is installed and
    no docker is used.
  - Nothing is skipped.

### Scenarios

#### Feature: The K2 known-limits set (M5-TC-53)

- **Scenario:** The selector counts 204
  ```gherkin
  @M5-TC-53 @proof:in-process @venue:gate
  Given in-memory ledger rows with 56 platform-limit and 148 scope-boundary rows at DH-S-59, plus unrelated rows
  When limitSet(rows, "DH-S-59") runs
  Then it returns 204 rows split 56 and 148 and none of the unrelated rows
  ```
- **Scenario:** The K2 set is read from the real ledger
  ```gherkin
  @M5-TC-53 @proof:service:repo-files @venue:gate
  Given the checkout's docs/harness/trace/ledger.jsonl and trace/fragments/K2.jsonl
  When loadPublicationSet builds the DH-S-59 set through "harness-trace limits -repo <checkout>"
  Then it holds 204 unit ids
  ```
- **Scenario:** DH-S-47 pages are unchanged
  ```gherkin
  @M5-TC-53 @proof:golden @venue:gate @edge
  Given the committed docs/harness/limits/ pages of DH-S-47
  When the generator runs for DH-S-47 into a temp root
  Then the output is byte-identical to the committed pages
  ```
- **Scenario:** The exit table is complete and equals the selection
  ```gherkin
  @M5-TC-53 @proof:golden @venue:gate
  Given the committed evidence/DH-S-59.md and the ledger
  When TestCommittedExitTableIsComplete runs and the selector output is compared with the table
  Then the table's unit ids equal the 204 DH-S-59 ids and the two are byte-identical
  ```

#### Feature: The second-toolchain run (M5-TC-54)

- **Scenario:** Generated pages equal the committed pages
  ```gherkin
  @M5-TC-54 @proof:service:go-toolchain @venue:gate
  Given a temp root $R from "git archive HEAD docs website src/sdk/protocol/REFERENCE.md"
  When "harness-trace limits -repo $R" and then "limits -repo $R -check" run
  Then "git diff --no-index --exit-code $R/docs/harness/limits docs/harness/limits" exits 0
  ```
- **Scenario:** Every K2 id is an anchor in the built site
  ```gherkin
  @M5-TC-54 @proof:service:hugo-build @venue:gate
  Given the pinned Hugo building $R/website into $R/public with --panicOnWarning
  When "harness-trace limits -repo $R -check -site $R/public" runs with the same absolute $R
  Then it exits 0 with no missing unit id
  ```
- **Scenario:** The anchor matcher names a missing id
  ```gherkin
  @M5-TC-54 @proof:in-process @venue:gate @edge
  Given three unit ids and in-memory pages where one id lacks an anchor
  When missingUnits runs
  Then it returns exactly that id
  ```

#### Feature: Surface texts and pages per area (M5-TC-55)

- **Scenario Outline:** Each area's pages match the set
  ```gherkin
  @M5-TC-55 @proof:service:repo-files @venue:gate
  Given the committed "<area>" pages
  When "harness-trace limits -check -steps <steps>" runs
  Then every row of those steps is on its page with its decision anchor

  Examples:
    | area         | steps         |
    | host         | 59.1..59.5    |
    | UI           | 59.6..59.9    |
    | experimental | 59.10..59.14  |
  ```
- **Scenario:** Each named surface has a test that asserts its text
  ```gherkin
  @M5-TC-55 @proof:service:repo-files @venue:gate
  Given every host-area row naming a product surface
  When TestExitTableSurfaceNamesAnExistingTest runs
  Then each named test exists and asserts the row's text
  ```
- **Scenario:** Provider missing-text surfaces match their page
  ```gherkin
  @M5-TC-55 @proof:in-process @venue:gate
  Given the browser, computer and speech providers with nothing installed
  When each reports status
  Then the text equals the row's surface text on the 59.10 page
  ```
- **Scenario:** An older browser sees the banner
  ```gherkin
  @M5-TC-55 @proof:golden @venue:gate @edge
  Given a request whose user agent is below the minimum
  When the shell page renders
  Then it equals testdata/old_browser_banner.golden naming the minimum version
  ```
- **Scenario:** Every planned-feature mark has been removed by its creating step
  ```gherkin
  @M5-TC-55 @proof:service:repo-files @venue:gate
  Given the lane checkout and the limitPlanned list in tools/harness-trace/limits.go
  When TestPlannedFeaturesAreNotShipped runs in tools/harness-trace
  Then for each remaining mark it checks that the mark's package Dir does not exist in the repository, that the mark matches a row of the committed set, and that the row's area specification still lists the deliverable as "**Priority.** P2" and names the package
  And at S59 the list is empty, because Stages 2.4, 3.1, 3.5, 5.1, 5.2, 5.4, 5.5 and 6.1 each removed their marks in the commit that created the package (M5-C-9, architecture R-11)
  ```
- **Scenario:** A package that lands with its mark still present turns the gate red
  ```gherkin
  @M5-TC-55 @proof:service:repo-files @venue:gate @edge
  Given a change that creates a package listed as a limitPlanned Dir (for example the acp child package of Stage 5.1) but leaves its mark in limits.go
  When TestPlannedFeaturesAreNotShipped runs on that change's checkout (repoConfig is the repository root, not a fixture)
  Then it fails with "<Dir> ships; drop its planned mark for <unit>" and the lane is red until the mark is removed in the same change (architecture R-11)
  ```

#### Feature: Milestone M5

- **Scenario:** The milestone is refused while a stage is open
  ```gherkin
  @M5-TC-55 @proof:in-process @venue:gate @edge
  Given in-memory records where DH-S-58 is closed and DH-S-59 is open
  When the milestone check runs
  Then M5 is refused naming DH-S-59
  ```
- **Scenario:** The milestone closes and leaves the ledger untouched
  ```gherkin
  @M5-TC-55 @proof:service:repo-files @venue:gate
  Given the committed M5 evidence records, the enabling table and docs/harness/trace/ledger.jsonl
  When "GOWORK=off go -C tools/harness-gate run . milestone --story harness:DSH-M5" runs
  Then it exits 0
  And every excluded outcome is found in stage evidence and as a disabled enabling-table row
  And "git diff --exit-code docs/harness/trace/ledger.jsonl" exits 0
  ```

# Appendix: Traceability of the 61 Real-Environment Scenarios

The 15 guarded and 46 DH-S-58 scenarios, the phase that runs each one, and the gate phase whose in-process scenarios prove
the same deliverable without the real environment.

| Scenario | Batch / step | Real-run phase | Gate phase | Expected outside pass/fail |
| --- | --- | --- | --- | --- |
| STORE-3 | 50.9 | 4 | 3 | `dropped` if no upstream root |
| STORE-4 | 50.9 | 4 | 3 | `open (credential policy)` |
| VIEW-4 | 50.9 | 4 | 3 | -- |
| ELECTRONUPDATER-2 | 50.9 | 4 | 3 | macOS `not run` |
| WEBAPP-3 | 50.9 | 4 | 3 | `dropped` if no second machine |
| BOOT-5, EXT-3 | 52.14 | 7 | 6 | -- |
| CONNECT-3, UISET-5 | 52.14 | 7 | 6 | `dropped` if no hosted service |
| XFORGE-1, -2 | 54.7 | 10 | 9 | macOS `not run` |
| XFORGE-3 | 54.7 | 10 | 9 | `dropped` if no code-host account |
| XFORGE-4 | 54.7 | 10 | 9 | -- |
| SUBAGENT-7 | 54.7 | 10 | 9, 6 | -- |
| XINSPECT-4 | 56.10 | 13 | 12 | `dropped` if no export |
| LLM-7, -8, -9 | 58.1 | 15 | 5 | `open (credential policy)` |
| HOST-3, UISET-2, HUMAN-5 | 58.2 | 15 | 3 | -- |
| ELECTRONUPDATER-1 | 58.2 | 15 | 3 | macOS `not run` |
| HOST-5, UISIDE-4, UICHAT-6 | 58.3 | 15 | 3 | -- |
| CONNECT-2, -4 | 58.4 | 15 | 6 | CONNECT-2 macOS `not run` |
| PTC-6, UIWORK-2 | 58.5 | 15 | 6 | -- |
| PYSDK-4 | 58.6 | 15 | 6 | -- |
| SUBAGENT-4, -5, ACPSDK-2, CLAUDEAGENTSDK-1, CODEX-1 | 58.7 | 15 | 6 | `dropped` per missing runtime |
| OAR-1, XHOOKS-4 | 58.8 | 15 | 11 | -- |
| MEDIA-4, XCUA-2, -3 | 58.9 | 15 | 8 | XCUA-2 macOS `not run` |
| MEDIA-5, XCUA-1 | 58.10 | 15 | 8 | macOS-only drivers `not run`; `dropped` if no desktop |
| XCUA-4 | 58.11 | 15 | 8 | -- |
| XHOOKS-1, -2 | 58.12 | 15 | 11 | XHOOKS-1 macOS `not run` |
| XHOOKS-3 | 58.13 | 15 | 11 | `dropped` if no delivery repo |
| XHOOKS-5 | 58.14 | 15 | 11 | -- |
| XINSPECT-1, -2, -3 | 58.15 | 15 | 12 | -- |
| XSHARE-1, -2 | 58.16 | 15 | 14 | `dropped` if no second machine |
| XMISC-1..4 | 58.17 | 15 | 14 | XMISC-2 `dropped` per refusing provider |
| HOST-10, HOST-12 | 58.18 | 15 | 3 | HOST-10 macOS `not run` |
| CONTEXT-6, CONNECT-8, MEDIA-6 | 58.19 | 15 | 2 | CONNECT-8 `open (credential policy)` |
