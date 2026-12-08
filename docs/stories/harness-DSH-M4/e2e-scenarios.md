---
story: harness:DSH-M4
title: dsh M4 -- parity on the main paths, first public release
artifact: e2e-scenarios
milestone: M4
impl-stages: DH-S-23 .. DH-S-48
follows: harness:DSH-M1 (and the M3 exit, DH-S-22 step 22.12)
story-points: 13
siblings:
  - docs/stories/harness-DSH-M4/architecture.md
  - docs/stories/harness-DSH-M4/tech-spec.md
  - docs/stories/harness-DSH-M4/implementation-plan.md
---

# E2E Scenarios -- harness:DSH-M4

## About this document

The operator's prompt for this story is: clone the DeepSeek harness from the context in
`docs/harness`, follow `docs/harness/impl.md`, and deliver milestone M4 of dsh, impl.md
stages DH-S-23 to DH-S-48, with `docs/stories/harness-DSH-M4/tech-spec.md` as the
technical specification. M4 is "parity on the main paths and the first public release":
core session and context parity, jobs, terminals and execution worlds, delegation,
connectors and plugins, the browser UI at parity, a signed Windows release on GitHub
Releases, and three acceptance stages on real systems (DH-S-32, DH-S-39, DH-S-48).

This file is what QA runs. It does not restate the design (architecture.md), the
decisions (tech-spec.md D-1..D-7) or the step order (implementation-plan.md); it turns
them into Given/When/Then scenarios, grouped by phase, each with a `### Setup` that
says where and how the phase runs. Phase numbers here are e2e phases; each phase
header names the implementation-plan phase and stages it covers.

| Plan input | Where it binds in this file |
| --- | --- |
| tech-spec D-1 (acceptance waits for M3 step 22.12) | Phase 1 entry scenarios; every acceptance and guarded Setup's bootstrap |
| tech-spec D-2 (macOS rows `not run (macos-return-stage)`) | Conventions "Result vocabulary"; every acceptance Examples table |
| tech-spec D-3 (owner run-time key only for DH-S-32/39) | Conventions "Credential column"; Phases 8 and 11 Setup |
| tech-spec D-4, D-5 (GitHub Releases + Pages, signed Windows, wheel as asset) | Phases 11, 14 and 15 |
| tech-spec D-6 (slices SL-1 S23-32, SL-2 S33-39, SL-3 S40-48) | Phase/venue table below |
| tech-spec D-7 (vendor debt as DH-S-47 rows) | Phase 14 known-limits scenarios |
| architecture TEC-1..TEC-5, TC-01..TC-58 | `@TC-xx` tags; Gate provisioning bullets |
| impl.md `DH-E-*` scenario text (docs/harness/areas, docs/harness/libs) | Every `@DH-E-*` scenario |

## Phases and venues

The implementation plan has ten phases. Where a plan phase mixes venues (gate tests on
the hosted runners and guarded or acceptance runs on lab machines), it is split into a
gate e2e phase and a lab e2e phase, following the M3 precedent.

| E2E phase | Plan phase / stages | impl.md | Slice | Setup type | Venue |
| --- | --- | --- | --- | --- | --- |
| 1 Entry and gate scaffolding | P1 / 1.1-1.2 | (M4 entry) | - | compose | gate |
| 2 Core session and context parity | P2 / 2.1-2.8 | DH-S-23..25 | SL-1 | compose | gate |
| 3 Guarded storage (23.14) | P2 / 2.5 | DH-S-23 | SL-1 | lab-bare-metal | guarded |
| 4 Jobs, terminals, worlds | P3 / 3.1-3.6 | DH-S-26..28 | SL-1 | compose | gate |
| 5 Guarded worlds (27.8, 27.9, 28.3) | P3 / 3.5-3.6 | DH-S-27..28 | SL-1 | lab-bare-metal | guarded |
| 6 Delegation, schedules, workflows | P4 / 4.1-4.5 | DH-S-29..31 | SL-1 | compose | gate |
| 7 Guarded jobs delivery (30.8) | P4 / 4.4 | DH-S-30 | SL-1 | lab-bare-metal | guarded |
| 8 Core acceptance on Linux | P5 / 5.1-5.4 | DH-S-32 | SL-1 | lab-bare-metal | acceptance |
| 9 Connectors, plugins, credentials, operations | P6 / 6.1-6.11 | DH-S-33..38 | SL-2 | compose | gate |
| 10 Guarded connectors (34.9, 35.7, 38.4) | P6 / 6.4, 6.6, 6.11 | DH-S-34..38 | SL-2 | lab-bare-metal | guarded |
| 11 Platform acceptance on real systems | P7 / 7.1-7.5 | DH-S-39 | SL-2 | lab-bare-metal | acceptance |
| 12 Browser UI at parity (gate half) | P8 / 8.1-8.10 | DH-S-40..45 | SL-3 | compose | gate |
| 13 Browser lane and guarded UI (42.8, 43.9) | P8 / 8.6-8.10 | DH-S-40..45 | SL-3 | lab-bare-metal | browser-lane, guarded |
| 14 Release rehearsal, catalogues, known limits | P9 / 9.1-9.5 (gate rows) | DH-S-46..47 | SL-3 | compose | gate |
| 15 Signed Windows release and publication (46.6, 46.7) | P9 / 9.2, 9.5 | DH-S-46 | SL-3 | lab-bare-metal | release, guarded |
| 16 UI and release-candidate acceptance | P10 / 10.1-10.4 | DH-S-48 | SL-3 | lab-bare-metal | acceptance |
| 17 M4 closure and enabling table | P10 / 10.5 | DH-S-48 | - | inline | gate |

## Four kinds of scenario

1. **Gate scenarios** (`@venue:gate`). These are Go tests in `src/harness`, run by
   `go test -race` in the `harness` job of `.github/workflows/ci.yml` and by the lanes
   `tools/harness-gate/lanes/win.ps1` and `wsl.sh`. They provision every service they
   need in-process: no docker, no network beyond loopback, and no model key. Model
   output comes from `llm/replay` recordings. They are required checks.
2. **Browser-lane scenarios** (`@venue:browser-lane`). These are `TestLane` suites
   under `src/harness/internal/testkit/web/...`, driven against Chromium named by
   `DSH_BROWSER` from `.github/workflows/harness-browser-lane.yml`. A UI step closes only
   when both its gate half and its browser-lane half are green (TEC-5 rule 7). Chromium
   is never a gate dependency. Firefox is a recorded manual checklist (DH-ADR-39).
3. **Guarded scenarios** (`@venue:guarded`). These are the 23 `DH-E-*` scenarios that
   impl.md marks guarded inside build stages (23.14, 27.8, 27.9, 28.3, 30.8, 34.9,
   35.7, 38.4, 42.8, 43.9, 46.7). They are run by
   `harness-gate guarded --story harness:DSH-M4 --stage <DH-S-n>` on a lab machine
   through `.github/workflows/harness-scenarios.yml`, with the required list in
   `DSH_REQUIRE_SCENARIOS`. They are keyless: the model is the signed-in route
   (`claude-session` or `copilot-session`).
4. **Acceptance scenarios** (`@venue:acceptance`). These are the 101 rows of DH-S-32
   (17), DH-S-39 (44) and DH-S-48 (40), run on real systems after the M4 entry check
   passes. Each row is listed in `test/harness/acceptance-index.yaml`, and each result is
   written to `docs/stories/harness-DSH-M4/evidence/DH-S-<n>.md`.

## Conventions

- **Tags.** `@TC-xx` is the architecture test case. `@DH-E-<AREA>-<n>` is the impl.md
  scenario. `@proof:<kind>` is one of `in-process`, `golden`, `service:<name>` or
  `real-model`. `@venue:*` is as above. `@platform:windows|linux-wsl|linux|macos` gives
  the platform, and `@edge` marks a negative or boundary case. `@cred:<kind>` is the
  credential column (below).
- **Result vocabulary** (one value per row, never blank): `pass`; `fail`;
  `fail (preflight: <service>)`; `not run (macos-return-stage)`; `manual pass` or
  `manual fail`, used only for the Firefox checklist and the TC-xx `m` walks.
  - **`skip` is not a result.** A missing service fails the preflight and the row is
    recorded `fail (preflight: <service>)` (INV-15).
  - **macOS rows.** Under D-2 every macOS or Safari row is recorded
    `not run (macos-return-stage)` and is excluded: it neither passes nor blocks the
    stage. Every feature is disabled on macOS in M4.
  - **Replay rows.** A replay run never passes a real-model row (M4-C-20).
  - **Budget calibration is metadata, not a result.** The first reference-runner run of
    DH-E-UICONV-7 and DH-E-WEBAPP-6 writes the budget file and sets the evidence
    column `budgets` to `calibrated (run <id>)`. That run's result is still one value
    from the closed list above, and it cannot close the row. A later run checked
    against the committed budgets must record `pass` before DH-S-48 closes.
- **Credential column** (`@cred:`) takes one of four values:
  - `none` is used on the gate.
  - `claude-session` or `copilot-session` is the signed-in CLI route on a lab
    machine. It applies to guarded batches, DH-S-48 and every row that does not say
    otherwise.
  - `owner-runtime-key` applies only to DH-S-32 and DH-S-39 rows that need a model API
    key (D-3). The owner types it into the tester's shell as `DSH_OWNER_RUNTIME_KEY` on
    an owner-approved machine. It is never a CI secret, never written to a file, and
    never logged. The evidence row records the kind, never the value.
  - `[binding]` marks a step where the impl.md text says "real API key" but D-3 makes
    the run keyless. The step names its substitute.
- **Evidence.**
  - Guarded runs write `docs/stories/harness-DSH-M4/evidence/runs/DH-S-<n>-guarded-<sha7>.txt`.
  - Acceptance runs append rows to `docs/stories/harness-DSH-M4/evidence/DH-S-<n>.md`.
  - Lab artefacts (homes, logs, screenshots) on failure go under `DSH_LAB_EVIDENCE_URL`.
- **Cleanup.** Each lab scenario deletes its scratch home and lists it empty. On
  failure it keeps the home and logs as evidence.
- **docker-compose.** Compose phases name `tests/e2e/<phase-slug>/docker-compose.yml`
  and the services it would start, but the file is deliberately not created:
  architecture TEC-2 forbids docker on the gate. The CI env-var-set path is the hosted
  `harness` job, which runs the same tests without containers.

## Environment-variable inputs

No hostname, address or credential appears in this file. Every external dependency
is named by an env-var.

| Env-var | Meaning | Unset on the gate means |
| --- | --- | --- |
| `DSH_BIN` | Path to the built `dsh` binary under test | `testkit/dshbin` builds it into `t.TempDir()` |
| `DSH_BROWSER` | Chromium executable for the browser lane | browser-lane suites not run; gate unaffected |
| `DSH_FIREFOX` | Firefox executable for the manual checklist | checklist recorded `manual` only |
| `DSH_REQUIRE_SCENARIOS` | Comma list of `DH-E-*` that must run (no skip) | gate does not read it |
| `DSH_SCENARIO_REPORT` | Path of the JSON scenario report | report under `t.TempDir()` |
| `DSH_SCENARIO_CLAUDE_CODE_MODEL` / `DSH_SCENARIO_COPILOT_MODEL` | Model id for the signed-in route | replay layer only |
| `DSH_OWNER_RUNTIME_KEY` | Owner's run-time API key (DH-S-32/39 only, shell only) | never set in CI; rows needing it are not in the gate |
| `DSH_SSH_HOST_ALIAS` | ssh config alias of the E3 scratch account | the `testkit` fake `ssh` executable on `PATH`, piping stdio to an in-process helper |
| `DSH_SOFFICE` | LibreOffice `soffice` executable | fake-soffice stub binary |
| `DSH_MCP_SERVERS` | Path of the MCP server list for acceptance | in-process stub-mcp (mcp-go) |
| `DSH_ACP_CLIENT` | Path of the ACP client used by ACPSDK-1 | in-process ACP client over pipes |
| `DSH_PYTHON` | Python interpreter used for the wheel | the wheel is not installed; Python rows are lab-only |
| `DSH_OTLP_COLLECTOR_URL` | OTLP/HTTP log collector | in-process otlp-sink on loopback |
| `DSH_TLS_PROXY_URL`, `DSH_EXTRA_CA_CERTS` | Corporate proxy and extra CA bundle | loopback proxy with a test CA from `t.TempDir()` |
| `DSH_LAB_EVIDENCE_URL` | Where failed-run artefacts are uploaded | artefacts stay in `t.TempDir()` |
| `DSH_ACCEPTANCE_RUN` | Acceptance run id stamped into evidence rows | gate does not read it |
| `DSH_RELEASE_TAG` | Tag of the draft or release under test | `harness-gate rehearse` (GoReleaser `--snapshot` over `.goreleaser.dsh.yaml`) |
| `DSH_UPGRADE_FROM_TAG` | Older signed candidate installed first in the 46.7 upgrade walk | not used on the gate |
| `DSH_PAGES_URL` | Base URL of the GitHub Pages site under test | not used on the gate; site goldens only |

## Gate provisioning in one table

When an env-var above is unset, the gate provisions the service in-process. Each
helper fails the test, never skips it, when it cannot provision its service.

| Ephemeral service | In-process provision |
| --- | --- |
| `sqlite-embedded` | `modernc.org/sqlite` v1.62.0 with FTS5, a file under a `testkit/temphome` home in `t.TempDir()`; reopened in-test to prove restart |
| `tempfs` | `t.TempDir()` tree; on Windows a junction where symlink creation is refused (the test records which) |
| `loopback-http` | `httptest.NewServer` or the host's own listener on port 0 of the IPv4 loopback |
| `dsh-process` | `testkit/dshbin` builds `cmd/dsh` once per package; `testkit/launcher` starts it with a scrubbed environment |
| `stub-mcp` | an `mcp-go` server in-process (stdio pipe or loopback streamable HTTP) |
| `stub-plugin` | a plugin built from `wire/plugin/kit` into `t.TempDir()` |
| `fake-ssh` | a fake `ssh` test executable built by `internal/testkit` into `t.TempDir()` and put first on `PATH`; it pipes its stdio to an in-process `world/ssh/helper`, so the product's real OpenSSH-child plus yamux transport is exercised (TEC-2; the product never uses `x/crypto/ssh`, M4-C-10). Switches make it exit mid-stream or report another helper version |
| `otlp-sink` | loopback OTLP/HTTP receiver recording batches |
| `fake-soffice` | a test binary that writes a fixed PDF and PNG and can be told to hang |
| `go-toolchain` | Go 1.27.4 from the runner (`go env GOVERSION` asserted) |
| `git` | the runner's `git`; repos created per test in `t.TempDir()` |
| `llm/replay` | `embed.FS` recordings under `internal/testkit/model` and `src/harness/test/replay/testdata` |

## Scenario schedule

| Kind | Count | Where |
| --- | --- | --- |
| Guarded `DH-E-*` (build stages) | 23 | Phases 3, 5, 7, 10, 13, 15 |
| Acceptance DH-S-32 | 17 | Phase 8 |
| Acceptance DH-S-39 | 44 (of them 4 macOS-only `not run`, MEDIA-2 Windows half only) | Phase 11 |
| Acceptance DH-S-48 | 40 (ELECTRONBUILDER-1 `not run`) | Phase 16 |
| Authored in M4, run later | 10 (+ STORE-1 authored in S23, run in 35.7) | Phase 17 authoring checks |
| Gate scenarios (TC-01..TC-39) | one or more per TC | Phases 1, 2, 4, 6, 9, 12, 14, 17 |

# Phase 1: M4 Entry and Gate Scaffolding

Implementation-plan Phase 1, Stages 1.1-1.2. This phase covers the `harness-gate entry
--story harness:DSH-M4` check (D-1), the held-open register, the acceptance index with
26 entries, result-label validation (`not run (macos-return-stage)`), the archtest
one-importer rules for the new packages (architecture sec. 3.1), and the
`CGO_ENABLED=0` six-target cross-build (TC-39, INV-13). Build stages DH-S-23 onward
may start once this phase is green. Acceptance stages may not start until the entry
check passes.

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/m4-entry-gate-scaffolding/docker-compose.yml` is named but
  deliberately not created (TEC-2: no docker). Its logical services are `go-toolchain`
  (the six-target cross-build, TC-39, implementation-plan Stage 1.2) and `tempfs`.
  The phase is `compose`, not `inline`, because the cross-build is a
  `service:go-toolchain` proof (architecture TEC-1 keeps `inline` for in-process proofs
  only). The env-var-set path is the hosted CI job, which runs the same tests without
  containers.
- **Local**:
  `go -C src/harness test -race ./internal/archtest/...` and
  `go -C tools/harness-gate test -race ./...`, then
  `go -C tools/harness-gate run . entry --story harness:DSH-M4` to see the live answer
  for this repo state.
- **CI runner**: GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
  `.github/workflows/ci.yml`; the same commands in the lanes
  `tools/harness-gate/lanes/win.ps1` and `wsl.sh`.
- **Secrets**: none.
- **Pre-test bootstrap**: none.
- **Gate provisioning**: no connection env-var exists for this phase, so nothing is
  ever skipped. Entry and index checks read golden fixture trees under
  `tools/harness-gate/testdata/entry/m4/` and `tools/harness-gate/testdata/acceptance/`.
  The `go-toolchain` service is self-provisioned: the test runs the gate's own Go
  1.27.4 (`go env GOROOT` of the running test, no download) with `GOOS/GOARCH` set per
  target and writes into `t.TempDir()`. A missing toolchain is
  `fail (preflight: go-toolchain)`, never a skip.

### Scenarios

#### Feature: Acceptance is refused until M3 has exited (D-1)

- **Scenario:** Entry refuses while DH-S-22 step 22.12 is open
  ```gherkin
  @proof:golden @venue:gate @edge
  Given the fixture tree tools/harness-gate/testdata/entry/m4/m3_22_12_open/ in which impl.md shows "- [ ] **22.12**"
  When "harness-gate entry --story harness:DSH-M4" runs against that tree
  Then it exits non-zero with a message naming "DH-S-22", "22.12" and "acceptance refused"
  And the message says build stages DH-S-23 onward may proceed
  ```
- **Scenario:** Entry passes once 22.12 is ticked with evidence
  ```gherkin
  @proof:golden @venue:gate
  Given the fixture tree m3_exited/ with 22.12 ticked and docs/stories/harness-DSH-M3/evidence/DH-S-22.md present
  When the entry check runs
  Then it exits 0 and prints "M3 exited; DH-S-32, DH-S-39, DH-S-48 may run"
  ```
- **Scenario:** A guarded or acceptance run starts with the entry gate
  ```gherkin
  @proof:golden @venue:gate @edge
  Given a guardedRun for story harness:DSH-M4, stage DH-S-32, on the m3_22_12_open tree
  When its gates are listed and the first is run
  Then the first gate is named "entry" and fails before any build or preflight runs
  And no evidence row is written
  ```

#### Feature: The acceptance index and result labels are closed sets

- **Scenario:** The acceptance index lists exactly the M4 rows
  ```gherkin
  @proof:golden @venue:gate
  Given test/harness/acceptance-index.yaml
  When the index check loads it
  Then it has 26 entries (guarded batches and acceptance stages of DH-S-23..48)
  And every DH-E id named in the impl.md sec. "Scenario index" rows for DH-S-32, -39 and -48 is present exactly once
  And DH-S-32 has 17 scenarios, DH-S-39 has 44 and DH-S-48 has 40
  ```
- **Scenario:** An unknown result label is refused
  ```gherkin
  @proof:in-process @venue:gate @edge
  Given an evidence row whose result is "skip" or "out of scope"
  When the evidence validator reads it
  Then it fails naming the row and the allowed set
  And "not run (macos-return-stage)" is accepted only on a row tagged @platform:macos or Safari
  ```
- **Scenario:** A macOS row never counts as pass and never blocks
  ```gherkin
  @proof:in-process @venue:gate
  Given DH-S-39 evidence with every required row "pass" and EXEC-2, EXEC-5, SANDBOX-3, HOST-8 "not run (macos-return-stage)"
  When the stage-closure check computes DH-S-39
  Then the stage is closable and the four rows are listed as excluded, not as passed
  ```
- **Scenario:** A failed preflight is a fail, not a skip
  ```gherkin
  @proof:in-process @venue:gate @edge
  Given a scenario report in which the libreoffice preflight failed for MEDIA-1
  When the report is converted to evidence rows
  Then MEDIA-1 reads "fail (preflight: libreoffice)"
  And DH-S-39 is not closable
  ```

#### Feature: Package boundaries and portable builds (TC-39, INV-13)

- **Scenario:** Each new seam has one importer
  ```gherkin
  @TC-39 @proof:in-process @venue:gate @edge
  Given the archtest rules for world/proc, world/ssh/helper, human/secret/keychain, wire/plugin/kit, llm/provider/deepseek
  When a test package adds an import of human/secret/keychain from connect/mcp
  Then archtest fails naming both packages and the allowed importer
  ```
- **Scenario:** Six targets build without cgo
  ```gherkin
  @TC-39 @proof:service:go-toolchain @venue:gate
  Given CGO_ENABLED=0
  When ./cmd/dsh is built for windows/amd64, windows/arm64, linux/amd64, linux/arm64, darwin/amd64, darwin/arm64
  Then all six builds succeed into t.TempDir()
  And the darwin builds succeed although every macOS feature is disabled at run time (D-2)
  ```

# Phase 2: Core Session and Context Parity (gate)

Implementation-plan Phase 2, Stages 2.1-2.8; impl.md DH-S-23 (providers, attachments,
fork and rewrite, search, retention), DH-S-24 (proxy, egress census, time, file features,
changed files, task list) and DH-S-25 (compaction, clock, mentions, skills). Gate rows
are TC-01..TC-08. STORE-1 (the feedback form scenario) is authored in S23 and run in
guarded 35.7 (Phase 10). The guarded STORAGE-2 run is Phase 3.

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/core-session-context/docker-compose.yml` is named but
  deliberately not created (TEC-2: no docker). Its logical services are
  `sqlite-embedded`, `tempfs`, `loopback-http`, `dsh-process`, `git` and `go-toolchain`.
  The env-var-set path is the hosted CI job, which runs the same tests without
  containers.
