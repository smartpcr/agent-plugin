---
title: "dsh M2 closure -- code gaps for the guarded and acceptance runs"
storyId: "harness:DSH-M2-GAPS"
---

> Plan notes (read before ticking anything in this file):
>
> - This plan builds the ten code gaps G1 to G10 of the owner-reviewed M2 closure plan
>   (part C3). Component ids (K1 to K23), invariants (INV-G1 to INV-G9) and proof
>   strategies are those of [architecture.md](architecture.md) (sec. 3.1, sec. 7 and
>   "Test & Environment Contract"); scope per gap is [tech-spec.md](tech-spec.md) sec. 3.
>   This file adds the stage order, the PR-sized steps and the pass/fail checks.
> - One gap per stage. The only cross-gap dependencies are the five stated ones
>   (architecture.md sec. 3.3): G3 on G1, G6 on G3, G7 on G3 and G6, G10 on G2. G2, G4,
>   G5, G8 and G9 are independent and may start on day one.
> - Binding on every stage (operator pins 1 and 2, M2-DEC-1): no stage runs an M2
>   scenario as evidence, writes under `docs/stories/harness-DSH-M2/evidence/`
>   (DH-S-1..DH-S-18 status lines, rows, manual checks, owner defaults), edits either
>   `closure.md`, or changes built-through or impl.md ticks. Lanes (`win.ps1`, `wsl.sh`),
>   the guarded batch, S17 and S18 are operator runs outside this story and are never a
>   stage's acceptance.
> - Acceptance of every stage is its own tests below plus the existing `harness-gate`
>   default gates (gofmt, vet with the project analyzers, race/shuffle test, coverage,
>   trace, scenario-index, policy-text, budget, cross-compile) on the changed packages.
>   The gate host has no docker and no provisioned services; the only `service:` kinds
>   used are the gate-local `service:filesystem`, `service:os-process`,
>   `service:go-toolchain`, `service:sqlite` and `service:loopback-http` of the Test &
>   Environment Contract. No scenario in this file uses `lab`.
> - Every stage lands as one revertible commit (architecture.md sec. 8.4). Revert order
>   for the dependent chain is G7, then G6, then G3, then G1; G10 before G2.

# Phase 1: Model routes and replay

## Dependencies
- _none -- start phase_

## Stage 1.1: Claude Code release route

Gap G1 (record line DH-S-16.md:95-99, `dh-s-16-claude-route`). Components K1, K2, K23.
Precondition already discharged by the design (tech-spec.md sec. 3.1): `testhook.go:74-81`
says "No release build mounts the route yet", areas/llm.md DH-D-LLM-12 is P0 and says
the route is "registered by a configuration layer", and
`policy.Config.UnconfinedHelpers` exists so a compiled-in item can carry the exemption.
The testhook-only wiring was a sequencing artefact, not a product decision, so no
question is raised; the tradeoff is risk R-1 / TS-R-1.

### Implementation Steps
- [ ] Extract the recorded-line player from `src/harness/internal/llm/provider/claudecode/standin_test.go` into a new library `src/harness/internal/testkit/claudestandin` (same `STANDIN_FIXTURE`, `STANDIN_RECORD`, ... environment contract, same reading of `claudecode/testdata/*.jsonl`) and switch the `claudecode` package tests to call it, with no change to their fixtures or assertions (K23 library half).
- [ ] Add `src/harness/internal/testkit/claudestandin/cmd/claude-standin` (`//go:build e2e`) as a `main` that runs the library, so a test can `go build -tags e2e` it and name its absolute path as a route `program` (K23 program half).
- [ ] Add `src/harness/internal/boot/builtin/routes.go` with release item `llm.claude-code`: decode `routes.ClaudeCodeConfig{Program, Models, TempDir, Env, MaxConcurrent}` (architecture.md sec. 4.1; no `Sandbox` field), refuse an `env` name that is a stored secret name, inject `llm.RuntimeKey` and `human.secrets`, map onto `claudecode.Config` and register `claudecode.Route(cfg)` on the runtime as an effect (K1). Add it to `builtin.LLM()` beside `llm.runtime`; leave `llm.testkit-claude-code` in `testhook.go` untouched.
- [ ] In the same item build its own `policy.New(policy.Config{UnconfinedHelpers: {claudecode.RouteID: "the signed-in Claude Code client needs its own configuration home and network (DH-D-LLM-12, DH-ADR-LLM-10)"}})` resolver, so `claude-code` is the only unconfined helper kind a release item compiles in (INV-G2).
- [ ] Regenerate `src/harness/internal/boot/catalog/testdata/catalog.golden` with `-update` (one new `llm.claude-code` row, review the diff row by row) and add one row for `llm.claude-code` to `src/harness/internal/boot/profile/bundles/optional.yml` so `profile.Coverage` passes and no shipped profile mounts it (K2, INV-G1).
- [ ] Commit the selection layer as test data `src/harness/internal/boot/builtin/testdata/claude-code-select.yml`. `dsh headless` has no `--model` flag (`internal/cli/headless/args.go:27-29`); a run's route and model are `cli.headless`'s config `route` / `model` (`internal/cli/headless/component.go:50-56`, resolved in `run.go:347-358`). The layer therefore (a) inserts `{id: claude, name: llm.claude-code, config: {program: "{program}", models: ["{model}"], env: {STANDIN_FIXTURE: "{fixture}"}}}` and (b) merges `{id: cli.headless, name: cli.headless, merge: {route: claude-code, model: "{model}"}}` (the same merge form `bundles/headless.yml` uses for `human.secrets`). No headless flag is added by this stage.
- [ ] Add the release-binary test `TestReleaseClaudeCodeRouteAnswersHeadless` in `internal/boot/builtin` (external test package): `TestMain` builds `cmd/dsh` with no tags and `claude-standin` with `-tags e2e` into one temp dir; the test expands the selection layer and runs `dsh --home <tmp> --layer <layer> headless --json "say ready"` with `Dir` an empty temp workspace; it asserts exit 0, a final `run/result` line with a session id, the fixture's assistant text, and, from the session exported out of `<home>/dsh.db` through `session/store/sqlite`, a request header whose route is `claude-code` and whose model is the layer's model. A second case merges `route: no-such-route` and asserts a non-zero exit naming the unknown route, proving selection goes through `cli.headless`.
- [ ] Add the policy test that enumerates every release catalogue item's resolver and asserts the set of unconfined helper kinds is exactly `{claude-code}` (INV-G2), and the profile test that resolves `base`, `core`, `sdk`, `sdk-minimal`, `headless` and every shipped preset and asserts none mounts `llm.claude-code` (INV-G1).
- [ ] Update `docs/harness/areas/llm.md` implementation notes (not the scenario text) for the release item: config fields, the compiled-in exemption, the layer that selects it, and the `claude-standin` test program.
- [ ] Run `harness-gate` default gates on `internal/boot/...`, `internal/llm/provider/claudecode`, `internal/testkit/claudestandin/...`; confirm `git diff --stat` lists no path under `docs/stories/harness-DSH-M2/` (INV-G8).

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: release catalogue lists the route -- Given a tree with this stage applied, When `TestCatalogListsComponentsByName` (DH-T-BOOT-3) runs against `catalog.golden` with no build tags, Then the golden contains exactly one `llm.claude-code` row and no `llm.testkit-claude-code` row, and the test passes [proof: golden; deps: none -- `catalog.golden` is committed and compared by `go test`]
- [ ] Scenario: a release dsh answers a turn on the route -- Given a `dsh` built with no tags and `claude-standin` built with `-tags e2e` into `t.TempDir()`, When `dsh --home <tmp> --layer claude-code-select.yml headless --json "say ready"` runs (the layer inserts `llm.claude-code` and merges `cli.headless` config `route: claude-code`, `model: <m>`) with the stand-in playing a one-turn fixture, Then the process exits 0, the last stdout line is a `run/result` with a session id, stdout carries the fixture's assistant text, and the session exported from `<home>/dsh.db` has a request header naming route `claude-code` and model `<m>` [proof: service:sqlite; deps: service:go-toolchain builds both binaries in the test, service:os-process runs them, service:filesystem temp home; the test reads `dsh.db` through `session/store/sqlite`; no signed-in client]
- [ ] Scenario: selection is the cli.headless route config, not a flag -- Given the same release binaries, When the layer merges `cli.headless` `route: no-such-route` instead, Then `dsh headless` exits non-zero with an error naming the unknown route and the stand-in is never started; and `headless.Parse([]string{"--model", "x"})` still returns a `cli/usage` error (no flag added) [proof: service:os-process; deps: service:go-toolchain, service:filesystem temp home; the Parse half runs in-process]
- [ ] Scenario: only claude-code runs unconfined -- Given the release catalogue, When the resolver-enumeration test collects every compiled-in `UnconfinedHelpers` key, Then the set equals `{claude-code}` and a release item asking to run any other helper kind unconfined is refused [proof: in-process; deps: none]
- [ ] Scenario: default profiles send nothing off the machine -- Given the embedded bundles and presets, When every shipped profile and preset is resolved against the release catalogue, Then none mounts `llm.claude-code`, and `profile.Coverage` passes because the item has an `optional.yml` row [proof: in-process; deps: none]
- [ ] Scenario: claudecode tests unchanged in behaviour -- Given the `claudecode` package tests now drive `testkit/claudestandin`, When `go test ./internal/llm/provider/claudecode/...` runs under race and shuffle, Then every pre-existing test passes with its original fixtures and assertions [proof: in-process; deps: service:os-process for the stand-in child the library starts]