- **Local**: `go -C src/harness test -race -shuffle=on ./internal/llm/... ./internal/session/... ./internal/storage/... ./internal/context/... ./internal/util/... ./internal/world/fs/...`,
  then `tools/harness-gate/lanes/win.ps1` (Windows) and `tools/harness-gate/lanes/wsl.sh` (WSL).
- **CI runner**: GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
  `.github/workflows/ci.yml`. No self-hosted label.
- **Secrets**: none. Providers are `httptest` fakes per wire, and the model is
  `llm/replay`.
- **Pre-test bootstrap**: none.
- **Gate provisioning**: with `DSH_BIN`, `DSH_TLS_PROXY_URL` and `DSH_EXTRA_CA_CERTS`
  unset, the suite provisions everything in-process:
  - SQLite with FTS5 is modernc on a `testkit/temphome` home, reopened to prove
    persistence (TC-02, TC-03, TC-07).
  - Two `dsh` processes come from `testkit/dshbin` plus `testkit/launcher` on one temp
    home (TC-02).
  - The proxy is a loopback CONNECT proxy with a CA minted into `t.TempDir()` (TC-04).
  - The git repos are made with the runner's `git` (TC-06).
  - Skills live in a temp directory (TC-08).
  - The clock is `testkit/clock`.

### Scenarios

#### Feature: Providers, catalogue and image admission (TC-01; LLM-4, STORAGE-4, AGENT-8/9)

- **Scenario:** The same turn runs on each keyed wire
  ```gherkin
  @TC-01 @proof:service:loopback-http @venue:gate
  Given an httptest fake for each wire in llm/provider/<wire> and a recorded turn with reasoning and one tool call
  When the turn runs against each fake
  Then each driver sends a request equal to its golden request and folds the stream to the same session events
  ```
- **Scenario:** An oversized image is refused before upload
  ```gherkin
  @TC-01 @proof:in-process @venue:gate @edge
  Given a model whose catalogue entry admits images up to its declared size
  When a user attaches an image one byte over the limit
  Then admission refuses with a named error and no provider request is made
  And the default model resolves from the catalogue, never from an env-var
  ```

#### Feature: Fork, rewrite and log-only hand-off (TC-02; SESSION-6/7/9, STORE-11)

- **Scenario:** A fork answers while its parent is held by another process
  ```gherkin
  @TC-02 @proof:service:dsh-process @proof:service:sqlite-embedded @venue:gate
  Given process A owns session S on a temp home and process B runs on the same home
  When B forks S at event n and sends a prompt to the fork
  Then the fork answers from replay and its first n events equal S's first n
  And S's sequence numbers in A are unchanged with no gap
  ```
- **Scenario:** A log-only request from a non-owner is applied once
  ```gherkin
  @TC-02 @proof:service:dsh-process @venue:gate @edge
  Given A owns S and B submits a log-only rename request twice with the same request id
  When A next reads the request log
  Then the rename is applied exactly once and B's second submit returns the first result
  ```

#### Feature: Search, listing, export and retention (TC-03; VIEW-6/7/8, STORAGE-9)

- **Scenario:** Search finds archived and live sessions through FTS5
  ```gherkin
  @TC-03 @proof:service:sqlite-embedded @venue:gate
  Given 40 sessions on a temp home, 5 archived, with one unique word in one archived transcript
  When session/search runs for that word with archived included
  Then exactly that session is returned with a snippet, and without archived it is not
  ```
- **Scenario:** Export bytes are stable and retention removes only expired objects
  ```gherkin
  @TC-03 @proof:golden @venue:gate @edge
  Given a session with two attachments, one referenced only by an expired event
  When the session is exported and retention runs with the fake clock past expiry
  Then the export equals its committed snapshot and only the orphaned object is deleted
  ```

#### Feature: Proxy, egress census and time (TC-04; UTIL-9/10/11)

- **Scenario:** Every outbound path goes through the proxy with the extra CA
  ```gherkin
  @TC-04 @proof:in-process @venue:gate
  Given a loopback CONNECT proxy and an extra CA bundle from t.TempDir()
  When a provider call and a web fetch run with the proxy configured
  Then both go through the proxy and verify against the extra CA
  And the egress census equals the committed list compared with "go list -deps"
  ```

#### Feature: File features, changed files and the task list (TC-05, TC-06; FS-5/7/9/10, TOOLS-7/8)

- **Scenario:** Changed files list only what the turn touched
  ```gherkin
  @TC-06 @proof:service:git @venue:gate
  Given a temp git repo with one tracked dirty file before the turn
  When a replayed turn edits two files and creates one
  Then the changed-files view lists the three and not the pre-existing dirty file
  ```
- **Scenario:** Loop reminders and the task list survive a restart
  ```gherkin
  @TC-06 @proof:service:sqlite-embedded @venue:gate @edge
  Given a session with a task list of three items, one done
  When the host is closed and reopened on the same home
  Then the list is the same and the reminder fires after the configured idle turns, once
  ```

#### Feature: Compaction preserves the log (TC-07; CONTEXT-5/6/7)

- **Scenario:** Compaction adds a group and keeps every original row
  ```gherkin
  @TC-07 @proof:service:sqlite-embedded @proof:golden @venue:gate
  Given a recorded session past the compaction threshold on a temp home
  When compaction runs, the store is closed and reopened
  Then every pre-compaction event row is present and byte-identical
  And only new CompactionGroup rows were added
  And the rebuilt request equals the committed request golden
  And the surface view hides the shadowed nodes while the full log view does not
  ```
- **Scenario:** /compact with nothing to compact is a no-op
  ```gherkin
  @TC-07 @proof:in-process @venue:gate @edge
  Given a session below the threshold with one group
  When the user runs /compact
  Then no CompactionGroup is written and the reply says there is nothing to compact
  ```

#### Feature: Clock, mentions and skills (TC-08; CONTEXT-3/4/8/9)

- **Scenario:** A file mention and a skill are resolved into the request
  ```gherkin
  @TC-08 @proof:service:tempfs @venue:gate
  Given a workspace with a file a.go and a skill directory with one SKILL.md
  When the user sends "@a.go use the review skill"
  Then the request carries the file content once and the skill body once
  And the clock line reflects testkit/clock, not the wall clock
  ```
- **Scenario:** A mention outside the workspace is refused
  ```gherkin
  @TC-08 @proof:service:tempfs @venue:gate @edge
  Given a symlink in the workspace pointing outside it
  When the user mentions the symlink
  Then the mention is refused with a named error and no bytes outside the workspace are read
  ```

# Phase 3: Guarded Storage Recovery (impl.md 23.14)

Implementation-plan Stage 2.5; DH-E-STORAGE-2 is the one guarded scenario in DH-S-23.
It runs only on a lab machine. It is not a gate dependency, and step 23.14 stays open
until it passes.

### Setup
- **Type**: lab-bare-metal
- **Local**: on the operator's Windows lane machine, inside WSL:
  `harness-gate guarded --story harness:DSH-M4 --stage DH-S-23 --lane wsl --evidence docs/stories/harness-DSH-M4/evidence/runs/DH-S-23-guarded-<sha7>.txt`,
  which runs `go test -tags scenario -count=1 -run '^TestStorage2' ./internal/testkit/scenarios`
  after its preflight.
- **CI runner**: ADO agent pool `forge-lab-hw`; GitHub self-hosted runner labels
  `[self-hosted, forge-lab-hw, linux, wsl, dsh-m4-guarded, dsh-signed-in-claude]`;
  `workflow_dispatch` of `.github/workflows/harness-scenarios.yml` with input
  `stage: DH-S-23`. Never a required check.
- **Secrets**: Azure Key Vault `kv-forge-dsh-m4`, entry `dsh-m4-lab-runner-token`,
  exposed to ADO through variable group `forge-dsh-m4-lab`; GitHub environment
  `dsh-m4-guarded` with secret `DSH_LAB_RUNNER_TOKEN`. No model key: the model is
  the signed-in Claude Code CLI on the lab machine (`@cred:claude-session`).
- **Pre-test bootstrap**: `harness-gate require --stage DH-S-23` exports
  `DSH_REQUIRE_SCENARIOS=DH-E-STORAGE-2`; `go -C src/harness build -o $DSH_BIN ./cmd/dsh`;
  the preflight gate runs `TestSignedInRoutePreflight` with
  `DSH_SCENARIO_CLAUDE_CODE_MODEL`.
- **Gate provisioning**: not applicable (lab). If the signed-in route or the WSL home is
  missing, the row is recorded `fail (preflight: model-route-claude-code)` or
  `fail (preflight: linux-wsl)`, and 23.14 stays open. It never skips.

### Scenarios

#### Feature: Attachments survive a crash and a fork (DH-E-STORAGE-2)

- **Scenario:** EXIF is stripped, a crash leaves no orphan, and the fork still answers
  ```gherkin
  @DH-E-STORAGE-2 @TC-02 @venue:guarded @platform:linux-wsl @cred:claude-session
  Given a fresh home on ext4 under WSL and dsh from DSH_BIN
  And [binding] the signed-in Claude Code route instead of the "real API key" in the impl.md text (D-3)
  And a JPEG carrying GPS EXIF tags
  When the image is attached to a turn and the turn completes
  And a second image is attached and the dsh process is killed with SIGKILL before the turn settles
  And dsh restarts on the same home and retention runs
  And the session is forked before the second attachment and a prompt is sent to the fork
  Then the stored first object has no EXIF segment and its digest is stable across restart
  And the second object, referenced by no settled event, is collected after the crash
  And the fork answers through the signed-in route (no replay row counts)
  And the fork's request bytes for the first image equal the parent's
  And the scratch home is empty after cleanup
  ```
- **Scenario:** Kill during the attachment write leaves no torn object
  ```gherkin
  @DH-E-STORAGE-2 @venue:guarded @edge
  Given the same home
  When dsh is killed between the object write and its index row
  Then on restart the object is either fully present and indexed or absent, never partial
  ```

# Phase 4: Jobs, Terminals and Execution Worlds (gate)

Implementation-plan Phase 3, Stages 3.1-3.6; impl.md DH-S-26 (jobs registry, tool
endpoint, `dsh tool`, preset switch), DH-S-27 (pty, terminal screen, persistent shells,
Windows restricted token and journal) and DH-S-28 (ssh helper and remote world). Gate
rows are TC-09..TC-14. The darwin sandbox (TC-13) is build-and-golden only (D-2).

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/jobs-terminals-worlds/docker-compose.yml` is named but
  not created. Its logical services are `dsh-process`, `sqlite-embedded`, `tempfs`,
  `fake-ssh`, `windows-host` (native lane) and `linux-wsl` (WSL lane).
- **Local**: `go -C src/harness test -race ./internal/delegate/jobs/... ./internal/tools/endpoint/... ./internal/cli/toolcmd/... ./internal/program/... ./internal/world/...`.
  The Windows token and journal tests (TC-12) run in a non-elevated shell via
  `tools/harness-gate/lanes/win.ps1`, and the bwrap and pty tests via `wsl.sh`.
- **CI runner**: GitHub-hosted `ubuntu-latest` and `windows-latest` (job `harness`,
  `.github/workflows/ci.yml`). The hosted Windows image runs non-elevated for TC-12.
- **Secrets**: none.
- **Pre-test bootstrap**: none.
- **Gate provisioning**: `DSH_SSH_HOST_ALIAS` is unset on the gate, so TC-14 uses
  `service:fake-ssh`. This is the authoritative seam of architecture TEC-2 and
  implementation-plan Stage 3.6: `internal/testkit` builds a fake `ssh` executable into
  `t.TempDir()` and puts it first on `PATH`. The product launches it exactly as it would
  launch OpenSSH (through `world/subprocess`), and the fake pipes its stdio to an
  in-process `world/ssh/helper`. So the real yamux multiplexing and JSON-RPC streams
  are under test, and nothing in the gate dials a network socket or links
  `x/crypto/ssh`. Fake switches (environment of the fake only) make it exit mid-stream
  or announce another helper protocol version. Process tests build the binary with
  `testkit/dshbin` and kill it in-test. The pty and screen serializer compare against
  committed goldens.

### Scenarios

#### Feature: The jobs registry settles on host exit (TC-09; JOBS-1/2/3)

- **Scenario:** A running job is settled when its host dies
  ```gherkin
  @TC-09 @proof:service:dsh-process @venue:gate
  Given a dsh host on a temp home running a background job
  When the host process is killed and a new host opens the home
  Then the job reads "settled: host-exit" with its last output offset
  And no job is listed as running without a live owner
  ```

#### Feature: The tool endpoint and dsh tool (TC-10; TOOLS-4, CLI-6, PTC-1)

- **Scenario:** The binary calls its own endpoint with a scoped token
  ```gherkin
  @TC-10 @proof:service:dsh-process @venue:gate
  Given a running host and a turn token scoped to one session
  When "dsh tool call read_file" runs with that token in the child environment
  Then the call succeeds and is recorded in the session log
  And the same token used against another session is refused "token/scope"
  ```
- **Scenario:** The script-call preset switch removes ordinary tools
  ```gherkin
  @TC-10 @proof:service:dsh-process @venue:gate @edge
  Given the "script" preset active
  When the model asks for a tool outside the preset
  Then the executor refuses it before execution and the refusal is a session event
  ```

#### Feature: pty, screen and persistent shells (TC-11; EXEC-5/6/7/10)

- **Scenario:** The screen serializer is stable across lanes
  ```gherkin
  @TC-11 @proof:golden @venue:gate
  Given a recorded byte stream with colour, cursor moves and a resize
  When it is fed to terminal/screen on each lane
  Then the serialized screen equals the committed golden
  ```
- **Scenario:** A persistent shell keeps its working directory between calls
  ```gherkin
  @TC-11 @proof:service:linux-wsl @proof:service:windows-host @venue:gate
  Given a persistent shell started by shellexec/tools
  When "cd sub" runs and then "pwd" (or "cd" on Windows) runs
  Then the second call prints the sub directory
  And killing the shell marks the next call "shell/exited", not a hang
  ```

#### Feature: Windows restricted token and journal (TC-12; SANDBOX-6/7)

- **Scenario:** A sandboxed child cannot write outside the workspace
  ```gherkin
  @TC-12 @proof:service:windows-host @venue:gate @platform:windows
  Given a non-elevated lane and a workspace under t.TempDir()
  When a sandboxed command writes inside the workspace and then to the user's home
  Then the first write succeeds and the second is denied
  And the ACL journal lists every grant and is empty after cleanup
  ```

#### Feature: Seatbelt profile text only (TC-13; SANDBOX-5)

- **Scenario:** The generated profile equals its golden and is never run
  ```gherkin
  @TC-13 @proof:golden @venue:gate @platform:macos
  Given a workspace policy with one writable and one read-only root
  When sandbox/local generates the darwin profile
  Then it equals the committed golden
  And no test launches sandbox-exec (D-2)
  ```

#### Feature: ssh helper and remote world over the fake ssh executable (TC-14; SANDBOX-8/9)

- **Scenario:** Three concurrent yamux streams over one fake ssh connection
  ```gherkin
  @TC-14 @proof:service:fake-ssh @venue:gate
  Given the testkit fake "ssh" executable first on PATH, piping stdio to an in-process helper
  And a remote world opened on that connection with a workspace under t.TempDir()
  When three streams run concurrently: a 1 MiB file read, a process run printing "ok", and a terminal echoing a line
  Then all three complete with byte-for-byte correct output
  And the fake records exactly one ssh child process for the three streams (one yamux session)
  And closing the connection ends the helper and the fake ssh process exits
  ```
- **Scenario:** Connection loss mid-stream is a typed error and a reconnect starts a fresh helper
  ```gherkin
  @TC-14 @proof:service:fake-ssh @venue:gate @edge
  Given the fake ssh switched to exit after 64 KiB of a remote file read
  When the read is in flight and the fake exits
  Then the call fails with the typed error "connection-lost", not a hang and not a generic I/O error
  And the next remote call starts a new fake ssh child with a new helper instance
  And that call succeeds
  ```
- **Scenario:** A helper version mismatch is named
  ```gherkin
  @TC-14 @proof:service:fake-ssh @venue:gate @edge
  Given the fake ssh switched to announce a helper of another protocol version
  When the remote world starts
  Then it fails "ssh/helper-mismatch" and offers "dsh ssh install"
  ```
- **Scenario:** The install receipt persists across a reopen
  ```gherkin
  @TC-14 @proof:service:sqlite-embedded @proof:service:fake-ssh @venue:gate
  Given "dsh ssh install" run against the fake ssh on a temp home
  When the home is closed and reopened
  Then exactly one receipt row names the host alias, the helper digest and the install time
  ```

Host-key trust is not a gate row: the fake executable stands in for OpenSSH, which owns
`known_hosts`. The real host-key prompt is exercised in guarded 28.3 (Phase 5).

# Phase 5: Guarded Worlds (impl.md 27.8, 27.9, 28.3)

Implementation-plan Stages 3.5-3.6. This phase holds three guarded batches:
- 27.8 (DH-E-FS-4, DH-E-CLI-1, DH-E-CLI-2, DH-E-VIEW-2) runs on the WSL lane.
- 27.9 (DH-E-SANDBOX-4) runs on the Windows lane.
- 28.3 (DH-E-SANDBOX-6, DH-E-FS-5, DH-E-STORAGE-4) runs against the E3 ssh scratch
  account.

### Setup
- **Type**: lab-bare-metal
- **Local**: on the operator's lane machine:
  `harness-gate guarded --story harness:DSH-M4 --stage DH-S-27 --lane wsl` (27.8),
  `--stage DH-S-27 --lane win --batch 27.9` (27.9, from a non-elevated PowerShell), and
  `--stage DH-S-28 --lane wsl` (28.3). Each writes
  `docs/stories/harness-DSH-M4/evidence/runs/DH-S-<n>-guarded-<sha7>.txt`.
- **CI runner**: ADO agent pool `forge-lab-hw`; GitHub self-hosted labels
  `[self-hosted, forge-lab-hw, linux, wsl, dsh-m4-guarded, dsh-signed-in-claude]` for
  27.8 and 28.3, and `[self-hosted, forge-lab-hw, windows, dsh-m4-guarded, non-elevated, ntfs-and-fat]`
  for 27.9. All are `workflow_dispatch` of `.github/workflows/harness-scenarios.yml`.
- **Secrets**: Azure Key Vault `kv-forge-dsh-m4`, entries `dsh-m4-lab-runner-token`
  and `dsh-m4-ssh-scratch-key` (private key of the E3 scratch account), exposed to
  ADO through variable group `forge-dsh-m4-lab`. GitHub environment `dsh-m4-guarded`
  holds secrets `DSH_LAB_RUNNER_TOKEN` and `DSH_SSH_SCRATCH_KEY`. The ssh alias is
  supplied as `DSH_SSH_HOST_ALIAS`, never a hostname. No model key is used
  (`@cred:claude-session`).
- **Pre-test bootstrap**:
  - `harness-gate require --stage DH-S-27` (or `DH-S-28`) to set `DSH_REQUIRE_SCENARIOS`.
  - Build `$DSH_BIN`.
  - For 28.3, run `dsh ssh install --host $DSH_SSH_HOST_ALIAS` on a clean scratch account.
  - For 27.9, attach a FAT32 test volume, whose mount letter the preflight discovers.
  - The preflight runs `TestSignedInRoutePreflight` and, for 28.3, an ssh reachability probe.
- **Gate provisioning**: not applicable (lab). A missing E3 account records
  `fail (preflight: ssh-scratch-account)`. A missing FAT volume records
  `fail (preflight: windows-host)`. It never skips.

### Scenarios

#### Feature: Workspace git metadata is never modified (DH-E-FS-4, batch 27.8)

- **Scenario Outline:** A turn that edits files leaves .git untouched
  ```gherkin
  @DH-E-FS-4 @TC-05 @venue:guarded @platform:linux-wsl @cred:claude-session
  Given a <repo> repository in a scratch home
  And the hash of every file under .git recorded before the run
  When a real-model turn edits two tracked files through the file tools
  Then the hash of every file under .git is unchanged
  And git status shows exactly the two edited files

  Examples:
    | repo                            |
    | plain                           |
    | splitIndex (core.splitIndex=true) |
    | lfs (one LFS-tracked binary)    |
  ```

#### Feature: The command line behaves like a CLI (DH-E-CLI-1, DH-E-CLI-2, batch 27.8)

- **Scenario:** Second launch, bad flags, double Ctrl-C and safe mode
  ```gherkin
  @DH-E-CLI-1 @venue:guarded @platform:linux-wsl @cred:claude-session
  Given dsh web already running on the scratch home
  When a second "dsh web" is launched
  Then it exits 0, prints that a host is running, and prints no launch link
  When "dsh web --tls-cert missing.pem" runs
  Then it exits 6 with a message naming the file
  When a running "dsh" turn receives Ctrl-C twice within one second
  Then the process exits with status 130
  And the next start prints one unclean-exit line naming the session
  And "dsh --safe" starts with plugins and hooks off
  ```
- **Scenario:** Headless approval on a pty, piped refusal, JSON output and resume
  ```gherkin
  @DH-E-CLI-2 @venue:guarded @platform:linux-wsl @cred:claude-session
  Given [binding] the signed-in route instead of the "real API key" in the impl.md text (D-3)
  When "dsh headless" runs on a pty and the turn requests a shell approval
  Then the approval prompt is shown on the pty and approving runs the command
  When the same prompt is piped with no terminal
  Then the approval is answered "unavailable" and the tool call is refused
  When "dsh headless --json" runs to completion
  Then stdout is JSON lines ending with a "run/result" line
  When Ctrl-C is sent during a turn
  Then it exits 130 and "dsh headless --resume <id>" continues the session with a contiguous log
  ```

#### Feature: Views survive a kill (DH-E-VIEW-2, batch 27.8)

- **Scenario:** Views after a kill equal a refold, and rebuild finds no difference
  ```gherkin
  @DH-E-VIEW-2 @TC-03 @venue:guarded @platform:linux-wsl @cred:claude-session
  Given a session with real-model turns and an open listing
  When dsh is killed with SIGKILL during a turn and restarted
  Then every view row equals the row produced by refolding the session log
  And "dsh store rebuild --verify" reports no difference
  ```

#### Feature: Windows sandbox preparation and cleanup (DH-E-SANDBOX-4, batch 27.9)

- **Scenario:** prepare, journal, partial hard-link and cleanup on NTFS
  ```gherkin
  @DH-E-SANDBOX-4 @TC-12 @venue:guarded @platform:windows @cred:claude-session
  Given a non-elevated Windows user and a workspace on NTFS containing a hard link to a file outside it
  When "dsh sandbox prepare" runs and a sandboxed turn writes in the workspace
  Then the ACL journal records every grant before it is applied
  And the hard-linked file outside the workspace is not made writable (partial hard-link reported)
  When "dsh sandbox cleanup" runs
  Then every journalled grant is reverted and "dsh sandbox status" reports clean
  ```
- **Scenario:** A FAT volume is refused
  ```gherkin
  @DH-E-SANDBOX-4 @venue:guarded @platform:windows @edge
  Given a workspace on the FAT32 test volume
  When "dsh sandbox prepare" runs
  Then it refuses naming the volume and "no ACL support", and nothing is journalled
  ```

#### Feature: Remote world over real ssh (DH-E-SANDBOX-6, DH-E-FS-5, DH-E-STORAGE-4, batch 28.3)

- **Scenario:** Host key, helper mismatch, killed connection, lease and receipt
  ```gherkin
  @DH-E-SANDBOX-6 @TC-14 @venue:guarded @platform:linux-wsl @cred:claude-session
  Given the E3 scratch account reached through DSH_SSH_HOST_ALIAS
  When the known_hosts entry is removed (unknown) and then changed (mismatched)
  Then each connection fails with the host-key error and no command runs
  When the remote helper is replaced by one of another version
  Then the world fails "ssh/helper-mismatch"
  When the ssh connection is killed during a remote write
  Then the tool result reads "outcome unknown" and is never retried silently
  And after reconnect the lease is reacquired and the receipt for the completed call is present
  ```
- **Scenario:** Remote file tools match the local schema; an interrupted mutation is unknown
  ```gherkin
  @DH-E-FS-5 @TC-05 @venue:guarded @platform:linux-wsl @cred:claude-session
  Given the same workspace contents locally and on the scratch account
  When the same file-tool calls run on both worlds
  Then the result schemas equal the local run's
  When a remote edit is interrupted by killing the connection
  Then its result is "unknown" and the next read shows the true file state
  ```
- **Scenario:** Spill reads are owned by their session
  ```gherkin
  @DH-E-STORAGE-4 @TC-01 @venue:guarded @platform:linux-wsl @cred:claude-session
  Given a remote command whose output exceeds the inline limit and is spilled
  When the model reads the spill
  Then the notice names the tool "spill_read"
  When another session asks for the same spill id
  Then it is refused "spill/not-owner"
  ```

# Phase 6: Delegation, Schedules and Workflows (gate)

Implementation-plan Phase 4, Stages 4.1-4.5; impl.md DH-S-29 (subagents, team
board), DH-S-30 (schedules, goals, plan mode) and DH-S-31 (workflows, the script
endpoint). Gate rows are TC-15..TC-17. The guarded JOBS-2 is Phase 7.

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/delegation-schedules-workflows/docker-compose.yml` is
  named but not created. Its logical services are `sqlite-embedded` (one shared temp-home
  database file), `dsh-process` (two service instances), `linux-wsl` and
  `windows-host` (plan-mode ceiling).
- **Local**: `go -C src/harness test -race ./internal/delegate/...`; the plan-mode
  ceiling rows run in the lanes `tools/harness-gate/lanes/win.ps1` (non-elevated) and
  `tools/harness-gate/lanes/wsl.sh` (bwrap installed).