## Stage 1.2: Toolchain record and replay

Gap G3 (record lines DH-S-17.md:91, DH-S-18.md:134). Components K5 to K9. Settled
answers `toolchain2-replay-form` A and `replay-item-owner` A: `dsh headless --replay
<dir>` inserts an in-memory `llm.replay` layer, and this stage owns moving `llm.replay`
into the release catalogue (G6 and G7 depend on it). Record mode uses G1's
`llm.claude-code`, hence the dependency.

### Implementation Steps
- [ ] Move the manifest type and reader from `internal/testkit/fixture` into release package `internal/llm/replay` as `replay.Scenario{Profile, Input, Recording, Route, Model, OS}` and `replay.ReadScenario(dir)` (JSON keys and `DisallowUnknownFields` unchanged); keep `type Manifest = replay.Scenario` and a one-line `ReadManifest` wrapper in `fixture` so existing callers compile (K5 manifest half, architecture.md sec. 3.4 rule 2).
- [ ] Move the `llm.replay` item from `internal/boot/builtin/testhook.go` into `builtin.LLM()` (testhook builds keep it by inclusion; not registered twice); add one `optional.yml` row; regenerate `catalog.golden` (K5).
- [ ] Add `--replay <dir>` to `src/harness/internal/cli/headless/args.go`: refuse it with `--session`, task words or `--command` (`cli/usage`, exit 64); in `run.go` read the manifest via `replay.ReadScenario`, refuse `profile != headless` or an `os` list excluding the host (64), copy `workspace/` to a fresh workspace under the run's temp dir, insert the in-memory layer `{id: replay, name: llm.replay, config: {scenario, route, model}}` (mode and requests left empty) and send `input` (K6, INV-G4).
- [ ] After the run, compare the workspace copy with `workspace.expected/` when present (plain tree compare) and turn a difference into exit 1; `replay/unscripted` and `replay/unconsumed` already exit 1 through the run failure path (architecture.md sec. 5.2).
- [ ] Author `src/harness/internal/testkit/scenarios/testdata/rehearsal-replay/` (`scenario.json` with `recording: authored`, scripted `session.jsonl`, `workspace/`, `workspace.expected/`) and fill `log.expected.jsonl` and `requests.expected/` with `DSH_REPLAY_REFRESH=1` from a keyless replay only (K8).
- [ ] Commit the seed `src/harness/test/replay/testdata/toolchain-1/` holding only `scenario.json` (`recording: live`) and `workspace/` (plus `workspace.expected/` if the task changes files), because TOOLCHAIN-1's record step writes the first `session.jsonl` into a copy (K8, architecture.md sec. 4.5).
- [ ] Make the existing replay suite seed-aware in `src/harness/test/replay/oracle_replay_test.go`: replace `scenarios(t)` (lines 75-92, which today returns every directory under `testdata`) with `discover(t) []scenarioDir`, where each entry is `{dir, kind}` and `kind` is `recorded` (has `session.jsonl`), `seed` (`scenario.json` decodes through `replay.ReadScenario` with `recording: live` and there is no `session.jsonl`), or `layered` (the dir holds its own `layer.yml`, which `play()` never applies -- Stage 2.2's `storage6-seed/`). `TestReplayMatchesTheCommittedOracle` and `TestReplayIsDeterministicAndLeavesTheFixture` run one subtest per entry; a `seed` subtest calls `t.Skip("<name> skipped (unrecorded live seed)")` and a `layered` subtest calls `t.Skip("<name> skipped (own layer.yml; driven by its stage test)")` before `play` or `writeOracle` run, so neither is ever reported passed and `DSH_REPLAY_REFRESH=1` never writes oracles into a seed; any other dir with no `session.jsonl` stays a `t.Fatal` (a broken recorded scenario is not silently skipped); the "testdata holds no scenario" fatal counts only `recorded` entries. The pure classifier lives in a helper `classify(dir) (kind, error)` so it is unit-testable without a built binary; no operator recording is needed for the suite to pass in the worktree.
- [ ] Add `src/harness/test/replay/cmd/dsh-replay` (`replay` tag) with verbs `record`, `replay`, `refresh` and flags `--bin --scenario --home --workspace [--route --model] [--program]`; `record` copies the scenario to a temp dir, runs the built `dsh` with a layer inserting `llm.claude-code` (`program` from `--program`, empty = `claude` on PATH) and merging `cli.headless` config `{route, model}` from the front's own `--route`/`--model` (dsh itself gets no such flag), exports and normalises the session, writes `session.jsonl`, `log.expected.jsonl`, `requests.expected/`, compares `workspace.expected/`, and renames into place only after the comparison passes; each verb prints `<name> executed` or `<name> skipped (<reason>)` (K7).
- [ ] Pin the canonical templates `DSH_SCENARIO_TOOLCHAIN1_RECORD` and `DSH_SCENARIO_TOOLCHAIN1_REPLAY` (architecture.md sec. 3.2.3) in the `dsh-replay` package doc and in `TestTemplatesRunTheFront`, which expands each template and asserts its argv reaches the front.
- [ ] Add `tools/harness-gate/replaycheck.go` with `replayCheckAt(root)` returning a closure that runs `bin headless --replay <root>/src/harness/internal/testkit/scenarios/testdata/rehearsal-replay` through `os/exec` with `HOME`, `XDG_CONFIG_HOME`, `CLAUDE_CONFIG_DIR`, `COPILOT_HOME`, `DSH_HOME` pointed at fresh empty temp dirs and every `modelKeyRefs` name removed; set `ReplayCheck = replayCheckAt(root)` in `runRehearse` with the signature in `rehearse.go:57` and the caller `(*Config).replay` unchanged (K9).
- [ ] Update the comment at `tools/harness-gate/guardedrun.go:276-279`: the guarded build stays `-tags testhook` for the stand-in routes and `diag.crashtest`, no longer for `llm.replay` (architecture.md sec. 8.3 item 4); build arguments unchanged.
- [ ] Update `docs/harness/areas/util-test-support.md` implementation notes for `record` mode, the `dsh-replay` front, the two committed directories and the `--replay` flag (no scenario text edits).
- [ ] Run `harness-gate` default gates on `internal/llm/replay`, `internal/testkit/fixture`, `internal/cli/headless`, `internal/boot/...`, `test/replay/...` and `tools/harness-gate`; confirm no path under `docs/stories/harness-DSH-M2/` changed.

### Dependencies
- phase-model-routes-and-replay/stage-claude-code-release-route

### Test Scenarios
- [ ] Scenario: keyless release replay passes -- Given a `dsh` built with no tags and `HOME`, client homes and `DSH_HOME` pointed at empty temp dirs, When `dsh headless --replay <rehearsal-replay>` runs, Then it exits 0, reports no `replay/unscripted` or `replay/unconsumed`, and the workspace copy equals `workspace.expected/` [proof: service:os-process; deps: service:go-toolchain builds release `dsh` in the test, service:filesystem temp homes; no network, no key]
- [ ] Scenario: replay failures are exit 1 -- Given three tampered copies of `rehearsal-replay` (one extra recorded turn, one truncated `session.jsonl`, one edited `workspace.expected/`), When `dsh headless --replay` runs each, Then each exits 1 with `replay/unconsumed`, `replay/unscripted` and a workspace difference respectively [proof: service:os-process; deps: service:go-toolchain, service:filesystem copies in `t.TempDir()`]
- [ ] Scenario: bad replay usage is exit 64 -- Given `--replay` combined with `--session`, a missing directory, and a `scenario.json` with an unknown field, When `dsh headless` parses them, Then each exits 64 with `cli/usage` and no route is started [proof: in-process; deps: none -- args and manifest decode unit tests]
- [ ] Scenario: --replay never reaches a live route -- Given a valid scenario directory, When the headless run builds its in-memory layer, Then the layer inserts exactly one item and its name is `llm.replay` (INV-G4) [proof: in-process; deps: none]
- [ ] Scenario: manifest move is schema-neutral -- Given every committed `scenario.json` under `src/harness`, When each is decoded by `replay.ReadScenario` and by `fixture.ReadManifest`, Then both decodes are equal field by field and the existing `fixture` tests pass unchanged [proof: golden; deps: service:filesystem reads the committed manifests]
- [ ] Scenario: committed rehearsal oracles stay as committed -- Given `rehearsal-replay/` with its committed `log.expected.jsonl` and `requests.expected/`, When the `replay`-tagged `test/replay` runner replays it keyless, Then every oracle compares equal and no file in the directory is rewritten [proof: golden; deps: service:filesystem, `replay` build tag under `go test`]
- [ ] Scenario: seed-only live directory is skipped, never passed -- Given a `t.TempDir()` testdata root holding one recorded scenario copy, one seed dir (`scenario.json` with `recording: live`, `workspace/`, no `session.jsonl`), one dir with its own `layer.yml`, and one broken dir (`recording: authored`, no `session.jsonl`), When `classify` runs on each and the suite's per-entry subtest driver runs over the root, Then the kinds are `recorded`, `seed`, `layered` and an error respectively; the seed subtest's result is skipped with message `toolchain-1 skipped (unrecorded live seed)`-style text naming the dir, the layered one is skipped, the broken one fails, only the recorded one reaches `play`, and no file is written into the seed dir even with `DSH_REPLAY_REFRESH=1` [proof: service:filesystem; deps: gate-host temp directories created by `t.TempDir()`; the test snapshots the seed dir's file list and bytes before and after and compares them; stub `play`, no binary]
- [ ] Scenario: committed toolchain-1 seed keeps the replay suite green -- Given the committed `src/harness/test/replay/testdata/toolchain-1/` with no `session.jsonl`, When `go test -tags replay ./test/replay/...` runs in the worktree with no operator recording, Then the package exits 0, `go test -v` shows `toolchain-1` as SKIP with `unrecorded live seed` in both oracle tests, and every recorded scenario still compares equal to its committed oracle [proof: golden; deps: service:filesystem reads the committed testdata, service:go-toolchain builds the testhook `dsh` through `dshbin.Path`]
- [ ] Scenario: record writes only after comparison -- Given a release `dsh`, `claude-standin` playing `claudecode/testdata/text.jsonl` (`tool-ran.jsonl` stays the refusal case: the adapter rejects it as `llm/client-contract`), and a copy of `toolchain-1/`, When `dsh-replay record --program <claude-standin> ...` runs, Then the copy gains `session.jsonl`, `log.expected.jsonl` and `requests.expected/`, stdout has `toolchain-1 executed`, and a forced comparison failure leaves the copy unchanged with exit 1 [proof: service:os-process; deps: service:go-toolchain builds release `dsh` and K23 from Stage 1.1, service:filesystem; no live model]
- [ ] Scenario: TOOLCHAIN-2 replay clause no longer OPEN -- Given `replayCheckAt` pointed at a fake bin that exits 0 and one that exits 1, When `(*Config).replay` runs, Then the clause prints `replay of rehearsal-replay passed` and the failure respectively, never `OPEN, not built`, and only the host-matching artifact is executed [proof: in-process; deps: service:go-toolchain only in the existing rehearse test that builds the six targets]

# Phase 2: Instruction and storage wiring

## Dependencies
- phase-model-routes-and-replay

## Stage 2.1: Release instruction files

Gap G6 (record lines DH-S-18.md:352-354, CONTEXT-2 question context at :379).
Components K13, K14 and K22. Precondition (story brief: check the open
S18 CONTEXT-2 questions first): DH-S-18.md:379 `s18-context2-storage6-unbuilt` was
answered for M2 ("They wait: no wiring moves into M2"), which bounded M2's own stages;
this story is where the wiring is built and the record is not edited (tech-spec.md
sec. 3.6). Story-level answers: `context2-workdir-scope` A (settled); `context2-route-item`
A (operator answer: add `llm.deepseek` in G6, unmounted by default). Keyless proof uses Stage 1.2's release
`llm.replay` with its `requests` directory.

### Implementation Steps
- [ ] Add a boot test `TestReleaseHeadlessBootMountsC3Members` in `internal/boot` reusing `launchOptions` from `profiles_test.go` with the release `builtin.Sets()`: launch the `headless` profile through `boot.Process`, capture the composed tree and assert the five C-3 members are mounted; plus a static `core`-composition assertion over `profile.Definitions()` (the `core` composition is not launchable through `profile.Lookup`).
- [ ] Add a `session.views` release item over `session/views.Registry` (provides `session/views.Key`, `views.go:346`) in `builtin.Session()` (K14 first half).
- [ ] Move `session.workdir`, `fs.local`, `fs.ops`, `sandbox.policy` and, per `title-boot-wiring`, `session.title` from `src/harness/internal/boot/profile/bundles/optional.yml` into `core.yml` / `base.yml` so they mount in a release build; keep `profile.Coverage` green (K14 second half, settled `context2-workdir-scope` A).
- [ ] Add `src/harness/internal/boot/builtin/context.go` with a new `Context()` set holding release item `context.instructions`: config `instructions.Config` defaulting to `instructions.Default()`, injecting `fs.ops`, `session.workdir`, `tools`, `agent.Agents` and the request pipeline, calling `instructions.Start` per agent as a preset child (K13); wire `Context()` into the release catalogue.
- [ ] Add `context.instructions` to the children of `src/harness/internal/boot/agentpreset/presets/standard.yml` (the comment there already names it as still to come); regenerate `catalog.golden` for `context.instructions` and `session.views`.
- [ ] Add the release-binary instruction test: build `cmd/dsh` with no tags; the test layer inserts `{id: replay, name: llm.replay, config: {scenario: <dir>, requests: <tmp>/requests}}` and merges `preset.standard` children `{shellexec.tools: null, fs.tools: null}` (the null-merge form of `bundles/headless.yml:29-34`, risk R-10); write `AGENTS.md` in the workdir, run turn one, edit `AGENTS.md`, run turn two; assert the `standard` revision is usable first, then that `requests/000.json` carries the first `<instructions>` text and `001.json` the edited text.
- [ ] Add `TestReleaseStandardPresetChildren` (shared with Stage 2.2): against the release catalogue the shipped `standard` preset resolves `persona` and `context.instructions` and reports its pre-existing child issues unchanged, so any change to shipped defaults is visible.
- [ ] Per the operator answer `context2-route-item` A: add release item `llm.deepseek` to `routes.go` mapping `routes.DeepSeekConfig{BaseURL, Key, MaxConcurrent}` onto `deepseek.Config` (secrets from `human.secrets`, transport from `util.egress`), one `optional.yml` row, golden row, and a test against the test's own loopback Anthropic Messages server (K22). No shipped bundle or preset inserts `llm.deepseek`: it is unmounted by default and mounts only through a layer.
- [ ] Update `docs/harness/areas/context-compaction-skill.md` implementation notes (the area owning DH-D-CONTEXT-2) and `docs/harness/areas/session-views.md` notes for `session.views` and the moved C-3 mounts; no scenario text edits.
- [ ] Run `harness-gate` default gates on `internal/boot/...`, `internal/context/instructions`, `internal/session/views`; confirm no path under `docs/stories/harness-DSH-M2/` changed.

### Dependencies
- phase-model-routes-and-replay/stage-toolchain-record-and-replay

### Test Scenarios
- [ ] Scenario: catalogue lists the new release items -- Given this stage's tree with no build tags, When `TestCatalogListsComponentsByName` compares with `catalog.golden`, Then the golden has one row each for `context.instructions`, `session.views` and `llm.replay` (from Stage 1.2) and `llm.deepseek` [proof: golden; deps: none -- committed golden compared by `go test`]
- [ ] Scenario: release dsh sends instruction files and sees edits -- Given a release `dsh`, a temp workdir holding `AGENTS.md` with text T1, and an `llm.replay` layer whose `requests` dir is a temp dir, When two scripted turns run with `AGENTS.md` rewritten to T2 between them, Then `requests/000.json` contains an `<instructions>` block with T1, `requests/001.json` contains T2, and the `standard` revision was usable [proof: service:os-process; deps: service:go-toolchain builds release `dsh`, service:filesystem temp workdir and requests dir; keyless, no network]
- [ ] Scenario: no AGENTS.md means no instructions block -- Given the same release run with no instruction file in the workdir or user chain homes, When one scripted turn runs, Then `requests/000.json` has no `<instructions>` block and the turn succeeds [proof: service:os-process; deps: service:go-toolchain, service:filesystem]
- [ ] Scenario: C-3 members mount in a release headless boot -- Given the release catalogue (`builtin.Sets()` with no build tags) plus the keyless fake-route item of `internal/boot/profiles_test.go` (`launchOptions`), and the edited `core.yml`/`base.yml`, When `boot.Process` launches the launchable `headless` profile (`profile.Definitions()` entry `Headless`; `core` is a composition `profile.Lookup` does not launch) on a temp home and the test's `composedSteps` captures the composed tree, Then the run reaches ready and stops with status 0, the composed tree mounts `session.views`, `session.workdir`, `fs.local`, `fs.ops` and `sandbox.policy` with none disabled, and `session/views.Key` resolves from a probe item's context [proof: in-process; deps: service:filesystem temp home created by `temphome`; no binary, no network]
- [ ] Scenario: core composition carries the C-3 members -- Given `profile.Definitions()`, When the `core` definition's bundles are composed statically against the release catalogue, Then the composed entries name `session.views`, `session.workdir`, `fs.local`, `fs.ops` and `sandbox.policy` and `profile.Coverage` reports no item both mounted and listed in `optional.yml` [proof: in-process; deps: none -- static composition of the embedded bundles; asserts composition only, not mounting]
- [ ] Scenario: llm.deepseek answers through a layer only -- Given the release catalogue and the test's own loopback Anthropic Messages server (`httptest.NewServer`) scripted with one reply, When a layer inserts `{name: llm.deepseek, config: {baseURL: <loopback URL>, key: "secret://<test key name>"}}` (the `routes.DeepSeekConfig` JSON names of architecture.md sec. 4.1: `baseURL`, `key`, `maxConcurrent`; the test key value is supplied through `human.secrets`' env backend) and one turn runs, Then the server -- not `deepseek.BaseURL` -- receives exactly one `POST /v1/messages` carrying the resolved test key in its key header and the turn returns the scripted text; with no layer the composed tree of every shipped profile has no `llm.deepseek` entry [proof: service:loopback-http; deps: in-test `httptest` server on 127.0.0.1 started by the test, no external network]
- [ ] Scenario: default profiles still mount no model route -- Given every shipped profile and preset, When resolved against the release catalogue, Then none mounts `llm.replay`, `llm.claude-code` or `llm.deepseek` (INV-G1) [proof: in-process; deps: none]

## Stage 2.2: Storage seed and cache layout

Gap G7 (record lines DH-S-18.md:355-357, open questions :379-381). Components K15,
K16. Story-level answers settled: `s18-storage6-cache-dir` A, `s18-storage6-spill-refusal`
A, `storage6-seed-path` A, `replay-item-owner` A. These re-decide the M2-era answers
recorded at DH-S-18.md:380-381 for the code only; the M2 record keeps its text and the
owner updates it outside this story (TS-R-11). `storage6-image-input` A (operator answer: a repeatable `dsh headless --attach FILE`
flag supplies the seed image).

### Implementation Steps
- [ ] Add `Cache()` (`<home>/cache`) and `CacheRequestImages()` (`<home>/cache/request-images`) to `home.Layout` in `src/harness/internal/storage/home/home.go`, include both in `Dirs()`, and have `home.Ensure` create them private (0700 dirs; owner-only ACL on Windows through `private_windows.go`) (K15 layout).
- [ ] Scope the spill refusal: `home.Check` stops refusing the whole home for a group-writable `spill/` (`private_unix.go`, `private_windows.go`); `storage/spill/local.New` checks that directory and returns `spill/not-private`; every other layout directory keeps the whole-home refusal; `dsh status` exits 0 with the spill line marked refused (K15, settled `s18-storage6-spill-refusal` A).
- [ ] Add `spill.Key = cordis.NewServiceKey[spill.Store]("storage.spill")` in `internal/storage/spill` and release items `storage.spill` (wraps `spill/local.New`), `storage.spill.policy` (wraps `spill/policy.Mount`) and `storage.attachments` (wraps `attachments.New`, copying request images to `cache/request-images/` when a request is built) in `builtin.Storage()`, each with one `optional.yml` row (K16).
- [ ] Move `fstools.Item()` from `internal/boot/builtin/testhook.go:268` into release `World()` with no `optional.yml` row (covered as the shipped `standard` preset's declared child); change `world/fs/tools/tools.go` `Component` to pass `store, _ := spill.Key.Lookup(ctx)` instead of `nil`, keeping `WithInject` unchanged so `fs.tools` gains no hard dependency; regenerate `catalog.golden` (K16).
- [ ] Commit `src/harness/test/replay/testdata/storage6-seed/` in the `test/replay` layout: `scenario.json` (route `replay`), scripted `session.jsonl` whose turn calls `read big.txt`, `workspace/big.txt` (larger than `fs.tools`' read limit), and `layer.yml` inserting `storage.spill`, `storage.spill.policy`, `storage.attachments` and merging `preset.standard` children `{shellexec.tools: null}` (architecture.md sec. 5.3); `fs.tools` is not inserted by the layer. Because the dir holds its own `layer.yml`, Stage 1.2's `classify` reports it `layered` and the generic `test/replay` oracle suite skips it (never passes it); its only driver is the seed test below.
- [ ] Add the seed release-binary test running `dsh --home <tmp> --layer storage6-seed/layer.yml headless --replay storage6-seed`: assert the `standard` revision is usable, the agent's tool list contains `read`, then exactly one spill file under `spill/` and exactly one `tool/result` event citing it.
- [ ] Extend `TestReleaseStandardPresetChildren` and add `TestStorage6SeedLayerMakesStandardUsable`: against the release catalogue the shipped `standard` resolves `persona` and `fs.tools` with exactly one issue (`children.shellexec.tools`, unknown component) and is `Broken`; with the seed `layer.yml` merge it resolves with no issue and installs usable; `CheckCoverage` passes with `fs.tools` preset-mounted and one row each for the three storage items.
- [ ] Add `fs/tools` component tests: with no `spill.Key` provider `fs.tools` mounts and `read` over limit returns today's no-reference footer; with `storage.spill` mounted first the footer cites a spill file.
- [ ] Per the operator answer `storage6-image-input` A: add repeatable `dsh headless --attach FILE` in `internal/cli/headless/args.go` (exit 64 on an unreadable or non-image file), honoured with and without `--replay`; add `workspace/pixel.png` and the `--attach` argument to the seed; extend the seed test to assert one stored attachment under `blobs/v1/names/` and one file under `cache/request-images/`.
- [ ] Update `docs/harness/areas/storage.md` implementation notes for `cache/`, the scoped spill refusal, the three storage items and the seed command `DSH_SCENARIO_STORAGE6_SEED` (architecture.md sec. 3.2.7); no scenario text edits.
- [ ] Run `harness-gate` default gates on `internal/storage/...`, `internal/world/fs/tools`, `internal/boot/...`, `internal/cli/headless`, `test/replay/...`; confirm no path under `docs/stories/harness-DSH-M2/` changed.

### Dependencies
- phase-model-routes-and-replay/stage-toolchain-record-and-replay
- phase-instruction-and-storage-wiring/stage-release-instruction-files

### Test Scenarios
- [ ] Scenario: cache directories are created private -- Given an empty temp home, When `home.Ensure` runs, Then `cache/` and `cache/request-images/` exist and, on this Windows host, carry an owner-only ACL (POSIX 0700 asserted when the gate host is Linux) [proof: service:filesystem; deps: OS temp dir of the gate process]
- [ ] Scenario: group-writable spill fails only the spill store -- Given a temp home whose `spill/` is widened (group-writable mode, or an added group ACE on Windows), When a session boots with a stub catalogue holding `storage.spill`, `storage.spill.policy` and an unrelated item, Then `home.Check` succeeds, `storage.spill` fails with `spill/not-private`, `storage.spill.policy` fails as its unsatisfied dependant, the unrelated item and a session without spill start, and `dsh status` exits 0 with the spill line refused [proof: service:filesystem; deps: temp home under `t.TempDir()`; boot runs in-process]
- [ ] Scenario: other private directories still refuse the home -- Given a temp home whose `secrets/` is widened, When `home.Check` runs, Then it refuses the whole home as today [proof: service:filesystem; deps: temp home]
- [ ] Scenario: seed path stores one spill file -- Given a release `dsh` built by the test and the committed `storage6-seed/` directory, When `dsh --home <tmp> --layer storage6-seed/layer.yml headless --replay storage6-seed` runs, Then it exits 0, the `standard` revision is usable, the tool list holds `read`, `spill/` holds exactly one file and the home's `dsh.db` holds exactly one `tool/result` event citing that file [proof: service:sqlite; deps: service:go-toolchain builds release `dsh`, service:os-process runs it, service:filesystem temp home; the test reads `dsh.db` through `session/store/sqlite`]
- [ ] Scenario: shipped standard preset unchanged by default -- Given the embedded presets, `optional.yml` and the release catalogue, When `TestReleaseStandardPresetChildren` resolves `standard` without the seed layer, Then it reports exactly one issue `children.shellexec.tools` and is `Broken`; with the seed merge it has no issue and is usable [proof: in-process; deps: none]
- [ ] Scenario: fs.tools spill lookup is optional -- Given `fs.tools` mounted with no `storage.spill`, When `read` is called on a file over the limit, Then the result carries today's no-reference footer; and with `storage.spill` mounted first the footer cites a spill file that exists on disk [proof: service:filesystem; deps: temp home and workspace under `t.TempDir()`]
- [ ] Scenario: seed image leg stores one attachment and one request image -- Given the seed with `workspace/pixel.png` passed as `--attach pixel.png`, When the seed run completes, Then `blobs/v1/names/` holds one attachment and `cache/request-images/` holds one owner-only file [proof: service:filesystem; deps: service:go-toolchain, service:os-process, temp home]
- [ ] Scenario: bad --attach usage is exit 64 -- Given `dsh headless` argument lists with `--attach` naming a missing file, a non-image text file, and `--attach` with no value, When `headless.Parse` and the run's attachment check handle them, Then each exits 64 with `cli/usage`, no route starts, and two `--attach` flags parse into two attachments in order [proof: service:filesystem; deps: fixture files under `t.TempDir()`; no binary]

# Phase 3: Scenario inputs and dispatch

## Dependencies
- _none -- start phase_

## Stage 3.1: Store scenario driver

Gap G2 (record line DH-S-16.md:72, `store-command-templates`, operator answer "Add a
follow-up workstream for a scenario driver"). Components K3, K4. Precondition
discharged (architecture.md sec. 2.2): `src/sdk/sdk`, `host/conversation.Commands`,
`testkit/launcher`, `testkit/scenario` and `harness-gate guarded` were checked and none
creates, forks or deletes a session or attaches an image outside a model turn, so no
driver exists under another name and this stage builds one. Settled
`store-driver-channel` A: SDK stdio for turns, direct store operations in the driver.
Independent of every other gap: STORE-6 seeding goes through `storage/attachments` and
`storage/spill/local` in the driver's own process (no Stage 2.2 code), and STORE-2's
START template uses the testhook `llm.testkit-claude-code` (no Stage 1.1 code).

### Implementation Steps
- [ ] Add package `tools/harness-gate/inputs` with `inputs.Load(path) (File, error)` implementing the single pinned encoding of architecture.md sec. 4.4 (`^NAME='VALUE'$`, `DSH_SCENARIO_` prefix, comments and blank lines skipped, LF or CRLF; refuse `export`, spaces around `=`, unquoted or double-quoted values, trailing text and duplicates with `inputs: <file>:<line>: <reason>`; refuse any `modelKeyRefs` name) (K4, INV-G7).
- [ ] Extract the KEY=VALUE parsing loop of `tools/harness-gate/lanes/win.ps1` into `tools/harness-gate/lanes/inputs.ps1`, dot-sourced by `win.ps1` with no behaviour change, so the round-trip test can run the exact same loop.
- [ ] Add `TestInputsEncodingRoundTrips` over every committed `tools/harness-gate/inputs/*.env` plus a hostile-value fixture (`$HOME`, backquote, `;`, `&&`, `#`, spaces): grammar check always; `sh -c 'set -a; . FILE; env -0'` when `sh` is on PATH; the `inputs.ps1` loop when `pwsh` is on PATH; each missing shell reported skipped by name (INV-G9).
- [ ] Add library `src/harness/internal/testkit/scenariodriver` (`testhook,e2e` tags) with the `serve` half: start `$DSH_BIN --home {home} --profile sdk [--layer L]` through `src/sdk/sdk` over stdio, write `{home}.driver/{proc}.json` (`proc`, `driverPid`, `dshPid`, `addr`, `token`, `home`, `startedAt`; beside the home, never inside), serve a token-guarded JSON API on `127.0.0.1:0`, exit when the child exits (K3, architecture.md sec. 4.3).
- [ ] Add the session verbs `pid`, `create`, `resume`, `begin`, `prompt`, `close` as loopback calls to the `serve` of `{proc}`, printing `pid=`, `session=` lines; exit 0 / 1 product refusal / 2 usage.
- [ ] Add the store verbs on `{home}`'s SQLite store through `session/store/sqlite` in the driver's process: `fork` (prints `fork=<id>`), `images` (prints `image=<abs path>` per stored image), `large` (10,000 events with one spill reference), `delete` (refused `session/owned` while the host holds the session), `delete-begin` (worker child using `sqlite.WithDeleteChunk(n)` and the `E2ESetAfterDeleteChunk` hook, prints `chunk=1` after the first committed chunk and continues until killed), `requests`.
- [ ] Add STORE-6 seeding to `create` for the STORE-6 template: one text turn through `serve` with an `llm.replay` script, `close`, then in-process `storage/attachments.New(<home>/blobs, ...)` and `storage/spill/local.New(home.Layout)` saving two image blobs and one spill file, with the matching image-part and spilled-tool-result events appended through the `session/store/sqlite` writer.
- [ ] Add `kill`: hard-kill the dsh pid of `{proc}` and, for STORE-6, the `delete-begin` worker pid (`TerminateProcess` on Windows, `SIGKILL` on POSIX) through `world/subprocess` helpers so the `onespawn` analyzer stays green.
- [ ] Add `src/harness/internal/testkit/scenariodriver/cmd/dsh-scenario-driver` (`main`, `testhook,e2e` tags) dispatching the verbs of architecture.md sec. 5.2.
- [ ] Commit `tools/harness-gate/inputs/guarded-dh-s-16.env` with a template for every `DSH_SCENARIO_STORE1_*`, `STORE2_*`, `STORE6_*` and `FS3_*` input that `guarded.Inputs` derives from the scenario sources; every template's first word is `dsh-scenario-driver`, except `FS3_EDITOR`, which names a committed editor script beside the env file; STORE-2's START inserts `llm.testkit-claude-code` with the `claude` path the driver resolves via `exec.LookPath`.
- [ ] Extend the build step in `tools/harness-gate/guardedrun.go` to `go build -tags testhook,e2e -o <tmp>/bin/dsh-scenario-driver ./internal/testkit/scenariodriver/cmd/dsh-scenario-driver`, prepend `<tmp>/bin` to the scenario child's `PATH`, and print the driver's SHA-256 beside `DSH_BIN`'s.
- [ ] Add the `go list -deps` check that `cmd/dsh` built without `testhook` does not depend on `internal/testkit/scenariodriver` (INV-G3, driver half).
- [ ] Add a README in `src/harness/internal/testkit/scenariodriver/` for the verbs, the state file and the inputs-file grammar.
- [ ] Run `harness-gate` default gates on `tools/harness-gate/...` and `internal/testkit/scenariodriver/...`; confirm no path under `docs/stories/harness-DSH-M2/` changed.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: every STORE and FS-3 input has a driver template -- Given the scenario sources of DH-E-STORE-1, STORE-2, STORE-6 and DH-E-FS-3 and the committed `guarded-dh-s-16.env`, When `guarded.Inputs` derives the needed names and `inputs.Load` decodes the file, Then every derived name has exactly one entry, no entry is unneeded, and each value's first word is `dsh-scenario-driver` (or the committed editor script for `FS3_EDITOR`) [proof: service:filesystem; deps: reads the committed sources and env file in the worktree]
- [ ] Scenario: inputs grammar refuses ambiguous lines -- Given byte strings with `export NAME='v'`, `NAME = 'v'`, `NAME=v`, `NAME="v"`, `NAME='v' # c`, a duplicate name and a model-key name, When `inputs.Load` decodes each, Then each is refused with `inputs: <file>:<line>: <reason>` and a well-formed single-quoted line decodes to the bytes between the quotes [proof: in-process; deps: none]
- [ ] Scenario: one encoding decodes identically everywhere -- Given `guarded-dh-s-16.env` and the hostile-value fixture, When `TestInputsEncodingRoundTrips` decodes them with `inputs.Load`, `sh` and the `inputs.ps1` loop, Then all available decoders yield identical name/value bytes and any decoder absent from the gate host is reported skipped by name [proof: service:os-process; deps: `sh`/`pwsh` on the gate host's PATH when present; grammar half needs nothing]
- [ ] Scenario: driver verbs work against a real dsh -- Given `dsh` built with `-tags testhook` and the driver built with `-tags testhook,e2e` into `t.TempDir()`, a temp home and an `llm.replay` script, When the test runs `serve`, `pid`, `create`, `resume`, `fork`, `images`, `large`, `close`, `delete` and `kill`, Then each prints its documented line and exits 0, `delete` before `close` exits 1 with `session/owned`, and after `delete` the session's rows are gone from `dsh.db` [proof: service:sqlite; deps: service:go-toolchain builds both programs, service:os-process runs them, service:loopback-http on `127.0.0.1:0`]
- [ ] Scenario: STORE-6 seeding writes real store artefacts -- Given the driver's STORE-6 `create`, When it completes on a temp home, Then `blobs/v1/names/` holds two image blobs, `spill/` holds one file, `dsh.db` holds the matching image-part and spilled-tool-result events, and `images` lists both absolute paths [proof: service:sqlite; deps: service:filesystem temp home, service:os-process; no Stage 2.2 code]
- [ ] Scenario: interrupted chunked delete -- Given a session written by `large`, When `delete-begin` prints `chunk=1` and `kill` terminates the worker, Then the worker is gone, `dsh.db` opens cleanly and a following `delete` removes the remaining rows [proof: service:sqlite; deps: service:os-process, service:go-toolchain with `e2e` tag for the chunk hook]
- [ ] Scenario: templates run through the gate host's shell -- Given each START/verb template of `guarded-dh-s-16.env` with placeholders expanded, When it is run with `cmd /C` on this Windows host (`sh -c` on a Linux host) and the driver directory first on `PATH`, Then the driver is found without a path and the verb exits 0 [proof: service:os-process; deps: gate host shell; the other shell's half is compiled by the gate and runs later on a lane, non-blocking]
- [ ] Scenario: driver absent from release builds -- Given `cmd/dsh`, When `go list -deps` runs without tags, Then no `internal/testkit/scenariodriver` package is listed (INV-G3) [proof: in-process; deps: service:go-toolchain]

## Stage 3.2: S17 dispatch job and inputs

Gap G10 (record lines DH-S-17.md:109, :140, :187). Components K20, K21. Depends on
Stage 3.1, which owns the `tools/harness-gate/inputs` package and encoding. The job is
manual dispatch only, on the self-hosted signed-in WSL runner, and is never dispatched by
an agent (runbook-s17-wsl.md). Operator answer `workflow-lint-tool` A: pin `mvdan.cc/sh/v3`
in the tools module and parse every `run:` script.

### Implementation Steps
- [ ] Add one step to `tools/harness-gate/testdata/s17_job.golden`, directly after `Entry` and before both "Signed-in route preflight" steps: `Load the committed S17 inputs` running `GOWORK=off go -C tools/harness-gate run . inputs --root ../.. --file tools/harness-gate/inputs/s17.env --github-env` (architecture.md sec. 3.2.10).
- [ ] Insert the `s17` job text of the golden after `scenarios` in `.github/workflows/harness-scenarios.yml`: `if: github.event_name == 'workflow_dispatch' && inputs.stage == 'DH-S-17'`, `runs-on: [self-hosted, linux, dsh-e1, dsh-signed-in-claude, dsh-signed-in-copilot]`; the workflow's `on:` stays `workflow_dispatch` and `schedule` (K20).
- [ ] Add `tools/harness-gate/inputscmd.go`, subcommand `harness-gate inputs --file FILE [--github-env]` on `inputs.Load`: without `--github-env` print decoded names only; with it append `NAME<<DELIM` entries to `$GITHUB_ENV` with a random delimiter checked absent from the value, skip names already set in the environment and log `kept from the runner: NAME`; exit 2 on an unreadable or invalid file (`File.GitHubEnv`, K21).
- [ ] Commit `tools/harness-gate/inputs/s17.env`: the union of the `DSH_SCENARIO_PREFLIGHT_*` and model inputs of `TestSignedInRoutePreflight` and every input `harness-gate require --stage DH-S-17 --inputs` lists, nothing else; `DSH_SCENARIO_CLAUDE_CODE_MODEL` and `DSH_SCENARIO_COPILOT_CLI_MODEL` set to defaults the runner may override (K21).
- [ ] Commit the `layer-file` templates under `tools/harness-gate/inputs/s17/` (at least `sdk1-layer.yml` for `DSH_SCENARIO_SDK1_LAYER`) and write every `layer-text` input (`PREFLIGHT_LAYER`, `AGENT1_LAYER`..`AGENT4_LAYER`, `LLM1_LAYER`, `LLM3_LAYER`, `VIEW1_LAYER`, `VIEW1_BAD_LAYER`, `TOOLS1_LAYER`, `SESSION1_LAYER`, `SESSION2_LAYER`, `SANDBOX7_LAYER`) as one-line YAML flow sequences.
- [ ] Add `TestS17InputsLoadBeforeFirstReader`: parse the job, assert the inputs step index is below every step whose `run:` invokes `go test` or `harness-gate scenarios`, and that `s17.env` covers every name those tests `need` (`guarded.Inputs` over `signedin_routes_test.go` plus `variants.InputsFor` for DH-S-17).
- [ ] Add `TestS17InputsValueShapes`: derive each input's reader kind from the scenario sources by `go/ast` (`layerInput` literal = `layer-file`; `need` literal = `layer-text` / `ident` / `path` / `template` / `text` by suffix and use), fail on a name read by two kinds or with no derivable reader, then check each `s17.env` value against its kind (layer decoder from `boot/profile` after placeholder substitution, path existence, non-empty non-path text).
- [ ] Add `TestS17JobIsDispatchOnly` (job `if:` restricts to `workflow_dispatch`; no `push`, `pull_request` or `schedule` trigger reaches it) and keep `TestS17JobIsKeylessAndSelfHosted` comparing the job block with the updated golden; extend `modelKeyRefs` coverage to `tools/harness-gate/inputs/**`.
- [ ] Add `TestWorkflowsLint` Actions-schema half: pin `github.com/rhysd/actionlint` in `tools/harness-gate/go.mod` (as a `tool` line, under the module's existing license and newest-release policy) and lint every `.github/workflows/*.yml`; commit `.github/actionlint.yaml` declaring the self-hosted labels so an unknown label is an error.
- [ ] Embedded-shell half of `TestWorkflowsLint`, per the operator answer `workflow-lint-tool` A: pin `mvdan.cc/sh/v3` in `tools/harness-gate/go.mod` and parse every bash/sh `run:` on every host, shellcheck when on PATH, `pwsh` steps through the PowerShell parser when on PATH else skipped by name.
- [ ] Document the job, `s17.env`, the reader-kind table and `harness-gate inputs` in `tools/harness-gate` README / `docs/harness` runbook notes for the new code only (runbook-s17-wsl.md scenario text is not edited).
- [ ] Run `harness-gate` default gates on `tools/harness-gate/...`; confirm no path under `docs/stories/harness-DSH-M2/` changed and the workflow was not dispatched.

### Dependencies
- phase-scenario-inputs-and-dispatch/stage-store-scenario-driver

### Test Scenarios
- [ ] Scenario: job equals the golden and is keyless and self-hosted -- Given `.github/workflows/harness-scenarios.yml` and the updated `s17_job.golden`, When `TestS17JobIsKeylessAndSelfHosted` runs, Then the `s17` job block equals the golden byte for byte, `runs-on` is the self-hosted signed-in WSL label set, and no model key name appears [proof: golden; deps: service:filesystem reads the committed workflow and golden]
- [ ] Scenario: job is dispatch-only -- Given the parsed workflow, When `TestS17JobIsDispatchOnly` evaluates the `s17` job's `if:` against `push`, `pull_request`, `schedule` and `workflow_dispatch` events, Then only `workflow_dispatch` with `inputs.stage == 'DH-S-17'` can run it [proof: in-process; deps: none beyond the committed workflow text]
- [ ] Scenario: embedded run scripts parse -- Given every bash/sh `run:` script in `.github/workflows/*.yml`, When `TestWorkflowsLint`'s shell half parses each with the pinned `mvdan.cc/sh/v3` `syntax.Parser`, Then every script parses with zero errors, and a fixture workflow whose `run:` holds an unterminated `if` fails naming the workflow, job and step [proof: service:go-toolchain; deps: `mvdan.cc/sh/v3` pinned in `tools/harness-gate/go.mod`, fetched through the gate's module cache; reads the committed workflows]
- [ ] Scenario: workflows lint -- Given every file under `.github/workflows/` and `.github/actionlint.yaml`, When `TestWorkflowsLint` runs the actionlint library, Then it reports zero errors, and a fixture workflow with an unknown runner label or a bad `needs` reference is reported as an error [proof: service:go-toolchain; deps: actionlint pinned in `tools/harness-gate/go.mod`, fetched through the gate's module cache]
- [ ] Scenario: inputs load before the first reader -- Given the `s17` job and `s17.env`, When `TestS17InputsLoadBeforeFirstReader` runs, Then the inputs step precedes both preflights and `harness-gate scenarios`, and every name the preflight and DH-S-17 tests `need` is in `s17.env` with no extras [proof: service:filesystem; deps: reads the workflow, `s17.env` and scenario sources in the worktree]
- [ ] Scenario: input values match their readers -- Given `s17.env` and the files under `tools/harness-gate/inputs/s17/`, When `TestS17InputsValueShapes` derives reader kinds and checks each value, Then every `layer-text` value decodes to at least one layer item, `SDK1_LAYER` names an existing committed file that decodes, and a fixture giving a path to a `need` layer reader fails [proof: service:filesystem; deps: committed inputs and scenario sources]
- [ ] Scenario: GitHub env writer keeps runner overrides -- Given a decoded `s17.env` and an environment where `DSH_SCENARIO_CLAUDE_CODE_MODEL` is already set, When `harness-gate inputs --github-env` writes to a temp `GITHUB_ENV` file, Then every other name appears as `NAME<<DELIM` with a delimiter absent from its value, the preset name is skipped and `kept from the runner: DSH_SCENARIO_CLAUDE_CODE_MODEL` is logged [proof: service:filesystem; deps: temp file under `t.TempDir()`]

# Phase 4: Independent product fixes

## Dependencies
- _none -- start phase_

## Stage 4.1: Host crash component

Gap G4 (record line DH-S-18.md:172, `s18-host4-crash-component`; operator answer "Build
a test-only crash component in a follow-up workstream"). Components K10, K11. Settled
`host4-crash-boundary` A: the component is behind `testhook` and the HOST-4 legs run
later on the testhook build of the same commit.

### Implementation Steps
- [ ] Add release helper `diag.Go(ctx *cordis.Context, source string, fn func())` in `src/harness/internal/host/diag/recover.go`: run `fn` in a goroutine under `defer recover()`, turn the value (including a `runtime.Error` from a fault) into an error with the goroutine stack, call `(*Path).Fatal(source, err)` and then the same fatal stop `boot.Run` uses after its own recover, so the process exits non-zero (K10). Expose the fatal stop through a seam a unit test can replace.
- [ ] Add package `src/harness/internal/host/diag/crashtest` (`//go:build testhook`) with `crashtest.Config{Failure, Delay}` (`failure: load|panic|fault`, unknown value refused at decode): `load` returns an error from construct; `panic` starts `diag.Go` that panics after `delay`; `fault` starts `diag.Go` that sets `debug.SetPanicOnFault(true)` and reads through an unmapped pointer (K11).
- [ ] Register item `diag.crashtest` in `src/harness/internal/boot/builtin/testhook.go` only; regenerate the testhook catalogue golden if one exists, and confirm the release `catalog.golden` is unchanged.
- [ ] Add the `go list -deps` test asserting `cmd/dsh` built without tags does not depend on `internal/host/diag/crashtest` (INV-G3).
- [ ] Add the built-binary tests: `TestMain` builds `cmd/dsh` with `-tags testhook`; one test per `failure` value runs it with layer `- insert: [{id: crash, name: diag.crashtest, config: {failure: "<f>"}}]` on a temp home; a twelve-run test drives `load` twelve times on one home.
- [ ] Document `diag.Go`, the crash component and the `DSH_SCENARIO_HOST4_LAYER` form in `docs/harness/areas/host-telemetry.md` implementation notes, including that product goroutines are not migrated in this story (R-4 / TS-R-4).
- [ ] Run `harness-gate` default gates on `internal/host/diag/...` and `internal/boot/builtin`; confirm no path under `docs/stories/harness-DSH-M2/` changed.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: diag.Go turns a panic into a report and a stop -- Given `diag.Go` with a temp `diag.Path` and a fake fatal stop, When the goroutine panics with a string and, separately, with a `runtime.Error`, Then each writes one `reports/report-*.txt` holding the source and the goroutine stack, names it on stderr, and calls the fake stop once [proof: service:filesystem; deps: temp home under `t.TempDir()`]
- [ ] Scenario: each crash leg exits non-zero with an owner-only report -- Given a `-tags testhook` `dsh` and a temp home, When it runs with `failure: load`, `panic` and `fault` in turn, Then each exits non-zero, writes one new report file that is owner-only (ACL on this Windows host, mode 0600 on Linux), and prints that report's path on stderr [proof: service:os-process; deps: service:go-toolchain builds the testhook binary, service:filesystem temp home]
- [ ] Scenario: twelve load failures keep ten reports -- Given one temp home, When the testhook `dsh` runs with `failure: load` twelve times, Then `reports/` holds exactly `diag.MaxReports` (10) report files and the two oldest are gone [proof: service:os-process; deps: service:go-toolchain, service:filesystem]
- [ ] Scenario: crash component absent from release builds -- Given `cmd/dsh` with no tags, When `go list -deps` runs and `catalog.golden` is compared, Then `internal/host/diag/crashtest` is not a dependency and no `diag.crashtest` row exists [proof: golden; deps: service:go-toolchain for `go list`]
- [ ] Scenario: unknown failure refused -- Given `crashtest.Config` with `failure: explode`, When the item decodes it, Then decoding fails with a config error naming the allowed values [proof: in-process; deps: none]

## Stage 4.2: Exec owner and limits

Gap G5 (record line DH-S-18.md:214, `s18-exec-product-gaps`). Component K12. Settled
`exec-owner-vocabulary` A (`owner.kind` is `job-object`, `cgroup` or `process-group`;
the internal `subprocess.ControlGroup` constant is mapped, not renamed) and
`exec-limits-source` A (limits come from `bash.Config` / `pwsh.Config` only; no
tool-input field). The `survivors` field of DH-E-EXEC-10 is out of scope.

### Implementation Steps
- [ ] Add `shellexec.Resources{MemoryBytes int64; Processes int}` with `Spec() subprocess.Limits` in `src/harness/internal/world/shellexec/limits.go`; add field `Resources` to `shellexec.Limits`; make `Limits.Validate` refuse negative values with the existing `shellexec/bad-limits`.
- [ ] Add `Resources shellexec.Resources` (`json:"resources,omitempty"`) to `bash.Config` and `pwsh.Config`; make their existing `Limits()` methods (`bash.go:33`, `pwsh.go:46`) copy it, so `Shell.Limits()` and the executor's `e.limits` carry it (no field named `Limits`).
- [ ] In `Executor.Start` (`shellexec/executor.go:156-165`) set `Limits: e.limits.Resources.Spec()` on the `subprocess.Spec` it already builds.
- [ ] Add `Owner ResultOwner` (`json:"owner"`: `kind`, `exact`, `fallback`) and `Limits ResultLimits` (`json:"limits"`: `state`, `detail`, `memoryBytes`, `processes`) to `shellexec/tools.Result`, filled from `Process.Owner()` and `Process.Limits()` after the tree is gone; map `subprocess` owner kinds onto `job-object`, `cgroup`, `process-group` (architecture.md sec. 4.2).
- [ ] Render two model-text lines after `confinement:`: `owner: <kind>` and `limits: <state>`; update any result text golden in the package.
- [ ] Add executor unit tests with the existing fake process asserting the `Spec.Limits` the fake receives, the JSON fields and the text lines for each owner rung and limit state; add the real-process test on the gate host's OS (job object here; on a Linux host without a delegated control group assert rung `process-group` and state `unavailable`, not skipped).
- [ ] Update `docs/harness/areas/execution.md` implementation notes for `resources`, the `owner`/`limits` result fields and the vocabulary mapping; no scenario text edits.
- [ ] Run `harness-gate` default gates on `internal/world/shellexec/...`; confirm no path under `docs/stories/harness-DSH-M2/` changed.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: configured resources reach the spawn spec -- Given a `bash.Config` with `resources: {memoryBytes: 268435456, processes: 64}` and the fake process, When the executor starts a command, Then the `subprocess.Spec` the fake receives has `Limits{MemoryBytes: 268435456, Processes: 64}`, and a zero `resources` gives a zero `Limits` [proof: in-process; deps: none]
- [ ] Scenario: negative resources refused -- Given `resources: {memoryBytes: -1}`, When `Limits.Validate` runs, Then it fails with `shellexec/bad-limits` [proof: in-process; deps: none]
- [ ] Scenario: result reports owner and limits per rung -- Given the fake process reporting each owner kind (`JobObject`, `ControlGroup`, `ProcessGroup`) and each limit state (`none`, `enforced`, `partial`, `unavailable`), When the bash and pwsh tools build their result, Then JSON `owner.kind` is `job-object`, `cgroup` or `process-group` respectively, `limits.state` echoes the state with the requested values, and the text has `owner: <kind>` and `limits: <state>` lines after `confinement:` [proof: in-process; deps: none]
- [ ] Scenario: real owner rung on the gate host -- Given a real bash or pwsh command started through `world/subprocess` on this Windows host with `resources` set, When it finishes, Then the result reports `owner.kind: job-object` and `limits.state: enforced` (on a Linux host: `cgroup` with a delegated group, else `process-group` with `unavailable`, asserted not skipped) [proof: service:os-process; deps: the gate host's own OS; the other OS half runs later on a lane, non-blocking]

## Stage 4.3: Windows search speed-up

Gap G8 (record line DH-S-18.md:312, `ripgrep1-windows-budget`; operator answer "Open a
follow-up workstream to speed up search.DirSource on Windows; keep the 3 s budget").
Components K17, K18. The scan scheduler in `util/search/grep.go:85-177` is not
changed; only the source and the walker's directory reads are. If the profile shows the
time is not in open and list, or the budget cannot be met with output equivalence
intact, the stage stops and raises an operator question; the budget is never changed
(TS-R-6).

### Implementation Steps
- [ ] Add the deterministic tree generator `src/harness/internal/testkit/corpus/tree.go` reading `internal/testkit/corpus/testdata/deepseek-harness.shape.json` (`seed`, `files` 22,247, `dirs`, depth and fan-out histograms, extension shares, size histogram, the four DH-S-18 probe patterns `TODO`, `return nil`, `license`, `(foo|bar|baz)\w*\(` with hit densities, `ignore` lines) and writing the tree into a given directory; commit the shape file (K18).
- [ ] Add `internal/testkit/corpus/cmd/gentree` (`-shape F -out DIR`, exit 0 / 2) so `DSH_SCENARIO_REPOS` can name a generated tree without changing RIPGREP-1.
- [ ] Add `TestBudgetDirSourceFirstMatches` in `src/harness/internal/util/search/budget_test.go`: generate the tree into `t.TempDir()`, time the first 250 matches of each probe pattern through `Grep` with `DirSource`, p95 over `corpus.MinSamples`, budget 3 s; it runs under the existing `budget` gate (`^TestBudget`, uninstrumented).
- [ ] Profile the current code on the generated corpus with `-cpuprofile` and commit the top-20 text as `internal/util/search/testdata/profile-before.txt`; if open and list do not dominate, stop here and raise a question instead of building K17a.
- [ ] Rename the current `source.go` body to `source_other.go` (`//go:build !windows`, no code change) and keep an unexported test option selecting the `os.Root` reference source on every OS.
- [ ] Add `source_windows.go`: `DirSource` keeps its exported methods and adds a bounded LRU cache of open directory handles keyed by slash name; `ReadDir` and `Open` open only the final component relative to the cached parent (`NtCreateFile` with `RootDirectory` and `FILE_OPEN_REPARSE_POINT`); a reparse point on the final component falls back to `os.Root`'s own `Open`; listing uses `GetFileInformationByHandleEx(FileIdBothDirectoryInfo)` in 64 KiB batches; handles released on walk cancel (K17a).
- [ ] Add directory read-ahead to `walk.go`: on entering a directory issue the `ReadDir` of its next `R` (default 8) subdirectories to a small pool, consume listings in the existing sorted order, cancel with the walk context; `walkOptions.readAhead = 0` restores the reference walk (K17b).
- [ ] Add the differential test: for every probe pattern and limits 1, 250 and unlimited, plus every existing search contract case, the changed source and walker return the same files, lines and order as the reference (`os.Root` source, `readAhead = 0`); commit the per-pattern reference output hashes (INV-G5).
- [ ] Add in-memory unit tests with a fake `DirSource` for read-ahead merge order, cancellation and handle-cache eviction; add a memory-limited rerun of the budget (`corpus.MemoryLimit`) for R-6.
- [ ] Record the Linux baseline: commit the ns/op of `TestBudgetDirSourceFirstMatches` from a Linux run as `testdata/budget-linux-baseline.txt` and have the test compare against it when the gate runs on Linux (non-blocking on this host).
- [ ] Update `docs/harness/areas/filesystem.md` implementation notes (the area that owns `util/search` and `DirSource`) for the Windows source, read-ahead and the generator; no scenario text edits.
- [ ] Run `harness-gate` default gates on `internal/util/search` and `internal/testkit/corpus/...` (including `budget` and `cross-compile`); confirm no path under `docs/stories/harness-DSH-M2/` changed.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: first 250 matches within budget on NTFS -- Given the generated 22,247-file tree in an NTFS `t.TempDir()` on this Windows host, When `TestBudgetDirSourceFirstMatches` runs under the `budget` gate, Then the p95 over `corpus.MinSamples` of the time to the 250th match is at most 3 s for each of the four probe patterns [proof: service:filesystem; deps: the gate host's NTFS temp dir; the generator writes the tree in the test]
- [ ] Scenario: results identical to the reference path -- Given the generated tree and the existing search contract cases, When the changed source and walker and the reference (`os.Root`, `readAhead = 0`) both search each pattern at each limit, Then files, lines and order are equal and match the committed reference hashes [proof: golden; deps: service:filesystem temp tree; committed hash file]
- [ ] Scenario: generator is deterministic -- Given the committed shape and seed, When the generator writes the tree twice into two temp dirs, Then both trees have the committed tree hash and exactly 22,247 files [proof: golden; deps: service:filesystem]
- [ ] Scenario: read-ahead keeps walk order and stops on cancel -- Given a fake in-memory `DirSource` with listings that complete out of order, When the walker runs with `readAhead = 8` and is cancelled mid-walk, Then files are handed on in sorted walk order, no listing is consumed after cancel and every fake handle is released [proof: in-process; deps: none]
- [ ] Scenario: Linux does not regress -- Given the committed Linux baseline, When the budget test runs on a Linux gate host, Then its ns/op is not worse than the baseline beyond the test's stated tolerance (reported non-blocking when the gate host is Windows) [proof: service:filesystem; deps: the gate host's filesystem; Linux comparison runs only on a Linux gate host]

## Stage 4.4: Windows swap refusal codes

Gap G9 (record lines DH-S-18.md:284-285; DH-S-12.md:216-217 `fs1-swap-io-codes`).
Component K19. Precondition discharged: `fs1-swap-io-codes` is answered A for this
story (architecture.md sec. 8.2): the product re-resolves the path and classifies; the
FS-1 allowed set (`fs/sandbox-denied`, `fs/not-found`, `fs/not-directory`) is
unchanged. `mapErr` keeps its signature and body.

### Implementation Steps
- [ ] Add `ident_windows.go` with `objectID{volume uint64; file [16]byte}`, `ident{parent, target objectID; parentExists, exists, reparse bool}` and `identIn(root *os.Root, name string)`: parent from `root.OpenRoot(filepath.Dir(name))` via `GetFileInformationByHandleEx(FileIdInfo)`; target opened relative to that parent with `FILE_READ_ATTRIBUTES` and `FILE_OPEN_REPARSE_POINT`, `reparse` from `FileAttributeTagInfo`; missing parent or target recorded as absent; add `ident_other.go` returning a zero `ident`.
- [ ] Add `attemptRec{pin *pinned; sides [2]side; n int}` and `side{role, path, dir, name string; id ident; recorded bool}` with `(*attemptRec).capture(role, root, path, dir, name)` (no-op off Windows; a capture failure leaves `recorded = false`); change `mutate` to `mutate(ctx, what, c *pinned, attempt func(*attemptRec) error)`, resetting the record each attempt, and update its three callers.
- [ ] Capture in `writeAt` and `deleteAt` right after `openRoot(dir)` and again in `writeAt` after `mkdirAll`; capture `source` and `destination` in `moveAt` on the one write root `c.rootOf(sp, dp)` and re-capture `destination` after its `mkdirAll` (`src/harness/internal/world/fs/local/mutate.go`).
- [ ] Add `swap_windows.go` / `swap_other.go` with `isSwapTransient` (errno 32, 303, 1920, 1921, 4390; errno 5 only with a recorded `reparse` side; always false off Windows) and `classify` / `classifyWith(err, what, rec, reresolve)` implementing the four rules of architecture.md sec. 3.2.9, measuring each side under its captured `side.dir` and using `rec.pin.fence` / `rec.pin.rootFor` only as the sandbox check (INV-G6).
- [ ] Route both terminal branches of `mutate` through `classify`: the `default` branch and the `changed` branch once `maxChanges` (64) is spent; the `relinked` branch, retry budget, sleep and `rooted()` are unchanged.
- [ ] Add `classifyWith` unit tests on all OSes for the four rules, the create case, the reparse-gated errno 5, both move sides, the no-record case and `TestMutateClassifiesExhaustedChanges` (64 `changed{Errno(32)}` then classified).
- [ ] Add Windows-only NTFS tests: real `identIn` (stable IDs, changed ID after a swap, `exists=false` for a missing target), `TestClassifyNestedStablePathKeepsCode` and its junction twin, `TestClassifyMoveOverlappingRootsStable` (roots `W` and `W/sub`) and its junction twin; extend the existing `fs/local` swap stress test to assert every refusal code is in the allowed set.
- [ ] Update `docs/harness/areas/filesystem.md` implementation notes with the Windows swap mapping table (architecture.md sec. 4.7); no scenario text edits.
- [ ] Run `harness-gate` default gates on `internal/world/fs/local` (vet and cross-compile cover the non-Windows build); confirm no path under `docs/stories/harness-DSH-M2/` changed.

### Dependencies
- _none -- start stage_

### Test Scenarios
- [ ] Scenario: swapped paths map into the allowed set -- Given `classifyWith` with an injected errno 32 and re-resolution results for a path that now escapes the root, has a missing component, has a non-directory parent, and has a changed target ID, When it classifies each, Then the codes are `fs/sandbox-denied`, `fs/not-found`, `fs/not-directory` and `fs/not-found` respectively [proof: in-process; deps: none -- runs on every OS through the build-tag split]
- [ ] Scenario: stable or unrecorded paths keep their code -- Given an injected errno 32 with an unchanged identity, an injected errno 5 on a non-reparse side, and an attempt with no recorded side, When `classifyWith` runs, Then each returns exactly `mapErr`'s result (`fs/io` or `fs/permission-denied`) [proof: in-process; deps: none]
- [ ] Scenario: exhausted change budget is classified -- Given an attempt that returns `changed{Errno(32)}` 64 times, When `mutate` ends, Then with a swapped identity the error is `fs/not-found` and with a stable identity it is the `mapErr` result, not a bare `fs/io` from the old path [proof: in-process; deps: none]
- [ ] Scenario: overlapping-root move stays stable -- Given write roots `W` and `W/sub` and a move of `W/sub/file` to `W/other` with an injected sharing violation and no swap, When `TestClassifyMoveOverlappingRootsStable` runs with real capture on NTFS, Then the result is `fs/io`; and when `W/sub` is replaced by a junction after capture, the result is `fs/not-found` (or `fs/sandbox-denied` when the junction leaves every root) [proof: service:filesystem; deps: the gate host's NTFS temp dir on this Windows host; compiled elsewhere by `vet`]
- [ ] Scenario: real link-swap loop yields only allowed codes -- Given the existing `fs/local` swap stress test on an NTFS temp dir, When writes race a junction swap for its configured iterations, Then every refusal code is one of `fs/sandbox-denied`, `fs/not-found`, `fs/not-directory`, and none is `fs/io` or `fs/permission-denied` [proof: service:filesystem; deps: the gate host's NTFS temp dir; the FS-1 scenario run itself is out of story]
- [ ] Scenario: non-Windows behaviour unchanged -- Given the non-Windows build, When the existing `fs/local` tests run and `isSwapTransient` is called with any error, Then all existing tests pass and `isSwapTransient` returns false [proof: in-process; deps: none -- `ident_other.go`/`swap_other.go` compiled by the cross-compile gate]