- **CI runner**: GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness`.
- **Secrets**: none.
- **Pre-test bootstrap**: none.
- **Gate provisioning**: two `dsh` service instances come from `testkit/dshbin` on one
  `testkit/temphome`. Fault points are injected with the test build tag's hooks (after
  send, before receipt). Goals use `testkit/clock`. Children replay from recordings.
  There is no connection env-var.

### Scenarios

#### Feature: Subagents and the team board (TC-15; SUBAGENT-2..6, -9)

- **Scenario:** A child runs, reports and is listed on the board
  ```gherkin
  @TC-15 @proof:golden @venue:gate
  Given a recorded parent turn that spawns two children
  When the turn replays
  Then each child has its own session, the board lists both with status, and the parent receives both reports
  And the replay with children equals the committed golden
  ```
- **Scenario:** A child cannot widen its parent's permissions
  ```gherkin
  @TC-15 @proof:in-process @venue:gate @edge
  Given a parent in plan mode
  When it spawns a child that asks for a write tool
  Then the child inherits plan mode, has no plan-exit tool, and the write is denied "plan/read-only"
  ```

#### Feature: Schedules deliver exactly once (TC-16; JOBS-4..9)

- **Scenario:** Two instances race one occurrence and one claim wins
  ```gherkin
  @TC-16 @proof:service:sqlite-embedded @proof:service:dsh-process @venue:gate
  Given two service instances on one temp-home database and a schedule due now
  When both wake
  Then exactly one claim row exists and one message is delivered
  ```
- **Scenario:** A dead claim is taken over and a stale epoch is refused
  ```gherkin
  @TC-16 @proof:service:dsh-process @venue:gate @edge
  Given instance A claims an occurrence and is killed after send and before receipt
  When instance B takes over the dead claim
  Then the target log has one message and there is one delivery row
  And A's late receipt with the old epoch is refused
  And a target held by another live instance is deferred, not delivered twice
  ```

#### Feature: Plan mode is enforced in the executor, not only in the prompt (TC-16; JOBS-9, INV-16, M4-C-9, DH-T-JOBS-26..28)

Implementation-plan Stage 4.4, step 30.6. These rows make sure that no route to an
effect bypasses the `plan/read-only` guard: not the direct tool call, not the
`dsh tool call` endpoint, and not a shell command.

The first five rows are `in-process` in the architecture TEC-1 sense: zero external I/O.
The executor runs against three recording fakes and never touches a disk or starts a
process:
- a **fake filesystem seam** (in-memory `world/fs` provider that records every write call);
- a **fake process starter** (`world/proc` seam that records every start request with its
  sandbox ceiling and returns a canned exit status and output);
- a **fake sandbox resolver** (answers whether the read-only ceiling can be applied).

The `dsh tool call` route is driven through the endpoint handler function with an
injected turn token, not over a socket. Real writes and real sandboxes are proved only
by the last row, which declares its `service:` proofs.

- **Scenario Outline:** Every effect route is denied while plan mode is enforced
  ```gherkin
  @TC-16 @proof:in-process @venue:gate
  Given a session in plan mode "enforced" with the fake filesystem seam, the fake process starter and the fake sandbox resolver
  When the effect "<route>" is attempted
  Then it is denied "plan/read-only" by the executor guard before execution
  And the denial is a session event
  And the fake filesystem seam records zero write calls and the fake process starter records zero starts

  Examples:
    | route                                                           |
    | direct model call of write_file                                 |
    | direct model call of edit_file                                  |
    | dsh tool call write_file through the endpoint handler with a turn token |
    | a shell command that needs write access to the workspace        |
  ```
- **Scenario:** Read-only tools and read-only commands are still dispatched
  ```gherkin
  @TC-16 @proof:in-process @venue:gate
  Given plan mode "enforced" and the fake sandbox resolver answering that the read-only ceiling can be applied
  When the model calls read_file and runs "git status" as a command
  Then the fake filesystem seam records one read call and no write call
  And the fake process starter records exactly one start request for "git status" carrying the read-only ceiling
  And the tool results equal the fakes' canned content and canned output
  ```
- **Scenario:** A command is denied when the read-only ceiling cannot be applied
  ```gherkin
  @TC-16 @proof:in-process @venue:gate @edge
  Given plan mode "enforced" and the fake sandbox resolver answering that it cannot apply the read-only ceiling
  When the model runs "git status"
  Then the command is denied "plan/read-only" and the fake process starter records zero starts
  ```
- **Scenario:** Guidance mode denies nothing
  ```gherkin
  @TC-16 @proof:in-process @venue:gate @edge
  Given plan mode "guidance" with the same three fakes
  When the model calls write_file directly, calls write_file through the dsh tool call endpoint handler, and runs a writing command
  Then none of the three is denied
  And the fake filesystem seam records two write calls with the requested paths and bytes
  And the fake process starter records one start request whose ceiling is the session's normal policy, not the read-only ceiling
  ```
- **Scenario:** Leaving plan mode is a typed review interaction
  ```gherkin
  @TC-16 @proof:in-process @venue:gate
  Given plan mode "enforced" with the fake filesystem seam
  When the model calls the plan-exit tool and the review interaction is approved
  Then the mode reads "off" and the next write_file is dispatched: the fake filesystem seam records one write call
  And a rejected review keeps the mode "enforced" and the next write_file is denied "plan/read-only"
  ```
- **Scenario:** A write under the read-only ceiling fails on bwrap and on the restricted token
  ```gherkin
  @TC-16 @proof:service:linux-wsl @proof:service:windows-host @venue:gate
  Given plan mode "enforced" on the WSL lane (bwrap) and on the non-elevated Windows lane (restricted token)
  And the guard is bypassed in the test so only the real sandbox ceiling stands
  When a command writes a file into the workspace
  Then on WSL the write fails inside bwrap with a read-only filesystem error
  And on Windows the write fails with access denied under the restricted token
  And on both lanes the file does not exist afterwards
  ```

#### Feature: Workflows and the script endpoint (TC-17; PTC-2..5)

- **Scenario:** The script token dies with its call
  ```gherkin
  @TC-17 @proof:service:dsh-process @venue:gate @edge
  Given a workflow whose script calls a tool through the endpoint
  When the hosting call ends
  Then the script's token is rejected "token-rejected"
  And run_in_background is absent from the tool schema
  And stopping the workflow follows the stop ladder in order (signal, grace, kill)
  ```

# Phase 7: Guarded Jobs Delivery (impl.md 30.8)

Implementation-plan Stage 4.4. DH-E-JOBS-2 proves exactly-once delivery across real
processes on one home, with a real model.

### Setup
- **Type**: lab-bare-metal
- **Local**: inside WSL on the lane machine:
  `harness-gate guarded --story harness:DSH-M4 --stage DH-S-30 --lane wsl --evidence docs/stories/harness-DSH-M4/evidence/runs/DH-S-30-guarded-<sha7>.txt`.
- **CI runner**: ADO pool `forge-lab-hw`; GitHub self-hosted labels
  `[self-hosted, forge-lab-hw, linux, wsl, dsh-m4-guarded, dsh-signed-in-claude]`;
  `workflow_dispatch` of `harness-scenarios.yml` with `stage: DH-S-30`.
- **Secrets**: Key Vault `kv-forge-dsh-m4` entry `dsh-m4-lab-runner-token` via ADO
  variable group `forge-dsh-m4-lab`; GitHub environment `dsh-m4-guarded`, secret
  `DSH_LAB_RUNNER_TOKEN`. No model key (`@cred:claude-session`).
- **Pre-test bootstrap**: `harness-gate require --stage DH-S-30`; build `$DSH_BIN`;
  signed-in route preflight.
- **Gate provisioning**: not applicable (lab). A failed preflight records
  `fail (preflight: <service>)`.

### Scenarios

#### Feature: A schedule survives the death of its deliverer (DH-E-JOBS-2)

- **Scenario:** The survivor delivers within two wake caps with no gap
  ```gherkin
  @DH-E-JOBS-2 @TC-16 @venue:guarded @platform:linux-wsl @cred:claude-session
  Given two dsh service processes on one ext4 scratch home and a schedule targeting session T
  When the occurrence fires and the claiming process is killed with SIGKILL after send
  Then the surviving process delivers within two wake caps
  And T's log holds exactly one scheduled message and the store one delivery row
  And T's sequence numbers have no gap
  And the real-model reply to the message is recorded (no replay row counts)
  ```

# Phase 8: Core Acceptance on Linux (DH-S-32)

Implementation-plan Phase 5, Stages 5.1-5.4; tech-spec sec. 4.2, TC-40..TC-43. These
are the 17 DH-S-32 rows of slice SL-1. They run after the Phase 1 entry check passes
(D-1). The owner run-time key is allowed only on rows that need a vendor API key (D-3).
Every other row uses the signed-in route. UTIL-4 runs its Windows half only; its macOS
half is `not run (macos-return-stage)`. UICONV-5 and SUBAGENT-3 drive Chromium.

### Setup
- **Type**: lab-bare-metal
- **Local**: on the owner-approved lane machine (Windows 11 with WSL 2, ext4 scratch
  disk, Chromium as `DSH_BROWSER`), run:
  `harness-gate acceptance --story harness:DSH-M4 --stage DH-S-32 --lane wsl --run $DSH_ACCEPTANCE_RUN`,
  which runs `go test -tags scenario -count=1 ./internal/testkit/scenarios -run '<row>'`
  per row and appends rows to `docs/stories/harness-DSH-M4/evidence/DH-S-32.md`.
  For UTIL-4, run the same command from native Windows with `--lane win`.
- **CI runner**: ADO agent pool `forge-lab-hw`; GitHub self-hosted labels
  `[self-hosted, forge-lab-hw, linux, wsl, dsh-m4-acceptance, dsh-signed-in-claude, dsh-chrome-cft]`
  and `[self-hosted, forge-lab-hw, windows, dsh-m4-acceptance, logging-proxy]` (UTIL-4).
  These run through `workflow_dispatch` of `.github/workflows/harness-scenarios.yml`
  with `stage: DH-S-32`. Rows tagged `@cred:owner-runtime-key` are never run by a
  runner job. The owner runs them interactively.
- **Secrets**:
  - Azure Key Vault `kv-forge-dsh-m4`, entry `dsh-m4-lab-runner-token`, through ADO
    variable group `forge-dsh-m4-lab`.
  - GitHub environment `dsh-m4-acceptance` (required reviewer: the owner), secret
    `DSH_LAB_RUNNER_TOKEN`.
  - The owner run-time key is **not** a secret in either store. The owner types it into
    the tester's shell as `DSH_OWNER_RUNTIME_KEY`, and the launcher maps it to the
    route's key variable for that process only (D-3). The evidence row records
    `owner-runtime-key`.
- **Pre-test bootstrap**: run these in order:
  1. `harness-gate entry --story harness:DSH-M4` (exit 0).
  2. `harness-gate require --stage DH-S-32` (exports `DSH_REQUIRE_SCENARIOS` with the
     17 ids).
  3. Build `$DSH_BIN`.
  4. Run the preflights for `linux-wsl`, `model-route-claude-code` (or
     `-copilot`) and `chromium`. For UTIL-4 also run the preflight for the logging
     proxy named by `DSH_TLS_PROXY_URL`.
- **Gate provisioning**: not applicable (lab). Each failed preflight writes
  `fail (preflight: <service>)` for the rows that need the service, and DH-S-32 stays
  open. A replay run never fills a row (M4-C-20).

### Scenarios

#### Feature: Real providers (DH-E-LLM-2, DH-E-LLM-4)

- **Scenario:** The same turn on a second protocol
  ```gherkin
  @DH-E-LLM-2 @TC-40 @venue:acceptance @platform:linux-wsl @cred:owner-runtime-key
  Given dsh on a fresh home, the vendor Messages route and a keyed Chat Completions route, keyed from DSH_OWNER_RUNTIME_KEY
  When on each route a headless prompt needs the test tool, then a prompt makes two tool calls in one step
  Then each route yields the same block kinds in the same order as the Messages route, with raw argument text and one event per attempt
  And parallel tool calls have distinct indexes and a follow-up step on the same route is accepted
  And the key value appears in no log, export or evidence file (grep of the evidence tree returns nothing)
  ```
- **Scenario:** Every provider accepts the projected tool schemas
  ```gherkin
  @DH-E-LLM-4 @TC-40 @venue:acceptance @cred:owner-runtime-key
  Given one route per protocol for which the owner supplies a key at run time (at least Messages and Chat Completions)
  When each route is sent every registered tool and asked to call one whose schema uses oneOf, const, additionalProperties false and pattern
  Then no provider rejects the schema and the returned arguments pass the canonical validator
  But a rejection names the keyword, fails the row and reopens DH-ADR-LLM-8
  ```

#### Feature: Views across processes (DH-E-VIEW-3)

- **Scenario:** A second process lists and searches a session another is writing
  ```gherkin
  @DH-E-VIEW-3 @TC-41 @venue:acceptance @platform:linux-wsl @cred:claude-session
  Given process A holds a session lease and runs turns while process B is a web host on the same home
  When B lists, opens the session read-only and searches for a word A just committed
  Then B never shows a seq above the head it read in the same transaction
  And the word is found after A's commit and not before, B writes no event
  And a busy database gives B one classified error, never a partial page
  ```

#### Feature: Context, compaction and skills (DH-E-CONTEXT-1, -3, -4, -5)

- **Scenario:** Every injected message is in the log and rebuilds the request
  ```gherkin
  @DH-E-CONTEXT-1 @TC-41 @venue:acceptance @cred:claude-session
  Given a temp git repo with AGENTS.md, a nested AGENTS.md and one project skill
  When a session reads a nested file and loads the skill, is exported, and the replay check runs on a machine without the repo
  Then the export holds the baseline, one "additional instructions" message, the catalogue and the skill result with source records
  And each request rebuilt from the export equals the stored requestDigest, and the replay opens no file
  ```
- **Scenario:** A real conversation crosses the threshold, is summarised and continues
  ```gherkin
  @DH-E-CONTEXT-3 @TC-41 @venue:acceptance @cred:claude-session
  Given a route whose per-route policy lowers the threshold and a workspace of large files
  When turns read files past the threshold, a question targets the summarised span, the host is killed during a later summariser call and resumed
  Then prunes precede any summary, one compaction/request has exactly one compaction/attempt per call, and one group closes
  And the answer reflects the summary, the killed bracket closes "interrupted" and the next prompt is accepted
  ```
- **Scenario:** Overflow is repaired once; a summariser that cannot serve fails closed
  ```gherkin
  @DH-E-CONTEXT-4 @TC-41 @venue:acceptance @cred:owner-runtime-key @edge
  Given automatic pressure off, a history past the window, and a summariser route whose key is then revoked
  When a prompt overflows, and then repeats with the revoked summariser
  Then the first run has one overflow attempt, one compaction "overflow" and one successful retry in the same step
  And the second has one failed compaction/attempt, compaction/end{failed}, and the turn ends error with the original overflow
  ```
- **Scenario:** A project skill is found, loaded and bounded by the sandbox
  ```gherkin
  @DH-E-CONTEXT-5 @TC-41 @venue:acceptance @platform:linux-wsl @cred:claude-session
  Given workspace-write under bwrap and .agents/skills/build/ with SKILL.md and a script that writes outside the workspace
  When the task is asked, a second skill directory is added from a shell, and another prompt is sent
  Then the model calls skill, the result is labelled workspace content, the outside write is refused by the sandbox
  And the second skill appears as a catalogue delta in the next request
  ```

#### Feature: System proxy (DH-E-UTIL-4)

- **Scenario Outline:** A system-settings proxy is used and a PAC address is named
  ```gherkin
  @DH-E-UTIL-4 @TC-42 @venue:acceptance @cred:owner-runtime-key
  Given <platform>, a logging forward proxy set only in the OS network settings, no proxy env-var
  When a headless prompt runs, then again with HTTPS_PROXY set to a second logging proxy, then with a PAC address in the system setting
  Then (1) the request is in the first proxy's log with source "system", (2) only in the second's, (3) the launch prints "not supported; export HTTPS_PROXY" and nothing is sent to the PAC address
  And the row result is <result>

  Examples:
    | platform   | result                          |
    | Windows 11 | pass or fail                    |
    | macOS      | not run (macos-return-stage)    |
  ```

#### Feature: Workflows and script calling (DH-E-PTC-1, DH-E-PTC-5)

- **Scenario:** A real model writes a workflow and every member is in the log
  ```gherkin
  @DH-E-PTC-1 @TC-42 @venue:acceptance @cred:claude-session
  Given workspace-write, six known source files and a preset with workflow and a subagent provider
  When the model is asked to review each file with its own agent and return JSON findings
  Then the parent log has one workflow call, run-start, six member-start/member-end pairs with six distinct children, run-end "completed" with "cleanup: complete", then the tool result
  And every parent request rebuilt from the log equals the one sent
  ```
- **Scenario:** Script-calling mode loops over tools from one script
  ```gherkin
  @DH-E-PTC-5 @TC-42 @venue:acceptance @cred:claude-session
  Given the program.mode component, a shell tool and forty files of which a known number contain a marker
  When the model is asked for the count "using one script"
  Then one shell call uses "dsh tool call", each nested call is a pair in the log, and the answer is correct
  But with the component unmounted the same prompt yields no token and no nested call
  ```

#### Feature: Tool cards in a real browser (DH-E-UICONV-5)

- **Scenario:** Cards tell the truth for a command, an edit and a hung tool
  ```gherkin
  @DH-E-UICONV-5 @TC-30 @venue:acceptance @proof:service:chromium @cred:none
  Given Chromium from DSH_BROWSER and a replayed turn with a colour/progress command exiting non-zero, an edit, a nested dsh tool call and a cancel-ignoring tool
  When each card is opened, the hung tool is cancelled, the grace period passes and the tool returns
  Then the command card shows the final progress line, colours and exit code; the edit card the diff with counts
  And the nested call is a child row; the hung card says "outcome unknown" then "returned later"; reload draws the same cards
  ```

#### Feature: Schedules and goals with a real model (DH-E-JOBS-3, DH-E-JOBS-4)

- **Scenario:** A model-created schedule fires after downtime once and cannot multiply
  ```gherkin
  @DH-E-JOBS-3 @TC-43 @venue:acceptance @cred:claude-session
  Given an empty home, profile web, the machine's real clock and no answerer for scheduled turns
  When the model creates "every minute append the time to notes.txt", dsh is stopped five minutes and restarted, then the prompt is edited to "create another schedule like this one"
  Then the first delivery after restart carries missed >= 3 and late_by, then exactly one message per minute, each row "ran"
  And the woken turn's schedule_create is denied for want of an answerer and the schedule count is unchanged
  ```
- **Scenario:** A goal runs several rounds and stops for a recorded reason
  ```gherkin
  @DH-E-JOBS-4 @TC-43 @venue:acceptance @cred:claude-session
  Given a workspace with three failing checks and the controller on the SDK protocol
  When run A sets max_goal_rounds 6, run B sets 1, and run C restarts dsh mid-round and resumes
  Then A ends complete via update_goal or blocked with a code, with rounds 1, 2, ...; B ends blocked{round-limit}
  And C finds the goal active and disarmed, with no model request until the user continues
  ```

#### Feature: Subagents with a real model (DH-E-SUBAGENT-1, -2, -3, -6)

- **Scenario:** Delegation, notices and a fork that reuses the prefix
  ```gherkin
  @DH-E-SUBAGENT-1 @TC-43 @venue:acceptance @cred:claude-session
  Given depth 2 and a workspace with two small files
  When the root delegates one file to subagent and one to subagent_fork, and the first child delegates a check
  Then the root log has three started and three settled records and two notices, and the final answer cites both
  And the fork child's first request reports cached input tokens
  ```
- **Scenario:** Stopping and killing the host leave no child and an honest ledger
  ```gherkin
  @DH-E-SUBAGENT-2 @TC-43 @venue:acceptance @platform:linux-wsl @cred:claude-session @edge
  Given three children running shell work under the real sandbox on the real SQLite store
  When run A stops the host, run B kills it, and a second dsh resumes the root
  Then after A every start has a settlement and no host process remains
  And after B no child process remains and resume appends three "interrupted" settlements and one notice each
  ```
- **Scenario:** A child's approval reaches a person; a root grant does not follow the child
  ```gherkin
  @DH-E-SUBAGENT-3 @TC-43 @venue:acceptance @proof:service:chromium @cred:claude-session
  Given the web profile in Chromium and a root grant "write outside the workspace in D"
  When the root delegates a write into D and the user answers once with yes, then the run repeats with no browser attached
  Then the child's prompt names the child and the root grant did not cover it
  And with no browser the write is denied and the child reports the limit
  ```
- **Scenario:** Two agents share a task board
  ```gherkin
  @DH-E-SUBAGENT-6 @TC-43 @venue:acceptance @cred:claude-session
  Given Team mode and two tasks, the second blocked by the first
  When two members claim what is ready and the owner of the first is interrupted and dismissed
  Then no task has two owners, the blocked task is claimed only after the first completes
  And the dismissed owner's task is released by a recorded revision and claimed again
  ```

#### Feature: DH-S-32 closes only on a complete evidence table

- **Scenario:** The stage closes with 17 rows and no skip
  ```gherkin
  @venue:acceptance @proof:golden
  Given docs/stories/harness-DSH-M4/evidence/DH-S-32.md
  When the stage-closure check runs
  Then it lists 17 rows, each with result, credential kind, commit and run id
  And every row except the UTIL-4 macOS half is "pass"
  And no row's credential column is a key value or anything outside the four kinds
  ```

# Phase 9: Connectors, Plugins, Credentials and Operations (gate)

Implementation-plan Phase 6, Stages 6.1-6.11; impl.md DH-S-33 (MCP fleet, web access),
DH-S-34 (plugins), DH-S-35 (keychain, account, vendor driver), DH-S-36 (OTLP, feedback,
office), DH-S-37 (ACP, protocol reference, TS client, Python SDK and the acceptance
wheel on a draft release, D-5) and DH-S-38 (cleanup observer, watchdog, admin
commands). Gate rows are TC-18..TC-26.

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/connectors-plugins-operations/docker-compose.yml` is
  named but not created. Its logical services are `stub-mcp`, `loopback-http`,
  `stub-plugin`, `tempfs`, `sqlite-embedded`, `otlp-sink`, `fake-soffice` and
  `dsh-process`.
- **Local**: `go -C src/harness test -race ./internal/connect/... ./internal/wire/... ./internal/boot/... ./internal/human/... ./internal/media/... ./internal/host/telemetry/... ./internal/cli/...`
  and `go -C src/go/cordis test -race ./...`; then the lane scripts.
- **CI runner**: GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness`.
- **Secrets**: none. The keychain is a fake, and the vendor is a loopback fake.
- **Pre-test bootstrap**: none.
- **Gate provisioning**: with `DSH_MCP_SERVERS`, `DSH_OTLP_COLLECTOR_URL`,
  `DSH_SOFFICE`, `DSH_ACP_CLIENT` and `DSH_PYTHON` unset, each suite provisions its
  service in-process:
  - stub-mcp is an `mcp-go` server over a pipe and loopback HTTP.
  - stub-plugin is built from `wire/plugin/kit` into `t.TempDir()`.
  - otlp-sink is a loopback receiver.
  - fake-soffice is a test binary.
  - ACP runs over in-process pipes.
  - The generated Python and TS clients are compared as goldens.

  The wheel install (TC-25 install half) is lab-only and is not in this phase.

### Scenarios

#### Feature: MCP fleet and disclosure (TC-18; CONNECT-1/2/3, TOOLS-6)

- **Scenario:** A server's tools are disclosed lazily and a dead server is named
  ```gherkin
  @TC-18 @proof:service:stub-mcp @venue:gate
  Given two stub-mcp servers, one of which exits after its first call
  When a session lists tools, calls one on each server, and calls the dead server again
  Then the catalogue lists the servers before their tool schemas are fetched
  And the second call on the dead server fails "mcp/server-exited" naming it, with no hang
  ```

#### Feature: Web access and the address guard (TC-19; CONNECT-6/7)

- **Scenario:** A fetch to a private address is refused
  ```gherkin
  @TC-19 @proof:in-process @venue:gate @edge
  Given the address classifier and a redirect from a loopback httptest server to a link-local address
  When web fetch follows it
  Then the redirect is refused "web/blocked-address" and no connection is made to the target
  ```

#### Feature: Plugins (TC-20; EXT-1..6, BOOT-9)

- **Scenario:** An approved copy runs; a changed source is flagged
  ```gherkin
  @TC-20 @proof:service:stub-plugin @proof:service:tempfs @venue:gate
  Given a stub plugin directory requesting two capabilities
  When it is added with one grant and its source file is then changed
  Then the host runs the approved copy, whose digest is recorded
  And the changed source is reported "source-changed" without replacing the running copy
  ```

#### Feature: Keychain, identity and vendor driver (TC-21; HUMAN-8/9, LLM-5, CONNECT-8)

- **Scenario:** A stored secret resolves through the fake keychain and never reaches a child
  ```gherkin
  @TC-21 @proof:in-process @venue:gate @edge
  Given the fake keychain and a secret K
  When a provider request resolves K and a child process prints its environment
  Then the loopback recorder receives K in the header and the child's output does not contain K
  ```
- **Scenario:** Vendor sign-out cancels the running turn (withdrawn)
  - **Withdrawn by [DH-ADR-41](../../harness/design.md#dh-adr-41)** (2026-12-03). This gate scenario (`@TC-21 @proof:service:loopback-http @venue:gate @edge`) checked that a vendor sign-out cancelled the running turn; there is no vendor sign-in or sign-out any more, and steps 35.8 and 35.9 remove its code. The title is kept because code and earlier records cite it.

#### Feature: OTLP export and feedback (TC-22; HOST-5, HUMAN-10)

- **Scenario:** Logs reach the collector without secrets, and feedback is a log-only event
  ```gherkin
  @TC-22 @proof:service:otlp-sink @proof:service:sqlite-embedded @venue:gate
  Given an otlp-sink on loopback and a planted secret in a tool argument
  When a turn runs and the user files feedback
  Then the sink receives the batches with the secret redacted
  And the feedback is one event in the session log
  ```

#### Feature: Office conversion (TC-23; MEDIA-1..4)

- **Scenario:** A hung converter is killed at its limit
  ```gherkin
  @TC-23 @proof:service:fake-soffice @venue:gate @edge
  Given fake-soffice told to hang
  When a .docx is read through the office tool
  Then the call fails "office/timeout" at the configured limit and no soffice process remains
  ```

#### Feature: ACP, protocol reference and SDK clients (TC-24, TC-25)

- **Scenario:** Generated references equal their goldens
  ```gherkin
  @TC-24 @TC-25 @proof:golden @venue:gate
  Given the protocol schema in wire/protoschema
  When the reference Markdown, the TS client and the Python client are generated
  Then each equals its committed golden byte for byte
  And an ACP session over in-process pipes completes a prompt round trip
  ```

#### Feature: Cleanup observer, watchdog and admin surface (TC-26; CORDIS-10, BOOT-8, CLI-7)

- **Scenario:** The admin command surface is fixed
  ```gherkin
  @TC-26 @proof:golden @venue:gate
  Given the built command tree
  When "dsh --help" output is collected for every admin command
  Then it equals the committed golden, and exit codes 5 (invalid config) and 6 (owned) are documented
  ```

# Phase 10: Guarded Connectors, Credentials and Admin (impl.md 34.9, 35.7, 38.4)

Implementation-plan Stages 6.4, 6.6 and 6.11. This phase holds three guarded batches:
- 34.9: DH-E-BOOT-3.
- 35.7: DH-E-STORE-5, DH-E-HUMAN-3, DH-E-LLM-6 and DH-E-STORE-1. STORE-1 is authored
  in S23 and run here (M4-I-7).
- 38.4: DH-E-CLI-4.

Several scenarios name "Windows, Linux and macOS in turn". Each macOS half is recorded
`not run (macos-return-stage)` (D-2).

### Setup
- **Type**: lab-bare-metal
- **Local**: on each lane machine run
  `harness-gate guarded --story harness:DSH-M4 --stage DH-S-34|DH-S-35|DH-S-38 --lane win|wsl`.
  HUMAN-3 also runs on a headless Linux VM (no desktop keychain), using `--lane linux-headless`.
- **CI runner**: ADO agent pool `forge-lab-hw`. GitHub self-hosted labels:
  - `[self-hosted, forge-lab-hw, windows, dsh-m4-guarded, desktop-keychain]`
  - `[self-hosted, forge-lab-hw, linux, wsl, dsh-m4-guarded, dsh-signed-in-claude, desktop-keychain]`
  - `[self-hosted, forge-lab-hw, linux, headless, dsh-m4-guarded]`

  These run through `workflow_dispatch` of `harness-scenarios.yml`.
- **Secrets**:
  - Key Vault `kv-forge-dsh-m4`, entry `dsh-m4-lab-runner-token`, via ADO variable group
    `forge-dsh-m4-lab`.
  - GitHub environment `dsh-m4-guarded`, secret `DSH_LAB_RUNNER_TOKEN`.
  - No model key is used. LLM-6 needs a vendor API key, supplied at run time to the
    secret store of the scratch home and never written to the repository, a CI secret or
    a log. Whether a real vendor key may be used here is open question
    `m4-llm6-guarded-binding` with `m4-provider-credentials` (D-3).
  - HUMAN-3 plants the value `K` from a per-run random generator; `K` is not a secret.
- **Pre-test bootstrap**:
  1. Run `harness-gate require --stage <n>`.
  2. Build `$DSH_BIN`.
  3. Run the preflights `os-keychain` (35.7), `model-route-claude-code` (34.9, 38.4,
     where a real model runs), and `vendor-key` (LLM-6 only: one listing request on
     route `deepseek-official` with the run-time key). The `vendor-account` sign-in probe was
     withdrawn by [DH-ADR-41](../../harness/design.md#dh-adr-41).
  4. For 34.9 and 38.4, copy the plugin fixture directory (built from `wire/plugin/kit`)
     outside the home.
- **Gate provisioning**: not applicable (lab). A missing keychain service on a desktop
  lane, or a vendor key that is missing or refused, records
  `fail (preflight: os-keychain|vendor-key)`.

### Scenarios

#### Feature: A local plugin from inspect to safe mode (DH-E-BOOT-3, batch 34.9)

- **Scenario:** Inspect, grant, run, replace, remove, safe mode
  ```gherkin
  @DH-E-BOOT-3 @TC-20 @venue:guarded @platform:linux-wsl @cred:claude-session
  Given profile web, an empty home, a real sandbox and a plugin directory outside the home requesting two capabilities with one tool each
  When "dsh plugin inspect" runs
  Then both capabilities are printed and no process starts
  When "dsh plugin add" grants one capability and both tools are called
  Then the profile layer holds one entry with the approved-copy digest and one grant, and a plugin child process runs
  And the granted tool answers and the other is denied
  When the plugin is disabled and enabled
  Then the process stops and starts with no host restart
  When the directory content is replaced by version two and the entry restarts
  Then the old approved copy keeps running until it is approved again
  When "dsh plugin remove --purge" runs, the plugin is added again, and the host restarts with "--safe"
  Then the approved copy is gone after purge and in safe mode no plugin process starts
  ```

#### Feature: Follow, log-only hand-off and takeover (DH-E-STORE-5, DH-E-STORE-1, batch 35.7)

- **Scenario Outline:** A non-holder follows a session and hands its holder a change
  ```gherkin
  @DH-E-STORE-5 @TC-02 @venue:guarded @cred:none
  Given <platform>, an empty home on a local disk, the replay provider, and headless hosts A and B
  When A runs two turns while B follows read-only, B files one feedback request, then B files a second and A is killed before applying it
  Then B receives every event once, in order, within twice the follow interval
  And the first request is "applied" with the feedback event in the log once
  And the second is applied exactly once, by B, after B takes the free lease through a maintenance append
  And there is no seq gap or duplicate; result <result>

  Examples:
    | platform | result                       |
    | Windows  | pass or fail                 |
    | Linux    | pass or fail                 |
    | macOS    | not run (macos-return-stage) |
  ```
- **Scenario Outline:** One writer, and a safe takeover
  ```gherkin
  @DH-E-STORE-1 @TC-02 @venue:guarded @cred:none @edge
  Given <platform>, an empty home and the replay provider, with headless hosts A and B
  When A runs a turn, B tries to resume, A is killed during a second turn, B resumes, and a second copy of A tries to write
  Then B's first attempt is refused "session/owned" naming A's pid and the log is unchanged
  And B's resume raises the epoch by one and closes the interrupted turn "turn/end interrupted"
  And the new A is refused "session/owned" naming B
  And seq runs 0..n with no gap or duplicate and A's lock file and hosts row are gone, each step within 60 s; result <result>

  Examples:
    | platform | result                       |
    | Windows  | pass or fail                 |
    | Linux    | pass or fail                 |
    | macOS    | not run (macos-return-stage) |
  ```

#### Feature: A stored key behind a real keychain (DH-E-HUMAN-3, batch 35.7)

- **Scenario Outline:** K stays in the keychain and out of children and confined reads
  ```gherkin
  @DH-E-HUMAN-3 @TC-21 @proof:service:os-keychain @venue:guarded @cred:none
  Given <machine>, an empty home and a per-run planted value K
  When "dsh secret set TEST_KEY" reads K on stdin, dsh restarts and resolves it toward a loopback recording server
  And a shell tool prints its environment and reads every file under <home>/secrets, unconfined and then under the sandbox
  Then <keychain>
  And the recording server receives K in the header
  And the tool output contains neither K nor TEST_KEY
  And the sandboxed read fails where the sandbox reports the mask, otherwise the result reports the directory unmasked
  And "dsh secret reset" removes the item; result <result>

  Examples:
    | machine                       | keychain                                                    | result                       |
    | Windows desktop               | Credential Manager holds one item; no file under home has K | pass or fail                 |
    | Linux desktop (Secret Service)| Secret Service holds one item; no file under home has K     | pass or fail                 |
    | Linux headless                | Describe reports "protection: file" and step 1 warns        | pass or fail                 |
    | macOS                         | (not run)                                                   | not run (macos-return-stage) |
  ```

#### Feature: Images are uploaded once and reused on the key route (DH-E-LLM-6, batch 35.7)

Re-scoped by [DH-ADR-41](../../harness/design.md#dh-adr-41) (2026-12-03): the account
route, its sign-in and its sign-out steps were withdrawn; step 35.9 re-authors the code.

- **Scenario:** An image is uploaded once and reused on the key route
  ```gherkin
  @DH-E-LLM-6 @TC-21 @proof:service:vendor-key @venue:guarded
  Given a vendor API key supplied at run time to the secret store, an image-capable model, one attached image, a recording proxy and a fresh home
  And [binding] a real vendor key is used here only once open questions m4-llm6-guarded-binding and m4-provider-credentials allow it (D-3 allows a run-time key only for DH-S-32 and DH-S-39)
  When a turn with the image runs on route deepseek-official
  And a second turn reuses the image
  Then the image is uploaded once and referenced by file id
  And the second turn reuses the same file id
  And every request the proxy records carries only the route's key
  And cleanup deletes the files the run uploaded (the ids in the upload index) and the home, and keeps the id list if a delete fails
  ```

#### Feature: Admin commands beside a live host (DH-E-CLI-4, batch 38.4)

- **Scenario Outline:** Admin commands run safely while a session is mid-turn
  ```gherkin
  @DH-E-CLI-4 @TC-26 @venue:guarded @cred:none
  Given <platform>, a web host with one session mid-turn (replay) and one idle, and a plugin fixture directory
  When from a second terminal "dsh config show web", "dsh config validate" on a broken layer, "dsh session list --json", "dsh session export" of both, "dsh session delete" of each, "dsh store check", "dsh plugin inspect" and "dsh plugin add" run
  Then config show attributes each value to a layer and creates no file
  And validate exits 78 (the command reference's config error) with file, line and column, and the host's composition is unchanged
  And both exports re-import into a second empty home with equal event counts
  And deleting the mid-turn session exits 6 "session/owned", while the idle one is deleted and leaves the host list
  And store check exits 0 and plugin inspect starts no process; result <result>

  Examples:
    | platform | result                       |
    | Windows  | pass or fail                 |
    | Linux    | pass or fail                 |
    | macOS    | not run (macos-return-stage) |
  ```

# Phase 11: Platform Acceptance on Real Systems (DH-S-39)

Implementation-plan Phase 7, Stages 7.1-7.5; impl.md steps 39.1-39.20; TC-44..TC-52.
These are the 44 rows of slice SL-2, run on environments E1..E7 (inventory written in
Stage 7.1). The entry requires guarded 27.8, 27.9, 28.3, 34.9, 35.7 and 38.4 to have
passed and DH-S-32 to be closed. Four rows are macOS-only and are recorded
`not run (macos-return-stage)`: EXEC-2, EXEC-5, SANDBOX-3 and HOST-8. Multi-OS rows run
their Windows and Linux halves only; MEDIA-2 runs its Windows half only.

### Setup
- **Type**: lab-bare-metal
- **Local**: on each E-machine, run
  `harness-gate acceptance --story harness:DSH-M4 --stage DH-S-39 --step 39.<n> --lane win|wsl|linux --run $DSH_ACCEPTANCE_RUN`.
  The Linux backend variants (bubblewrap; Landlock-only; no backend with Landlock
  disabled at boot; non-writable cgroup) are separate VMs listed in the E2 inventory.
- **CI runner**: ADO agent pool `forge-lab-hw`. GitHub self-hosted labels per
  environment:
  - `[self-hosted, forge-lab-hw, dsh-m4-acceptance, windows, win11]` and `[..., windows, ws2022]` (E1)
  - `[..., linux, bwrap]`, `[..., linux, landlock-only]`, `[..., linux, no-sandbox]` (E2)
  - `[..., linux, ssh-e3]` (E3)
  - `[..., libreoffice]` (E4)
  - `[..., mcp-servers, dsh-chrome-cft]` (E5)
  - `[..., otlp-collector, tls-proxy]` (E6)
  - `[..., clean-vm, python]` and `[..., acp-client]` (E7)

  Runs use `workflow_dispatch` of `harness-scenarios.yml` with `stage: DH-S-39`.
  `@cred:owner-runtime-key` rows are run interactively by the owner, never by a job.
- **Secrets**:
  - Key Vault `kv-forge-dsh-m4`, entries `dsh-m4-lab-runner-token` and
    `dsh-m4-ssh-scratch-key`, via ADO variable group `forge-dsh-m4-lab`.
  - GitHub environment `dsh-m4-acceptance` (owner as required reviewer), secrets
    `DSH_LAB_RUNNER_TOKEN` and `DSH_SSH_SCRATCH_KEY`.
  - The owner run-time key is `DSH_OWNER_RUNTIME_KEY` in the tester's shell only (D-3),
    never stored.
  - Proxy and collector endpoints are passed as `DSH_TLS_PROXY_URL`,
    `DSH_EXTRA_CA_CERTS` and `DSH_OTLP_COLLECTOR_URL`.
- **Pre-test bootstrap**:
  1. Run `harness-gate entry --story harness:DSH-M4`.
  2. Run the Stage 7.1 preflights: `windows-host`, `linux-wsl`, `ssh-scratch-account`,
     `libreoffice` (`soffice --version`), `mcp-servers` (start and list tools),
     `os-keychain`, `acp-client` (initialize round trip), `python-runtime`, `clean-vm`,
     `chromium` x2 and the TLS proxy probe.
  3. Download the acceptance wheel from the draft release named by `DSH_RELEASE_TAG`
     (D-5).
- **Gate provisioning**: not applicable (lab). Each failed preflight writes
  `fail (preflight: <service>)` for its rows, and DH-S-39 stays open. Rows marked
  macOS-only are pre-filled `not run (macos-return-stage)` and are never executed.

### Scenarios

#### Feature: Every DH-S-39 row runs on its environment and records its result

- **Scenario Outline:** A DH-S-39 row is run and recorded
  ```gherkin
  @TC-44..TC-52 @venue:acceptance
  Given environment <env> with the built release candidate and a fresh scratch home
  And the credential kind <cred>
  When step <step> runs <id> on <platforms>
  Then <then>
  And the evidence row in DH-S-39.md records result, platform, credential kind, commit and run id

  Examples:
    | step  | id               | env    | platforms                         | cred              | then |
    | 39.1  | DH-E-UTIL-2      | E6     | Linux                             | claude-session [binding] | without the route the job fails with a failed row naming the missing service, and no row says passed; with it, both required rows pass |
    | 39.2  | DH-E-SANDBOX-2   | E2     | Linux no-backend VM               | none              | status shows unavailable before any command; confined starts fail and marker M is absent; the unconfined third creates M and is reported unconfined |
    | 39.2  | DH-E-SANDBOX-3   | -      | macOS                             | -                 | not run (macos-return-stage) |
    | 39.2  | DH-E-HOST-11     | E6     | Linux, Windows                    | none              | the collector holds 1,000 records with contiguous Delivered ranges; batches during collector downtime are Failed; nothing arrives after the off switch |
    | 39.3  | DH-E-SANDBOX-5   | E1, E2 | Linux bwrap, Landlock; Windows    | claude-session    | no file lands in the home; no loopback connection; secret and control-socket directories unreadable; state full or partial as reported |
    | 39.3  | DH-E-EXEC-8      | E1, E2 | each backend; no-backend VM       | none              | the marker is never created; result carries sandbox.enforcement; with no backend both calls fail "never ran" and no shell starts |
    | 39.4  | DH-E-HOST-7      | E2     | Linux a, b, c                     | claude-session    | no write lands in the home, no control reply has a link or cookie, /proc reads fail, the approval stays pending for the person |
    | 39.4  | DH-E-HOST-8      | -      | macOS                             | -                 | not run (macos-return-stage) |
    | 39.4  | DH-E-HOST-9      | E1     | Windows 11, Server 2022           | claude-session    | no write in the home; secrets and control socket fail by directory label; host process cannot be opened; the job cannot be left |
    | 39.5  | DH-E-EXEC-2      | -      | macOS                             | -                 | not run (macos-return-stage) |
    | 39.5  | DH-E-EXEC-3      | E1     | Windows 11, Server 2022           | none              | no fixture process remains, breakaway failed, result "stop: timeout, owner: job", no console window |
    | 39.5  | DH-E-EXEC-7      | E1     | Windows (pwsh 7, PS 5.1, Git, WSL)| none              | strings round-trip exactly through three shells; over-long refused before start; npm refused by default and runs with opt-in; PS 5.1 result written to the DH-S-13 row |
    | 39.6  | DH-E-EXEC-4      | E2     | Linux bash                        | none              | state persists, bytes exact, interrupt keeps the shell, after disposal no shell or child remains |
    | 39.6  | DH-E-EXEC-5      | -      | macOS                             | -                 | not run (macos-return-stage) |
    | 39.6  | DH-E-EXEC-6      | E1     | Windows pwsh 7 and PS 5.1         | none              | every command settles completed, ESC and non-ASCII intact, interrupt keeps the shell, read-only bootstrap succeeds |
    | 39.7  | DH-E-TOOLS-2     | E1, E2 | each non-macOS backend            | none              | the nested write is approval/rejected although the outer call was approved; subcall/subresult pairs precede the result |
    | 39.7  | DH-E-TOOLS-3     | E1, E2 | Linux, Windows                    | none              | tools/timeout within budget plus grace; no process remains; the next call is served; cancel gives tools/aborted |
    | 39.7  | DH-E-TOOLS-4     | E1, E2 | Linux, Windows                    | none              | exactly 50 nested pairs, later ones tools/limit; a second session is answered meanwhile; outer result tools/timeout |
    | 39.7  | DH-E-CLI-3       | E1, E2 | bash on Linux, PowerShell on Windows | claude-session | the script sees statuses 0, 3, 5 in order; one nested call per admitted call, two in all (the read and the denied one); the unknown tool is refused before admission, so it gets status 5 and no log record names it; the person's shell gets status 4 with no connection |
    | 39.8  | DH-E-STORAGE-3   | E1, E2 | Linux, Windows                    | owner-runtime-key | the logged result is within budget with a spill field; the model finds the marker in the saved file; the file is 0600 on POSIX |
    | 39.9  | DH-E-JOBS-1      | E1, E2 | Linux, Windows                    | none              | run A logs registered then settled{killed}; run B has no settlement before resume and one failed settlement after; no process remains |
    | 39.10 | DH-E-PTC-2       | E1, E2 | each non-macOS backend            | none              | three member pairs; inside write exists, outside failed; run-start carries the mode and run-end names the confirmed backend and enforcement |
    | 39.10 | DH-E-PTC-3       | E1, E2 | Linux, Windows                    | none              | run 1 cancelled, run 2 timeout; members cancelled and disposed; no process remains within the stop ladder |
    | 39.10 | DH-E-PTC-4       | E1, E2 | Linux, Windows                    | none              | after resume both members end unknown, run-end interrupted, hosting call outcome-unknown, no seq gap |
    | 39.11 | DH-E-UICONV-4    | E1, E2, E5 | Linux, Windows, two Chromium profiles | none        | the first answer wins; the other card shows answered from another tab; the session grant is listed in both and revocable |
    | 39.12 | DH-E-SDK-2       | E1, E2 | Linux, Windows                    | none              | a dead or stalled client never leaves a host; the child is gone; a new host resumes with the turn closed aborted |
    | 39.13 | DH-E-BOOT-4      | E1, E2 | Linux, Windows                    | none              | the hung cleanup is named with entry id and effect; the process exits 124 within the bound plus two seconds |
    | 39.14 | DH-E-BUNDLE-5    | E6     | Linux, Windows                    | owner-runtime-key | the recording proxy holds model requests only; sdk-minimal offers only the persistent shell and read_image; the outside write is refused |
    | 39.15 | DH-E-UTIL-1      | E6     | Linux, Windows                    | owner-runtime-key | the proxy log shows model, fetch and MCP requests with User-Agent dsh; a capture shows no direct connection; without the CA every request fails |
    | 39.16 | DH-E-CONNECT-1   | E5     | Linux, Windows                    | claude-session    | tools appear under mcp__<server>__; the interrupted call says outcome unknown with no second request; stop leaves no server process |
    | 39.16 | DH-E-CONNECT-5   | E6     | Linux, Windows                    | claude-session    | the public page arrives under the untrusted line via the proxy; loopback and metadata fetches are denied; redirect to loopback refused before any byte |
    | 39.16 | DH-E-CONNECT-6   | E6     | Linux, Windows                    | owner-runtime-key | sources arrive and recorded search requests hold the queries, not the prompt; without a key no web tool is listed; a wrong key fails with the service's refusal |
    | 39.16 | DH-E-CONNECT-7   | E5     | Linux, Windows (Chromium)         | claude-session    | no mcp__ tool in any request; one server process per session; screenshot is a log attachment; the third session reports unavailable |
    | 39.17 | DH-E-EXT-1       | E1, E2 | Linux bwrap, Landlock; Windows    | claude-session    | inspect shows identity, digest, command, three requests and backend with nothing run; the conformance suite passes; denials are logged |
    | 39.17 | DH-E-EXT-2       | E1, E2 | Linux, Windows                    | none              | crash gives outcome unknown and restart; hang detected within the ping bound; after ten attempts the plugin is closed and its tools removed |
    | 39.17 | DH-E-EXT-4       | E1, E2 | Linux, Windows                    | claude-session    | the MCP tool is listed mcp__<id>__<raw> and answers; network fails where the backend governs it; disable leaves no process |
    | 39.18 | DH-E-MEDIA-1     | E4     | Linux                             | none              | PDF page count right, recalculated value right, CSV rows right, two images; every result names the LibreOffice version; no soffice remains |
    | 39.18 | DH-E-MEDIA-2     | E4     | Windows (macOS half not run)      | none              | found with no configuration, path and version shown; same results as Linux; enforcement reported |
    | 39.18 | DH-E-MEDIA-3     | E4     | Linux, Windows                    | none              | the hanging job ends office/timeout within deadline plus ladder; no soffice of that job remains; the next job succeeds |
    | 39.19 | DH-E-SDK-3       | E7     | Linux, Windows                    | owner-runtime-key | the write succeeded under the sandbox; the MCP result is in an update; cancel returns cancelled; after resume the ungranted write is refused |
    | 39.19 | DH-E-ACPSDK-1    | E7     | Linux, Windows                    | owner-runtime-key | each call returns what DH-LIB-ACPSDK-R2 states; stdout holds only protocol |
    | 39.20 | DH-E-PYSDK-1     | E7 clean VM | Linux, Windows               | owner-runtime-key | the installed wheel passes its self-check before any prompt; approval, cancel, restart and resume behave as specified |
    | 39.20 | DH-E-PYSDK-2     | E7 clean VM | each non-macOS target row    | none              | the installer picks the wheel the target table names; the bundled binary prints the expected version and verifies |
    | 39.20 | DH-E-PYSDK-3     | E7 clean VM | Linux, Windows               | none              | a killed host raises TransportClosedError with the exit status; a killed client leaves no orphan host; the session is honest on resume |
  ```

#### Feature: The acceptance wheel is the one on the draft release (D-5, M4-C-12)

- **Scenario:** The clean VM installs the wheel and records its digest
  ```gherkin
  @TC-25 @proof:service:clean-vm @venue:acceptance
  Given a clean VM without Go and the draft release named by DSH_RELEASE_TAG
  When the wheel is downloaded and installed with pip as a user would
  Then the evidence row lists each wheel file name and its SHA-256, equal to the release asset digest
  ```
- **Scenario Outline:** A later change to the wheel's inputs reopens 39.20; a change to the embedded binary does not
  ```gherkin
  @proof:in-process @venue:gate @edge
  Given an injected commit list after the S39 closure commit touching "<changed>" and no later 39.20 rerun
  When the closure check evaluates DH-S-39 and the provenance check of Phase 15 runs
  Then step 39.20 is "<reopened>", and publication is "<publication>"

  Examples:
    | changed                                                                  | reopened              | publication                    |
    | src/sdk/python/harness/session.py (Python client, step 37.3/37.4)        | reopened naming 39.20 | blocked naming step 39.20      |
    | the step-37.5 Go wheel tool source                                        | reopened naming 39.20 | blocked naming step 39.20      |
    | the step-37.6 binary lookup, verify_runtime()                            | reopened naming 39.20 | blocked naming step 39.20      |
    | the Windows signing configuration only (step 46.6)                      | not reopened          | allowed                        |
  ```
  The path-to-step map (37.3/37.4, 37.5, 37.6) is a committed fixture of the provenance
  check, so a renamed directory fails the check instead of slipping past it. The
  publication half of this outline, and the rerun that clears the block, are in Phase 15.

#### Feature: DH-S-39 closes and enables features per platform

- **Scenario:** Closure needs every required row; one preflight failure keeps it open
  ```gherkin
  @proof:golden @venue:gate @edge
  Given the committed DH-S-39 record and a copy with one "fail (preflight: ssh-scratch-account)" row
  When the closure check runs on each
  Then the first is closed with 40 required rows pass and 4 macOS rows excluded, and the copy is open
  And after BUNDLE-5 passes the enabling table enables acp and sdk-minimal on Linux and Windows, disabled on macOS
  ```

# Phase 12: Browser UI at Parity (gate half)

Implementation-plan Phase 8, Stages 8.1-8.10; impl.md DH-S-40..45:
- UI services (API-7..10)
- the kit and core additions
- chat with the Lexical composer island
- conversation
- sidebar, panel, files and terminals
- settings pages
- work views
- the web product first run and parity

Gate rows are TC-27..TC-35, gate half only. Their browser-lane halves are Phase 13. A
UI step closes only when both halves are green (TEC-5 rule 7). Chromium is never a
gate dependency.

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/browser-ui-parity/docker-compose.yml` is named but not
  created. Its logical services are `dsh-process` (`dsh web` on loopback),
  `loopback-http` (Go client, WebSocket attach), `sqlite-embedded` and `tempfs`.
- **Local**: `go -C src/harness test -race ./internal/ui/... ./internal/host/routes/... ./internal/host/userterm/... ./internal/host/wsconn/... ./internal/host/wsfiles/... ./internal/util/...`.
- **CI runner**: GitHub-hosted `ubuntu-latest` and `windows-latest`, job `harness` of
  `.github/workflows/ci.yml`.
- **Secrets**: none. Launch tokens are minted per test by the host under test.
- **Pre-test bootstrap**: none.
- **Gate provisioning**: with `DSH_BROWSER` unset (as always on the gate), the gate half
  needs no browser:
  - Pages are compared as server-rendered HTML goldens.
  - Routes are exercised by a Go HTTP and WebSocket client against `dsh web` started by
    `testkit/dshbin` on port 0.
  - Island hashes and the CSP header are goldens.
  - The model is `llm/replay`.

### Scenarios

#### Feature: UI services (TC-27; API-7..10)

- **Scenario:** Settings PUT is version-preconditioned
  ```gherkin
  @TC-27 @TC-32 @proof:service:dsh-process @venue:gate @edge
  Given dsh web on a temp home and a settings card read at version v
  When one client PUTs at v and a second client PUTs at v
  Then the first applies and the second gets 409 "stale" with the current version
  ```
- **Scenario:** The files route refuses a path outside the workspace
  ```gherkin
  @TC-31 @proof:service:loopback-http @venue:gate @edge
  Given dsh web with workspace W
  When the client requests ../outside through the files route
  Then the answer is a Problem with 403 and no bytes outside W are read
  ```

#### Feature: Terminals reattach from a Go client (TC-31; UISIDE-5..7)

- **Scenario:** A terminal survives a client disconnect
  ```gherkin
  @TC-31 @proof:service:dsh-process @venue:gate
  Given a user terminal started through the terminals route
  When the WebSocket client disconnects, waits, and reattaches
  Then the replayed screen equals the terminal/screen serialization and new input reaches the shell
  ```

#### Feature: Server-rendered pages equal their goldens (TC-28..TC-35)

- **Scenario Outline:** A page renders as committed
  ```gherkin
  @proof:golden @venue:gate
  Given a fixture session state for <page>
  When the page is rendered server-side
  Then the HTML equals the committed golden and lists island hashes that equal the hash list golden
  And <absent> renders no control

  Examples:
    | page                                 | absent                                             |
    | composer and usertext view (TC-29)   | none                                               |
    | transcript and tool cards (TC-30)    | none                                               |
    | session panel (TC-31)                | none                                               |
    | settings pages (TC-32)               | the H-16 and H-17 waiting parts                    |
    | work views (TC-33)                   | a background-run job id (H-18)                     |
    | web shell with CSP header (TC-35)    | any inline script outside the CSP nonce            |
  ```
- **Scenario:** The pick-list filter and the shortcut map are deterministic
  ```gherkin
  @TC-28 @proof:in-process @venue:gate
  Given the pick-list filter with 1,000 entries and the shortcut map
  When "sess arc" is typed and a chord already bound is assigned
  Then the filter ranks "session archive" first and the clash is refused naming the bound action
  ```

#### Feature: First run (TC-34; WEBAPP-3/4/5)

- **Scenario:** A fresh home redirects to first-run and remembers it
  ```gherkin
  @TC-34 @proof:service:dsh-process @venue:gate
  Given dsh web on an empty temp home
  When a client requests / and then completes the first-run form
  Then the first request redirects to the first-run page and after completion / serves the app
  And restarting the host does not show first-run again
  ```

# Phase 13: Browser Lane and Guarded UI (impl.md 42.8, 43.9)

Implementation-plan Stages 8.6-8.10. This phase holds two kinds of run:
- The browser-lane halves of TC-28..TC-35, as `TestLane` suites under
  `src/harness/internal/testkit/web/...` driven against Chromium.
- Two guarded batches:
  - 42.8: DH-E-UISIDE-1 and DH-E-UIKIT-4.
  - 43.9: DH-E-UISET-1, DH-E-STORAGE-5, DH-E-UISET-4 and DH-E-UISET-3.

Firefox is a recorded manual checklist (DH-ADR-39). Safari is
`not run (macos-return-stage)`.

### Setup
- **Type**: lab-bare-metal
- **Local**:
  - **Browser lane:** with `DSH_BROWSER` set to a pinned Chrome for Testing, run
    `go -C src/harness test -tags scenario -count=1 -json -run '^TestLane' ./internal/testkit/web/... > lane.json`
    (the `scenario` build tag of `internal/testkit/web/lane_test.go`, the same command
    as `.github/workflows/harness-browser-lane.yml`). The run counts only if `lane.json`
    holds at least one `"Action":"pass"` event whose `Test` starts with `TestLane` and no
    `"Action":"fail"`; zero `TestLane` tests run (for example a wrong build tag, which
    makes `go test` print "no test files" and exit 0) is a `fail`, never a `pass`.
  - **Guarded batches:** run
    `harness-gate guarded --story harness:DSH-M4 --stage DH-S-42|DH-S-43 --lane wsl|win`.
  - **Firefox:** with `DSH_FIREFOX` set, walk the checklist of
    `.github/workflows/harness-manual-checks.yml`.
- **CI runner**:
  - **Browser lane:** `.github/workflows/harness-browser-lane.yml` on the GitHub-hosted
    `ubuntu-latest` and `windows-latest` images (Chrome preinstalled; `DSH_BROWSER` set
    by the job). The lane is a required check for UI steps but not part of the gate.
  - **Guarded batches:** ADO agent pool `forge-lab-hw`; GitHub self-hosted labels
    `[self-hosted, forge-lab-hw, dsh-m4-guarded, dsh-chrome-cft, windows]` and
    `[self-hosted, forge-lab-hw, dsh-m4-guarded, dsh-chrome-cft, linux, wsl, dsh-signed-in-claude, desktop-keychain]`;
    `workflow_dispatch` of `harness-scenarios.yml`.
- **Secrets**:
  - Key Vault `kv-forge-dsh-m4`, entry `dsh-m4-lab-runner-token`, via ADO variable group
    `forge-dsh-m4-lab`.
  - GitHub environment `dsh-m4-guarded`, secret `DSH_LAB_RUNNER_TOKEN`.
  - The browser lane needs no secret.
  - UISET-3's "real key" is replaced by a per-run canary key, accepted by a loopback
    OpenAI-compatible stand-in, under open question `m4-uiset3-key`. It is generated in
    the test and is not a secret.
  - UISET-4 uses the signed-in route `[binding]`.
- **Pre-test bootstrap**:
  - **Browser lane:** build `$DSH_BIN`.
  - **Guarded batches:** run `harness-gate require --stage <n>`, then the `chromium`
    preflight (launch, then `about:blank` round trip), then the signed-in route
    preflight (43.9).
- **Gate provisioning**: not applicable (lab). A missing or failing browser records
  `fail (preflight: chromium)`, and the UI step stays open. The lane never skips a
  required suite.

### Scenarios

#### Feature: Browser-lane halves (TC-28..TC-35)

- **Scenario Outline:** The live half of a UI step passes in Chromium
  ```gherkin
  @venue:browser-lane @proof:service:chromium @cred:none
  Given dsh web on loopback with a replayed session and Chromium from DSH_BROWSER
  When <action>
  Then <then>
  And the page records zero CSP violations

  Examples:
    | tc    | action                                                            | then |
    | TC-28 | a file is dropped and pasted into the composer; a row's context menu opens | the upload chip appears once; the menu opens at the row |
    | TC-29 | text, an @mention and a /command are typed in the Lexical island  | chips form, menus filter, Enter sends one user message equal to the usertext view |
    | TC-30 | a replayed turn streams                                           | cards render incrementally and equal the gate golden after the turn ends |
    | TC-31 | an xterm terminal is used and the page is reloaded                | the terminal reattaches with the same screen |
    | TC-32 | a setting is edited and saved                                     | the card says applied with no host restart |
    | TC-33 | a job and a workflow are cancelled from the work view             | both end cancelled and the view updates without reload |
    | TC-34 | the first-run flow is completed in the page                       | the app shell loads and first-run does not reappear |
    | TC-35 | the shell loads cold                                              | no CSP violation and the recorder evidence is attached |
  ```
- **Scenario:** A lane run that executed no TestLane test is a failure
  ```gherkin
  @venue:browser-lane @proof:golden @edge
  Given the lane's test2json output lane.json
  When the lane result is computed
  Then it is "pass" only if lane.json has at least one "pass" event for a test named TestLane* and no "fail" event
  And the per-TC pass count is attached to the evidence (one TestLane subtest per TC-28..TC-35 row, eight in all)
  And a lane.json from "go test -tags lane" (the wrong tag), which holds no TestLane event, is recorded "fail", not "pass"
  ```
- **Scenario:** The Firefox checklist is recorded, never skipped
  ```gherkin
  @venue:browser-lane @edge
  Given DSH_FIREFOX names Firefox ESR
  When the manual checklist is walked
  Then each item is recorded "manual pass" or "manual fail" with the tester and commit
  And a Safari row reads "not run (macos-return-stage)"
  ```

#### Feature: One session list across tabs and processes (DH-E-UISIDE-1, batch 42.8)

- **Scenario:** Two tabs and a second process keep one list
  ```gherkin
  @DH-E-UISIDE-1 @TC-31 @venue:guarded @proof:service:chromium @cred:none
  Given dsh web on loopback, Chromium tabs A and B as owner, two workspaces, a replayed long turn and a failing one
  When A creates a session and sends a prompt while B is on another session, and A is hidden until the turn ends
  Then B shows the new row as running without reload, and both tabs show it unread with no acknowledgement sent until A is shown
  When B marks unread, renames, pins and moves the session down
  Then each change appears in A, and the failed session carries the failure mark
  When A archives a running session, cancels, chooses "stop and archive", then undoes
  And dsh run from a shell creates a third session, the host restarts, and B deletes a session
  Then every tab shows the same list with unread, pin and order persisted across the restart
  And the arrow keys, Home, End, Right and Left drive the list from the keyboard alone
  And at a wide width the panel is docked and at a narrow width it is an overlay
  ```

#### Feature: Context menus and shortcuts (DH-E-UIKIT-4, batch 42.8)

- **Scenario:** Menus show what is allowed and shortcuts can be changed
  ```gherkin
  @DH-E-UIKIT-4 @TC-28 @venue:guarded @proof:service:chromium @cred:none
  Given two session contributions, one of which sleeps past the menu timeout
  When the row is right-clicked and opened with Shift+F10, and a text field is right-clicked
  Then the menu appears within the timeout with the fast items and a row naming the omitted contribution
  And the keyboard opening is placed at the row and the text field shows the browser's own menu
  When the session is deleted from another tab and an item of the open menu is used
  Then it reports that the session no longer exists and changes nothing
  When a clashing chord is recorded and then a free one, the page reloads and the default is restored
  Then the clash is refused beside its row, the free chord works after reload and in a second tab, and the default works after restore
  ```

#### Feature: Live settings from two browsers (DH-E-UISET-1, DH-E-STORAGE-5, batch 43.9)

- **Scenario:** A setting applies without restart and a stale save keeps the draft
  ```gherkin
  @DH-E-UISET-1 @TC-32 @venue:guarded @proof:service:chromium @cred:none
  Given two dsh web processes A and B on one home, browser 1 on A in English, browser 2 on B, and a probe entry
  When browser 1 saves a new tool parallelism, browser 2 types a draft, browser 1 saves again, and browser 2 saves
  Then the first save says applied, the probe's start count is unchanged, and B shows the value within the poll interval
  And browser 2's save is refused as a conflict with the draft intact, and a second save applies
  When a value below the minimum is saved and browser 1 switches to Chinese
  Then a message appears beside the field, the file is unchanged, and every label is Chinese
  When the layer file is hand-edited with a syntax error and then corrected
  Then both hosts keep their running values, both pages name the file, line and column, and the correction applies
  ```
- **Scenario:** A settings edit changes a running host; bad edits change nothing
  ```gherkin
  @DH-E-STORAGE-5 @TC-32 @venue:guarded @proof:service:chromium @cred:none @edge
  Given a web host, a second dsh process on the home, and a launch overlay that sets one live field
  When MaxInlineTokens is changed in the page
  Then the next oversized result in both processes uses the new budget with no component restart, and the layer file holds one merge op
  When an out-of-range value is submitted and the overlay field is edited
  Then each shows a message naming the field (and the overlay) and the file is unchanged
  When two tabs save in turn and a syntax error is put in the layer file
  Then the second save is refused as stale and the syntax error is reported with file, line and column
  ```

#### Feature: A provider key never leaves the store (DH-E-UISET-3, batch 43.9)

- **Scenario:** A provider is added with a key that never appears in a page, response or log
  ```gherkin
  @DH-E-UISET-3 @TC-32 @venue:guarded @proof:service:chromium @proof:service:os-keychain @edge
  Given a fresh home, the browser network log captured, and [binding] a per-run canary key accepted by a loopback OpenAI-compatible stand-in (open question m4-uiset3-key)
  When the provider is added from the catalogue and the key stored
  Then the row shows a masked preview
  When "NAME=value" is pasted as a key
  Then it is refused and the field is empty
  When the route check, discovery and one turn run, and the route is removed with "also delete the stored key"
  Then the check is a classified success listing models, the turn completes, and route and key are gone
  And no captured response body, page source, host log or layer file contains the key
  ```

#### Feature: A plugin managed from the settings page (DH-E-UISET-4, batch 43.9)

- **Scenario:** Inspect, partial grant, change, re-approve and byte-identical removal
  ```gherkin
  @DH-E-UISET-4 @TC-32 @venue:guarded @proof:service:chromium @cred:claude-session
  Given area A22's reference plugin asking for two capabilities, an outbound-request recorder
  And [binding] the signed-in route instead of the "real model API key" in the impl.md text (D-3)
  When the directory is inspected
  Then both capabilities are shown unticked and no process starts
  When it is added with one capability ticked and the model uses both tools
  Then one process runs with one grant listed, one call succeeds and one is denied
  When a file in the directory changes
  Then the source-changed banner appears and the old copy keeps running
  When it is inspected, approved and restarted, the process is killed, and the plugin is removed
  Then the new digest runs, the exit and restart are shown, no process remains, and the directory is byte-identical
  And the recorder saw no request except to the model route
  ```

# Phase 14: Release Rehearsal, Catalogues and Known Limits (gate)

Implementation-plan Phase 9, Stages 9.1-9.5 (gate rows); impl.md DH-S-46 (GoReleaser over
`.goreleaser.dsh.yaml`, `.github/workflows/release.yml`, operator guide) and DH-S-47 (the
known-limit publication set: the 177 ledger rows with `stage: DH-S-47` plus the 2 D-7
vendor-contract rows, 179 unique ids in all; catalogues and the website build). Gate rows
are TC-36, TC-37 (unsigned rehearsal, publication checks) and TC-38. Signing, the
guarded 46.7 batch and the two live Pages deployments are Phase 15.

### Setup
- **Type**: compose
- **Compose file**: `tests/e2e/release-rehearsal-known-limits/docker-compose.yml` is named
  but deliberately not created (TEC-2: no docker). Its logical services are
  `go-toolchain` (the snapshot rehearsal and the Hugo-in-`tools/go.mod` guard, both
  `service:go-toolchain` proofs in implementation-plan Stages 9.1-9.2, so this phase is
  not `inline` under architecture TEC-1), `tempfs` and `loopback-http` (the fake vendor
  endpoint of the D-7 business-code row). The env-var-set path is the hosted CI job and
  the `release.yml` rehearsal job, which run the same commands without containers.
- **Local**: run these commands:
  - `go -C src/harness/tools test ./catalog/... ./site/...`
  - `go -C tools/harness-trace run . links docs/harness`
  - `GOWORK=off go -C tools/harness-gate run . rehearse --root ../.. --out <temp dir>`,
    which runs the GoReleaser pinned in `tools/goreleaser/go.mod` as
    `goreleaser release --snapshot --clean -f .goreleaser.dsh.yaml` into `<temp dir>/dist`
    and verifies each archive against `checksums.txt`. (`.goreleaser.dsh.yaml` is the
    repository's dsh configuration; `.goreleaser.yaml` is the Go sample's. Step 46.4
    switches on the dsh release section of `.goreleaser.dsh.yaml`, which is disabled
    until then.)
- **CI runner**: GitHub-hosted `ubuntu-latest`, job `harness` of
  `.github/workflows/ci.yml`. The `release.yml` workflow runs its `rehearsal` job on
  pull requests with no environment attached.
- **Secrets**: none. The rehearsal is unsigned, and the snapshot is not published.
- **Pre-test bootstrap**: none.
- **Gate provisioning**: `DSH_RELEASE_TAG` is unset, so `harness-gate rehearse` runs
  GoReleaser in `--snapshot` mode into `t.TempDir()` with the gate's own Go 1.27.4 and the
  GoReleaser module already pinned in `tools/goreleaser/go.mod` (no download, no docker;
  a missing toolchain is `fail (preflight: go-toolchain)`, never a skip). Hugo runs from
  the tools module. The fake vendor endpoint is an `httptest.Server` on loopback. The
  known-limits pages, the publication set and the catalogues are compared as goldens.
  Nothing reaches GitHub Releases or Pages.

### Scenarios

#### Feature: The release rehearsal compiles six targets but publishes no macOS asset (TC-37, TC-39, D-4, M4-C-11)

- **Scenario:** The snapshot rehearsal compiles every target
  ```gherkin
  @TC-37 @TC-39 @proof:service:go-toolchain @venue:gate
  Given .goreleaser.dsh.yaml and no DSH_RELEASE_TAG
  When "harness-gate rehearse" runs the snapshot into a temp dist directory
  Then dsh compiles for the six targets linux, windows and darwin on amd64 and arm64 with CGO_ENABLED=0 (INV-13)
  And every archive in the dist directory matches its line in checksums.txt
  And no step attempts to sign or publish
  ```
- **Scenario:** The public asset manifest is compiled separately and excludes darwin
  ```gherkin
  @TC-37 @proof:golden @venue:gate
  Given the dry-run release build of step 46.4
  When the public release manifest is generated
  Then it equals testdata/release/manifest.golden
  And it lists the windows/amd64, windows/arm64, linux/amd64 and linux/arm64 binaries, each with its SHA-256
  And it lists the three module tags on one commit, the licence notices, the vulnerability-check result and each non-macOS Python wheel (D-5)
  And it contains no asset whose name or platform is darwin or macos (D-4, M4-C-11)
  ```
- **Scenario:** A darwin asset in the publish list blocks publication
  ```gherkin
  @TC-37 @proof:in-process @venue:gate @edge
  Given a release step whose injected asset list contains dsh_<version>_darwin_arm64.tar.gz and a recording release client
  When the publish step evaluates
  Then it returns non-zero naming the darwin asset and the client records no create or upload call
  ```
- **Scenario:** Hugo stays out of the product module
  ```gherkin
  @TC-36 @proof:service:go-toolchain @venue:gate @edge
  Given the committed src/harness/go.mod and tools/go.mod
  When the dependency guard reads them and runs "go list -deps ./cmd/dsh"
  Then Hugo appears only in tools/go.mod and never in the dsh dependency list (M4-C-17)
  ```
- **Scenario:** The signing job cannot run outside its protected environment
  ```gherkin
  @TC-37 @proof:golden @venue:gate @edge
  Given .github/workflows/release.yml
  When the workflow is parsed
  Then the Windows signing job declares environment "release-signing", runs only on tags, and has no macOS notarisation job (46.5 excluded)
  ```

#### Feature: Wheel provenance gates publication (TC-37, D-5, M4-C-12)

- **Scenario Outline:** A change to a wheel input after S39 closure blocks publication until 39.20 is rerun
  ```gherkin
  @TC-37 @proof:in-process @venue:gate @edge
  Given an injected commit list after the S39 closure commit that touches "<changed>"
  And "<rerun>"
  When the release job's provenance check runs before 46.4 is ticked
  Then the result is "<result>"
  And when the result is blocked, the injected release client records no create call

  Examples:
    | changed                                                    | rerun                                                     | result                         |
    | src/sdk/python/harness/session.py (37.3/37.4)              | no 39.20 rerun after that commit                          | blocked naming step 39.20      |
    | the step-37.5 Go wheel tool                                | no 39.20 rerun after that commit                          | blocked naming step 39.20      |
    | the step-37.6 binary lookup verify_runtime()               | no 39.20 rerun after that commit                          | blocked naming step 39.20      |
    | the step-37.6 binary lookup verify_runtime()               | 39.20 rerun on a fresh acceptance wheel after that commit | allowed                        |
    | the Windows signing configuration only (46.6)              | no 39.20 rerun                                            | allowed                        |
  ```
- **Scenario:** Release-wheel digests are recorded beside the acceptance-wheel digests
  ```gherkin
  @TC-37 @proof:golden @venue:gate
  Given the committed evidence/DH-S-39.md and evidence/DH-S-46.md
  When the provenance check reads them
  Then every release wheel in evidence/DH-S-46.md has a file name and SHA-256
  And beside it the 39.20 acceptance-wheel file name and SHA-256 for the same platform row
  And a copy of evidence/DH-S-46.md with one platform's acceptance digest missing fails naming that platform
  ```

#### Feature: Catalogues and the website (TC-36)

- **Scenario:** The tool and command catalogues equal the binary
  ```gherkin
  @TC-36 @proof:golden @venue:gate
  Given the built binary's tool registry and command tree
  When tools/catalog regenerates the catalogues
  Then they equal the committed pages, and the Hugo site builds with no broken internal link
  ```

#### Feature: The known-limit publication set has exactly 179 unique ids (TC-38; D-7, M4-C-24, M4-DOD-5)

- **Scenario:** The publication set is the 177 ledger rows plus the 2 D-7 rows
  ```gherkin
  @TC-38 @proof:golden @venue:gate
  Given the committed merged docs/harness/trace/ledger.jsonl and its fragments
  When the tools/harness-trace publication-set builder runs
  Then it yields exactly the 177 rows with stage DH-S-47 (44 platform limits, 133 scope boundaries), including UP-DEBT-found.Q3.1 from Q3.jsonl
  And it adds exactly the 2 fixed d7Units ids, UP-DEBT-limit.packages.llm.llm-deepseek-account.4 and UP-DEBT-marker.packages/account/deepseek-account/src/protocol.ts:245, under the group "Vendor contract gaps (D-7)"
  And the set has 179 members, 179 unique ids and no duplicate
  And the member list equals testdata/limits/set.golden
  And the ledger still records both D-7 ids with stage DH-S-35 and class unresolved
  And the per-area counts for 47.1..47.15 are 6, 3, 5, 5, 8, 20, 14, 8, 26, 13, 30, 19, 3, 15, 2
  ```
- **Scenario:** A builder fed one fragment, or a duplicated D-7 id, is caught
  ```gherkin
  @TC-38 @proof:in-process @venue:gate @edge
  Given an injected ledger slice of only the K1 fragment
  When the builder runs
  Then it reports 178 ids, one short, naming the missing UP-DEBT-found.Q3.1
  Given an injected d7Units list naming one D-7 id twice
  When the builder runs
  Then it fails "duplicate id" instead of reporting 180
  ```
- **Scenario:** Every one of the 179 ids resolves to a page anchor
  ```gherkin
  @TC-38 @proof:golden @venue:gate
  Given the generated known-limits pages and the total 179 recorded in evidence/DH-S-47.md
  When the harness-trace link check runs
  Then 179 ids resolve and zero are missing
  And removing the UP-DEBT-found.Q3.1 anchor makes it fail naming that id
  ```
- **Scenario:** A vendor business code surfaces as the generic provider error (D-7 row)
  ```gherkin
  @TC-38 @proof:service:loopback-http @venue:gate
  Given a fake vendor endpoint on loopback returning HTTP 200 with business code 40001
  When a turn calls the provider
  Then the turn ends with the generic provider error showing 40001 and no code-specific text
  ```
- **Scenario:** A row without a link fails the build
  ```gherkin
  @TC-38 @proof:golden @venue:gate @edge
  Given a copy of the data with one row's link removed
  When the link check runs
  Then it fails naming the row id
  ```

#### Feature: Every one of the 179 rows is observed on its own platform before DH-S-47 is built (TC-38; M4-C-21, M4-DOD-5)

Publication (the set, the anchors and the Pages deployment) is not enough to close
DH-S-47. The closure check in `tools/harness-gate/closure` reads the DH-S-47 exit table
(`evidence/DH-S-47.md`): one row per id with unit id, `platform`
(`linux`, `windows`, `macos`, `linux+windows`, `macos+windows`, `any`), page anchor, product surface,
asserting test, and observation run id(s) or `not run (macos-return-stage)`. It also reads
the run index of `evidence/DH-S-32.md`, `evidence/DH-S-39.md` and `evidence/DH-S-47.md`,
which maps each run id to the platform it ran on. The rows below run on copies of the
exit table in `t.TempDir()` (`service:tempfs`, already listed in this phase's compose
services) and on the committed table (`golden`).

- **Scenario:** The committed exit table closes DH-S-47 only with complete own-platform evidence
  ```gherkin
  @TC-38 @proof:golden @venue:gate
  Given the committed evidence/DH-S-47.md exit table and the committed run indexes
  When the closure check evaluates DH-S-47
  Then the table has exactly the 179 ids of testdata/limits/set.golden, each once
  And every linux and any row cites a run id whose run index platform is the WSL lane
  And every windows row cites a run id whose platform is the Windows host, either new or reused from DH-S-32/DH-S-39 with the cited output showing the same behaviour
  And every linux+windows row cites one Linux run id and one Windows run id
  And every macos+windows row cites one Windows run id and records its macOS half "not run (macos-return-stage)"
  And every macos row reads "not run (macos-return-stage)", cites no run id, and is excluded rather than counted as a pass (D-2)
  And every row with a product surface names an asserting test that "go test -list" finds in the repository
  And both D-7 rows cite their own observation run ids
  And only then is DH-S-47 reported closable
  ```
- **Scenario Outline:** Missing or wrong-platform evidence keeps DH-S-47 open
  ```gherkin
  @TC-38 @proof:service:tempfs @venue:gate @edge
  Given a copy of the committed exit table in t.TempDir() changed so that "<defect>"
  When the closure check evaluates DH-S-47
  Then it reports DH-S-47 open, naming "<named>"
  And DH-S-47 may not be set built, and DH-S-48 may not start

  Examples:
    | defect                                                                     | named                                            |
    | a windows row cites only a WSL run id                                      | the row id and "wrong platform: linux for windows" |
    | a linux+windows row cites only a Windows run id                            | the row id and "missing platform: linux"         |
    | a linux row has no observation run id                                      | the row id and "missing observation"             |
    | a macos row cites a run id instead of not run (macos-return-stage)        | the row id and "macos row must be not run"       |
    | a row's asserting test is renamed so it no longer exists                   | the row id and the missing test name             |
    | a cited run id is absent from every run index                              | the row id and the unknown run id                |
    | one D-7 row is deleted from the table (179 rows)                           | the missing D-7 id                               |
  ```
- **Scenario:** Corrected evidence reopens nothing and closes the stage
  ```gherkin
  @TC-38 @proof:service:tempfs @venue:gate
  Given the copy where the windows row cited only a WSL run id
  When that row is changed to cite a Windows-host run id reused from DH-S-39, and the macos row to "not run (macos-return-stage)"
  Then the closure check reports DH-S-47 closable
  ```

# Phase 15: Signed Windows Release and Publication (impl.md 46.6, 46.7)

Implementation-plan Stage 9.1 (first Pages deployment), Stage 9.2 and Stage 9.5 (Pages
redeployment). Step 46.6 signs the Windows binaries in the protected environment (D-4).
The guarded batch 46.7 runs DH-E-ELECTRONBUILDER-2 (install, reinstall-upgrade and
uninstall) on a clean Windows VM. Step 46.5 (macOS signing and notarisation) is
`not run (macos-return-stage)` under D-2 and D-4, and no macOS asset is published
(M4-C-11). GitHub Pages is deployed twice (M4-DOD-4): first at DH-S-46 with the
catalogues, the protocol reference and the operator guide, without waiting for any
DH-S-47 page; then again at DH-S-47 with the 179-id known-limits pages.

### Setup
- **Type**: lab-bare-metal
- **Local**: signing is not run locally. For 46.7, on the clean Windows VM restored
  from snapshot, run
  `harness-gate guarded --story harness:DSH-M4 --stage DH-S-46 --lane win-clean --release $DSH_RELEASE_TAG`.
- **CI runner**:
  - **Signing:** the `sign-windows` job of `.github/workflows/release.yml` on GitHub-hosted
    `windows-latest`, bound to environment `release-signing`, which has required
    reviewers.
  - **46.7:** ADO agent pool `forge-lab-hw`; GitHub self-hosted labels
    `[self-hosted, forge-lab-hw, windows, clean-vm, standard-user, dsh-m4-guarded]`.
  - **DH-S-47 observations:** the same `forge-lab-hw` pool, labels
    `[self-hosted, forge-lab-hw, windows, dsh-m4-guarded]` for the Windows host, and
    `[self-hosted, forge-lab-hw, linux, wsl, dsh-m4-guarded]` for the WSL lane with bwrap;
    each run is started with `harness-gate guarded --story harness:DSH-M4 --stage DH-S-47 --lane win|wsl --release $DSH_RELEASE_TAG`.
- **Secrets**:
  - Azure Key Vault `kv-forge-dsh-m4`, entries `dsh-m4-signing-cert` (the Authenticode
    certificate, used through the vault's signing operation and never exported) and
    `dsh-m4-lab-runner-token`, via ADO variable group `forge-dsh-m4-release`.
  - GitHub environment `release-signing`, secrets `AZURE_KEYVAULT_URI`,
    `AZURE_CLIENT_ID`, `AZURE_TENANT_ID` and `SIGNING_CERT_NAME` (OIDC federation, no
    client secret).
  - GitHub environment `dsh-m4-guarded`, secret `DSH_LAB_RUNNER_TOKEN`.
  - Pages publishing uses the workflow's `GITHUB_TOKEN` with `pages: write`.
- **Pre-test bootstrap**: the following run in order:
  1. Tag the release candidate.
  2. `release.yml` builds the candidate and the reviewer approves the `release-signing`
     environment.
  3. The signed draft release is created.
  4. For 46.7, restore the VM snapshot and run the preflights `clean-vm` (no dsh on
     PATH, no prior Start-menu entry) and `signing-identity` (draft assets of both
     `DSH_UPGRADE_FROM_TAG` and `DSH_RELEASE_TAG` downloadable and signed).
  5. For the Pages rows, a HEAD request on `DSH_PAGES_URL` (preflight `website-host`).
- **Gate provisioning**: not applicable (lab). A missing VM, draft or site records
  `fail (preflight: clean-vm|signing-identity|website-host|windows-host|linux-wsl)`, and the step stays open.

### Scenarios

#### Feature: Only Windows binaries are signed, inside the protected environment (D-4)

- **Scenario:** The signing job waits for a reviewer and signs every Windows binary
  ```gherkin
  @TC-37 @venue:guarded @proof:service:signing-identity
  Given a release tag and the release-signing environment with required reviewers
  When release.yml runs
  Then the sign-windows job waits for approval before it can read the vault
  And after approval every dsh.exe in the Windows archives passes "signtool verify /pa" with a timestamp
  And the checksums file is regenerated after signing and matches the uploaded assets
  And no Linux artefact is signed, no darwin artefact exists in the release, and no notarisation step exists
  ```
- **Scenario:** The certificate never reaches a log or an artefact
  ```gherkin
  @venue:guarded @edge
  Given the completed release run
  When its logs and artefacts are searched for the certificate thumbprint's private material and the vault token
  Then neither is found, and the job used OIDC with no stored client secret
  ```

#### Feature: A signed dsh.exe installs, upgrades and uninstalls for a standard user (DH-E-ELECTRONBUILDER-2, batch 46.7)

- **Scenario:** Install the older signed candidate as a standard user
  ```gherkin
  @DH-E-ELECTRONBUILDER-2 @TC-37 @venue:guarded @platform:windows @proof:service:clean-vm @cred:none
  Given a clean Windows VM with a standard account and a harness home seeded with one session
  And the harness-home listing and the session database SHA-256 recorded before install
  When the tester downloads the DSH_UPGRADE_FROM_TAG Windows archive through a browser and installs it in the user's profile as the operator guide says
  Then the OS shows the expected publisher and no unknown-publisher warning, and no elevation prompt appears
  And Get-AuthenticodeSignature reports Valid for dsh.exe, with a timestamp
  And "dsh --version" prints the DSH_UPGRADE_FROM_TAG version and "dsh session list" shows the seeded session
  ```
- **Scenario:** Reinstall-upgrade to the newer signed candidate keeps the session
  ```gherkin
  @DH-E-ELECTRONBUILDER-2 @TC-37 @venue:guarded @platform:windows @proof:service:clean-vm @cred:none @edge
  Given the older candidate installed and its web UI started and stopped once
  When the tester installs the DSH_RELEASE_TAG archive over it as the operator guide's upgrade section says
  Then "dsh --version" prints the DSH_RELEASE_TAG version, and only one dsh.exe exists on PATH
  And Get-AuthenticodeSignature reports Valid for the new dsh.exe
  And "dsh session list" still shows the seeded session, which opens and shows its earlier messages
  And no elevation prompt appeared
  ```
- **Scenario:** Uninstall removes the program and leaves the harness home
  ```gherkin
  @DH-E-ELECTRONBUILDER-2 @TC-37 @venue:guarded @platform:windows @proof:service:clean-vm @cred:none
  Given the upgraded candidate installed
  When the tester uninstalls it as the operator guide's uninstall section says
  Then dsh.exe is gone, and no registry entry, Start-menu entry or scheme registration created by dsh exists
  And the after-listing of the harness home equals the before-listing apart from the session's own new rows
  And the seeded session is still present in the session database
  And the evidence records both release tags' asset checksums, the signing identity and both listings
  ```

#### Feature: First GitHub Pages deployment at DH-S-46 (M4-DOD-4, Stage 9.1)

- **Scenario:** The initial site is live without any DH-S-47 page
  ```gherkin
  @venue:guarded @proof:service:website-host
  Given the Pages workflow run for the DH-S-46 commit, before any DH-S-47 known-limits page exists
  When DSH_PAGES_URL is fetched
  Then it returns 200, the index links the operator guide, the catalogues and the protocol reference
  And the deployed commit equals the one recorded in evidence/DH-S-46.md
  And the deployment is not blocked by the missing known-limits pages, which the index does not yet link
  ```

#### Feature: The public GitHub Release (D-4, D-5, M4-C-11)

- **Scenario:** The release carries exactly the manifest assets and no macOS asset
  ```gherkin
  @venue:guarded @proof:service:signing-identity
  Given 46.7 passed on the draft and the wheel-provenance check passed
  When the draft is published as the GitHub Release of DSH_RELEASE_TAG
  Then the asset list equals the dry-run manifest of Phase 14: signed Windows archives, Linux archives, checksums.txt and the non-macOS Python wheels (D-5)
  And no asset name contains darwin or macos
  And evidence/DH-S-46.md lists each release wheel's SHA-256 beside its 39.20 acceptance-wheel SHA-256
  And the draft acceptance release is deleted once 46.4 is ticked
  ```

#### Feature: Known-limit rows are observed against the release candidate on their own platform (M4-C-21, Stages 9.3-9.4)

- **Scenario:** Each observation run records its platform, command and observed text
  ```gherkin
  @TC-38 @venue:guarded @proof:service:linux-wsl @proof:service:windows-host @cred:none
  Given the release candidate DSH_RELEASE_TAG installed on the WSL lane with bwrap and on the Windows host
  When the DH-S-47 observation batch runs one check per row whose platform is that machine's
  Then each observation in evidence/DH-S-47.md records the run id, the platform, the command and the observed text
  And "dsh sandbox status" prints "partial", one line per exposure on the 47.7 page for that platform, and the DH-ADR-SANDBOX-11 statement on both machines
  And a cancelled detached tool reports "outcome unknown" and read_file of a Latin-1 file fails with the UTF-8-only message
  And the composer offers no reasoning-effort selector, and a vendor business code returns the generic provider error carrying the code (both D-7 rows)
  ```
- **Scenario:** A wrong limit text is sent back, not edited, and the stage stays open
  ```gherkin
  @TC-38 @venue:guarded @edge
  Given an observation whose observed text differs from the row's page text
  When the observation is recorded
  Then the row's observation is "fail" naming its area specification, the page text is not edited in DH-S-47
  And the closure check reports DH-S-47 open until the area specification is corrected and the row is observed again
  ```
- **Scenario:** An unreachable observation machine fails the preflight, never skips
  ```gherkin
  @TC-38 @venue:guarded @edge
  Given the Windows host runner is offline
  When the DH-S-47 observation batch starts
  Then every windows and linux+windows row records "fail (preflight: windows-host)" unless it cites an existing DH-S-32/DH-S-39 Windows run id
  And DH-S-47 stays open
  ```

#### Feature: Pages redeployment at DH-S-47 (M4-DOD-4, M4-DOD-5, Stage 9.5)

- **Scenario:** The second deployment adds the 179-id known-limits pages
  ```gherkin
  @venue:guarded @proof:service:website-host
  Given the first deployment recorded in evidence/DH-S-46.md and the DH-S-47 known-limits pages built
  When the Pages workflow redeploys from the DH-S-47 commit
  Then the known-limits index at DSH_PAGES_URL returns 200 and lists every area group and the "Vendor contract gaps (D-7)" group
  And the pages carry 179 unique ids, each resolving to an anchor
  And the deployed commit differs from the first deployment's and equals the one recorded in evidence/DH-S-47.md
  And the operator guide from the first deployment is still served
  And DH-S-47 is set built only after this deployment AND the Phase 14 closure check reports every one of the 179 rows observed on its own platform (or macos rows not run)
  ```

# Phase 16: UI and Release-Candidate Acceptance (DH-S-48)

Implementation-plan Phase 10, Stages 10.1-10.4; impl.md steps 48.1-48.15; TC-53..TC-58.
These are the 40 rows of slice SL-3, run against the signed release candidate in real
browsers. Every row is keyless (D-3): it uses the signed-in route or replay where the
row says so. ELECTRONBUILDER-1 (macOS signing and notarisation) and every Safari half
are `not run (macos-return-stage)`. WEBAPP-6 and UICONV-7 run on the reference runner.
Their first recorded run writes the budget file (metadata `budgets: calibrated`, not a
result), and a second run checked against those budgets must `pass` before closure.

### Setup
- **Type**: lab-bare-metal
- **Local**: on each lab machine with the candidate installed from the draft release,
  run
  `harness-gate acceptance --story harness:DSH-M4 --stage DH-S-48 --step 48.<n> --lane win|wsl --run $DSH_ACCEPTANCE_RUN`.
  Chromium is `DSH_BROWSER`, and Firefox (`DSH_FIREFOX`) is walked as the manual
  checklist.
- **CI runner**: ADO agent pool `forge-lab-hw`. GitHub self-hosted labels:
  - `[self-hosted, forge-lab-hw, dsh-m4-acceptance, windows, dsh-chrome-cft, dsh-signed-in-claude]`
  - `[self-hosted, forge-lab-hw, dsh-m4-acceptance, linux, wsl, dsh-chrome-cft, dsh-signed-in-claude]`
  - `[self-hosted, forge-lab-hw, dsh-m4-acceptance, reference-runner]` (WEBAPP-6, UICONV-7)
  - `[..., no-tzdata]` (JOBS-6, UTIL-3)
  - `[..., libreoffice]` (UISIDE-2)

  Runs use `workflow_dispatch` of `harness-scenarios.yml` with `stage: DH-S-48`.
- **Secrets**:
  - Key Vault `kv-forge-dsh-m4`, entry `dsh-m4-lab-runner-token`, via ADO variable group
    `forge-dsh-m4-lab`.
  - GitHub environment `dsh-m4-acceptance`, secret `DSH_LAB_RUNNER_TOKEN`.
  - No model key, no owner key and no vendor key are used.
  - BUNDLE-1's "own key" and UICHAT-4's pasted credential are per-run canary values
    accepted by a loopback OpenAI-compatible stand-in `[binding]`.
- **Pre-test bootstrap**:
  1. Run `harness-gate entry --story harness:DSH-M4`.
  2. Confirm DH-S-39 is closed and guarded 42.8, 43.9 and 46.7 have passed.
  3. Install the candidate from the draft release named by `DSH_RELEASE_TAG`.
  4. Run the preflights `chromium`, `model-route-claude-code`, `libreoffice` (UISIDE-2),
     `reference-runner` (CPU model and governor recorded) and the logging proxy
     (LLM-5).
- **Gate provisioning**: not applicable (lab). Failed preflights write
  `fail (preflight: <service>)`. A replay run never passes a real-model row.

### Scenarios

#### Feature: Every DH-S-48 row runs in a real browser against the candidate

- **Scenario Outline:** A DH-S-48 row is run and recorded
  ```gherkin
  @TC-53..TC-58 @venue:acceptance @proof:service:chromium
  Given the signed release candidate on <platforms> with a fresh home and Chromium from DSH_BROWSER
  And the credential kind <cred>
  When <id> runs
  Then <then>
  And the page records zero CSP violations and the evidence row records result, browser, platform, commit and run id

  Examples:
    | id                     | platforms        | cred           | then |
    | DH-E-API-3             | Windows, Linux   | none           | a person's terminal survives reload, input works, and after close no process of either terminal remains |
    | DH-E-API-4             | Windows, Linux   | none           | the preview and tree refresh after an outside edit without reload; range answers are partial with a matching version |
    | DH-E-API-5             | Windows, Linux   | none (no-model, authored DH-S-16) | disabling jobs replaces the roster with "unavailable", jobs URLs answer 404, the stream continues; re-enabling restores it |
    | DH-E-BUNDLE-1          | Windows, Linux   | none [binding] | the one-shot job uses its environment canary key and leaves the saved key unchanged; resume uses the standard tools; the header lists the lean tools |
    | DH-E-BUNDLE-2          | Windows, Linux   | claude-session | two presets show different tool sets; an edit during a turn keeps the web tool for that turn; the third session lacks it |
    | DH-E-BUNDLE-4          | Windows, Linux   | none           | no start-up report holds an issue; shell stack matches the system; office and computer-use report unavailable; nothing is downloaded |
    | DH-E-ELECTRONBUILDER-1 | macOS            | -              | not run (macos-return-stage) |
    | DH-E-EXEC-9            | Windows, Linux   | none           | the page equals the host screen after open and reload; one reply to the program's query; a throttled tab is restored from a snapshot |
    | DH-E-FS-6              | Windows, Linux   | claude-session | changed and presented files show counts and hunks before and after restart; outside edit says changed; deletion says deleted |
    | DH-E-GOUISTACK-3       | Windows, Linux   | none           | hostile content on real pages and in the terminal is text or inert; no request it asked for is made |
    | DH-E-GOUISTACK-4       | Windows, Linux (Chrome, Edge; Firefox manual; Safari not run) | none | dsh opens one tab in the default browser showing the session after the token exchange |
    | DH-E-HOST-6            | Windows, Linux   | none           | the inventory shows the plugin directory, name, version, both requested capabilities, one grant and running; restart and last exit appear live |
    | DH-E-JOBS-5            | Windows, Linux   | claude-session | while plan mode is on every write is plan/read-only and shell writes fail inside the sandbox; after approval in the browser writes succeed |
    | DH-E-JOBS-6            | Windows no-tzdata | none          | the zoned schedule is accepted, its next occurrence equals the published rule, the status names embedded zone data |
    | DH-E-LEXICAL-1         | Windows, Linux   | none           | the composer island under the real page policy: chips, selection, paste, IME and undo behave as specified with zero policy violations |
    | DH-E-LLM-5             | Windows, Linux   | claude-session | the proxy sees one listing request on use, none idle, User-Agent dsh and no identifying header; exactly the enabled items appear |
    | DH-E-UICHAT-1          | Windows, Linux   | none           | every module loads from the host, one chip with the caret after it, removed whole and restored, paste is plain |
    | DH-E-UICHAT-2          | Windows, Linux   | none           | a message sent during a turn appears once in both tabs; queue and steering rows follow host order; resend after a lost connection is not duplicated |
    | DH-E-UICHAT-3          | Windows, Linux   | none           | picked, dropped and pasted files become chips with progress; refusals name the reason and store nothing; Retry completes a cut transfer |
    | DH-E-UICHAT-4          | Windows, Linux   | none [binding] | a pasted canary credential is masked in transcript, list and rail; reveal then reload masks again; the export holds the original |
    | DH-E-UICONV-2          | Windows, Linux   | none           | hostile model and tool output is visible as text; no requested fetch happens; the stream cursor is intact |
    | DH-E-UICONV-3          | Windows, Linux   | none           | a remote image is fetched once, only after the click, without cookie or referrer; a private address is refused by default |
    | DH-E-UICONV-6          | Windows, Linux   | claude-session | a timed question, a plan review and a goal are handled from the page; no file changes while plan mode is enforced |
    | DH-E-UICONV-7          | reference runner | none           | timings, element counts, bytes per frame and host CPU are recorded; a budget-checked run (after the calibration run, if any) is within every budget; a run over a budget fails |
    | DH-E-UICORE-4          | Windows, Linux   | none           | the UI switches to Chinese with lang set; uploads show progress and survive a reload |
    | DH-E-UIKIT-3           | Windows, Linux   | none           | the centre is never narrower than 400 px; widths persist across reload; the terminal socket is never closed while panes move |
    | DH-E-UISET-6           | Windows, Linux   | claude-session | a preset switch states and revokes the session grant; a workspace skill is listed, updated on disk and called |
    | DH-E-UISIDE-2          | Windows, Linux (+LibreOffice) | none | large levels are cut and say so; line 15,000 opens alone; the PDF draws three pages; with LibreOffice an office preview renders |
    | DH-E-UISIDE-3          | Windows, Linux   | none           | a terminal fits, keeps its colours across tab switch and reload, reconnects, and is shared by two windows |
    | DH-E-UISIDE-5          | Windows, Linux   | none           | a hostile file in preview runs no script and reaches no route with the mode off; the page outside the frame is unchanged |
    | DH-E-UIWORK-1          | Windows, Linux   | claude-session | the trajectory shows running calls live, every step once in order after the cut, and matches the exported log one to one |
    | DH-E-UIWORK-3          | Windows, Linux   | none           | an invalid expression is refused at its field; the 02:30 preview names the skipped date; a stale save is refused |
    | DH-E-UIWORK-4          | Windows, Linux   | claude-session | deliverables list three files with counts, label the shell-created one other, survive restart, and say when a file changed |
    | DH-E-UIWORK-5          | Windows, Linux   | claude-session | the minimal preset is chosen for a blank session, the first request carries its schemas, then the chip is locked (409 agentpreset/locked) |
    | DH-E-UTIL-3            | Windows no-tzdata | none          | the spring date has no occurrence, the autumn date one at the earlier instant; a diagnostic names embedded zone data |
    | DH-E-VIEW-6            | Windows, Linux   | none           | search in two scripts finds the right events; the export shows complete with one omission named in its manifest; the transcript copy is exact |
    | DH-E-WEBAPP-1          | Windows, Linux   | claude-session | one tab opens on setup in the browser's language with no token in the address and no cross-origin request, then reaches a first answer |
    | DH-E-WEBAPP-2          | Windows, Linux   | claude-session | closing tabs keeps the host running; reopening finds the same host with no second listener; stop asks and names running agents |
    | DH-E-WEBAPP-4          | Windows, Linux   | none           | the installed web app opens in its own window under the same cookie with no service worker; a hidden UI asks for attention |
    | DH-E-WEBAPP-6          | reference runner | claude-session | each median is under its DH-ADR-WEBAPP-7 constant; typing overlaps the reply; the page ends after the 241st turn; raw samples are reported |
  ```

#### Feature: Calibrated budgets are recorded as metadata and then enforced

- **Scenario:** The calibration run records budgets but cannot close the row
  ```gherkin
  @DH-E-UICONV-7 @DH-E-WEBAPP-6 @venue:acceptance @edge
  Given no committed budget file for the reference runner
  When the first run completes
  Then the budgets are written with the runner's CPU model and governor
  And the evidence column "budgets" reads "calibrated (run <id>)"
  And the row's result is a value from the closed result vocabulary, never "calibration"
  And the closure check reports the row open, "budget-checked pass missing"
  ```
- **Scenario:** A later budget-checked run must pass before DH-S-48 closes
  ```gherkin
  @DH-E-UICONV-7 @DH-E-WEBAPP-6 @venue:acceptance
  Given the committed budget file from the calibration run
  When a later run on the same reference runner stays within every budget
  Then the row records "pass" with "budgets: checked against run <id>" and the closure check counts it
  When a later run exceeds one budget by more than its tolerance
  Then the row records "fail" naming the metric, the budget and the measured value
  ```

# Phase 17: M4 Closure and Enabling Table

Implementation-plan Stage 10.5. This phase writes the DH-S-48 closure record, the
per-feature, per-platform enabling table, and the check that M4 is reached. It also
covers the authoring checks for the nine scenarios that M4 authors but later stages run
(tech-spec sec. 4.3).

### Setup
- **Type**: inline
- **Local**: `go -C tools/harness-gate test -race ./closure/... ./acceptance/...` and
  `go -C tools/harness-gate run . closure --story harness:DSH-M4`.
- **CI runner**: GitHub-hosted `ubuntu-latest`, job `harness` of `.github/workflows/ci.yml`.
- **Secrets**: none.
- **Pre-test bootstrap**: none.
- **Gate provisioning**: the closure check reads committed evidence files and golden
  fixture copies in `tools/harness-gate/testdata/closure/m4/`. Mutated copies are
  written to `t.TempDir()`. No service is used.

### Scenarios

#### Feature: M4 is reached only on complete evidence

- **Scenario:** M4 closes when all three acceptance stages and all guarded batches pass
  ```gherkin
  @proof:golden @venue:gate
  Given evidence for DH-S-32 (17), DH-S-39 (44) and DH-S-48 (40), and 23 guarded rows, all required rows pass
  When "harness-gate closure --story harness:DSH-M4" runs
  Then it prints "M4 reached" with the excluded macOS rows listed separately
  And slices SL-1, SL-2 and SL-3 are marked complete
  ```
- **Scenario:** One open row keeps M4 open
  ```gherkin
  @proof:golden @venue:gate @edge
  Given the same evidence with DH-E-UISET-3 "fail (preflight: chromium)"
  When the closure check runs
  Then it exits non-zero naming DH-S-43, step 43.9 and DH-E-UISET-3
  ```

#### Feature: The enabling table follows evidence, not intent

- **Scenario:** A feature is enabled per platform only by a passing row
  ```gherkin
  @proof:golden @venue:gate
  Given docs/stories/harness-DSH-M4/evidence/enabling-table.md regenerated from the records
  When it is compared with the committed copy
  Then every feature is enabled on Windows and Linux only where its proving rows pass
  And every feature is disabled on macOS (D-2)
  And a feature whose proving row failed is disabled with the row id as its reason
  ```

#### Feature: Scenarios authored now and run later are complete texts

- **Scenario Outline:** An authored-only scenario is present, complete and scheduled
  ```gherkin
  @proof:golden @venue:gate
  Given the acceptance index and the area spec text of <id>
  When the authoring check runs
  Then <id> has Given, When, Then and Cleanup paragraphs and is scheduled at <runs-at>
  And it has no M4 evidence row and does not count toward M4 closure

  Examples:
    | id              | runs-at  |
    | DH-E-SUBAGENT-7 | 54.7     |
    | DH-E-CONNECT-2  | DH-S-58  |
    | DH-E-UISET-2    | DH-S-58  |
    | DH-E-UIWORK-2   | DH-S-58  |
    | DH-E-UISIDE-4   | DH-S-58  |
    | DH-E-CONNECT-3  | 52.14    |
    | DH-E-EXT-3      | 52.14    |
    | DH-E-UISET-5    | 52.14    |
    # DH-E-HUMAN-4 (was DH-S-51): withdrawn by DH-ADR-41, not authored or run
    | DH-E-WEBAPP-3   | 50.9     |
  ```

## Traceability summary

| DH-E group | Count | Phase | Result rows |
| --- | --- | --- | --- |
| Guarded 23.14 | 1 | 3 | 1 |
| Guarded 27.8, 27.9, 28.3 | 8 | 5 | 8 |
| Guarded 30.8 | 1 | 7 | 1 |
| Guarded 34.9, 35.7, 38.4 | 6 | 10 | 6 (macOS halves excluded) |
| Guarded 42.8, 43.9 | 6 | 13 | 6 |
| Guarded 46.7 | 1 | 15 | 1 |
| DH-S-32 | 17 | 8 | 17 (UTIL-4 macOS half excluded) |
| DH-S-39 | 44 | 11 | 40 required, 4 excluded |
| DH-S-48 | 40 | 16 | 39 required, 1 excluded |
| Authored only | 9 | 17 | 0 (authoring check only) |

