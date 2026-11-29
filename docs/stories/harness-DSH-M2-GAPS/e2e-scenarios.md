---
title: "dsh M2 closure -- code gaps for the guarded and acceptance runs: E2E scenarios"
storyId: "harness:DSH-M2-GAPS"
---

**harness:DSH-M2-GAPS -- E2E scenarios** (title in front matter; every H1 below is a phase)

> Read before running anything in this file:
>
> - These are the scenarios QA runs to accept the ten code gaps G1..G10 of the
>   owner-reviewed M2 closure plan (part C3). Phases and stages follow
>   [implementation-plan.md](implementation-plan.md) one to one; component ids (K1..K23),
>   invariants (INV-G1..INV-G9) and the gate-local resources come from
>   [architecture.md](architecture.md) ("Test & Environment Contract"); scope and hard
>   constraints (HC-1..HC-24) come from [tech-spec.md](tech-spec.md).
> - **Operator pin 2 / M2-DEC-1.** No scenario here runs an M2 scenario (DH-E-STORE-*,
>   DH-E-TOOLCHAIN-*, DH-E-HOST-4, DH-E-EXEC-*, DH-E-CONTEXT-2, DH-E-STORAGE-6,
>   DH-E-RIPGREP-1, DH-E-FS-*) as evidence, writes under
>   `docs/stories/harness-DSH-M2/evidence/`, edits either `closure.md`, or changes
>   built-through or impl.md ticks. The scenario IDs are named only to say which later
>   operator run a gap unblocks.
> - **Operator pin 1.** No scenario invokes `tools/harness-gate/lanes/win.ps1` or
>   `wsl.sh`, `harness-gate guarded`, the S17 job or the S18 fleet. Those runs happen
>   later, outside the iteration; they are never acceptance for a stage and an evaluator
>   must not fail or defer a stage for their absence.
> - **Every phase is `inline`.** The gate host (this worktree is Windows/NTFS; CI also
>   runs `ubuntu-latest`) has no docker and no provisioned service. Each scenario stands
>   its dependencies up inside the Go test process: `t.TempDir()` homes and workspaces,
>   binaries built by `TestMain` with the gate's toolchain, the embedded SQLite store,
>   `httptest` / `net.Listen("tcp", "127.0.0.1:0")` for loopback. No scenario reads a
>   connection-string environment variable, so none can skip for a missing service.
> - **OS halves are build-tag splits, not skips.** Where a gap has a Windows half and a
>   POSIX half (G5, G7 privacy, G8, G9), the half for the gate host's OS runs and
>   asserts; the other half is compiled by the `vet` per-OS build and the cross-compile
>   gate and runs when the gate runs on that OS (informational for this stage, per the
>   Test & Environment Contract). Scenarios that depend on an optional host tool
>   (a second shell, `shellcheck`) are tagged `@informational` and are not required.

## Conventions

| Item | Meaning |
|---|---|
| Scenario id | `E2E-G<gap>-<nn>`; `E2E-SCOPE-<phase>` is the per-phase diff guard |
| `@proof:<kind>` | The architecture proof strategy: `in-process`, `golden`, `service:filesystem`, `service:os-process`, `service:go-toolchain`, `service:sqlite`, `service:loopback-http` |
| `@required` | Must pass on the gate host for the stage to be accepted |
| `@informational` | Runs when an optional host tool or the other OS is present; never blocks the stage |
| `<tmp>` | A directory from `t.TempDir()`; `<home>` is a temp `dsh` home under it |
| Release `dsh` | `GOWORK=off go build ./cmd/dsh` with **no** build tags |
| Testhook `dsh` | `GOWORK=off go build -tags testhook ./cmd/dsh` |

Common commands (from the repository root):

```text
-- one package, as the gate runs it
GOWORK=off go -C src/harness test -race -shuffle=on -count=1 ./internal/boot/...
-- the full default gate set on the tree
GOWORK=off go -C tools/harness-gate run . --root ../..
-- the budget gate alone (G8)
GOWORK=off go -C src/harness test -run '^TestBudget' -count=1 ./internal/util/search
```

Stage acceptance (HC-2) = the stage's `@required` scenarios below **plus** the default
`harness-gate` gates (gofmt, vet with project analyzers, race/shuffle test, coverage
85% per package, trace, scenario-index, policy-text, budget, cross-compile) on the
packages the stage changes.

---

# Phase 1: Model routes and replay

Stages 1.1 (G1, Claude Code release route; K1, K2, K23) and 1.2 (G3, toolchain record and
replay; K5..K9). Stage 1.2 depends on 1.1 (the record route is G1's `llm.claude-code`
and `claude-standin`).

### Setup
- **Type**: inline
- **Local**: `GOWORK=off go -C src/harness test -race -shuffle=on -count=1 ./internal/boot/... ./internal/llm/... ./internal/testkit/claudestandin/... ./internal/testkit/fixture/... ./internal/cli/headless/...`, then `GOWORK=off go -C src/harness test -tags replay -count=1 ./test/replay/...` and `GOWORK=off go -C tools/harness-gate test -count=1 -run 'Rehearse|ReplayCheck' .`. No signed-in Claude Code client, no model key and no network are needed; tests that need `dsh` or `claude-standin` build them in `TestMain`.
- **CI runner**: GitHub-hosted `ubuntu-latest` and `windows-latest`, the `harness` job matrix of `.github/workflows/ci.yml` (`harness-gate` default gates). No self-hosted runner.
- **Secrets**: none. Tests unset every `modelKeyRefs` name and point `HOME`, `XDG_CONFIG_HOME`, `CLAUDE_CONFIG_DIR`, `COPILOT_HOME` and `DSH_HOME` at empty temp dirs.
- **Pre-test bootstrap**: none (Go 1.27.4 toolchain already on the gate host).
- **Gate provisioning**: everything is in-process or a child the test builds. `TestMain` runs `go build` (no tags) of `cmd/dsh` and `go build -tags e2e` of `internal/testkit/claudestandin/cmd/claude-standin` into one `t.TempDir()`; the stand-in replays committed `claudecode/testdata/*.jsonl` fixtures through `STANDIN_FIXTURE`; the store is the embedded SQLite `<home>/dsh.db`, read back through `session/store/sqlite`. There is no connection env var, so no scenario can skip for a missing dependency.

### Scenarios

#### Feature: G1 -- the Claude Code route is in the release catalogue (Stage 1.1)

- **Scenario:** E2E-G1-01 Release catalogue lists `llm.claude-code` and no testhook route `@required @proof:golden`
  ```gherkin
  Given a tree with Stage 1.1 applied and no build tags
  When TestCatalogListsComponentsByName (DH-T-BOOT-3) compares the release catalogue with
    src/harness/internal/boot/catalog/testdata/catalog.golden
  Then the golden holds exactly one row "llm.claude-code"
  And it holds no row "llm.testkit-claude-code"
  And the test passes without -update
  ```

- **Scenario:** E2E-G1-02 A release `dsh` answers a headless turn on the `claude-code` route `@required @proof:service:sqlite`
  ```gherkin
  Given a release dsh and an e2e-tagged claude-standin built by TestMain into <tmp>/bin
  And the layer src/harness/internal/boot/builtin/testdata/claude-code-select.yml expanded with
    program=<tmp>/bin/claude-standin, model="m-test", fixture=<one-turn fixture>
  And an empty workspace <tmp>/ws and an empty home <home>
  When the test runs "dsh --home <home> --layer <layer> headless --json 'say ready'" in <tmp>/ws
  Then the process exits 0
  And the last stdout line is a run/result object carrying a session id
  And stdout carries the fixture's assistant text
  And the session exported from <home>/dsh.db has a request header with route "claude-code"
    and model "m-test"
  ```

- **Scenario:** E2E-G1-03 Route selection is `cli.headless` config, not a new flag `@required @proof:service:os-process`
  ```gherkin
  Given the same release binaries and the selection layer
  When the layer's cli.headless merge sets route "no-such-route" instead of "claude-code"
  Then dsh headless exits non-zero with an error naming "no-such-route"
  And the stand-in recorded no start
  When headless.Parse is called in-process with ["--model", "x"]
  Then it returns a cli/usage error (no --model flag was added)
  ```

- **Scenario:** E2E-G1-04 Only `claude-code` runs unconfined in a release build (INV-G2) `@required @proof:in-process`
  ```gherkin
  Given the release catalogue built from builtin.Sets() with no tags
  When the resolver-enumeration test collects every compiled-in policy.Config.UnconfinedHelpers key
  Then the set equals {"claude-code"}
  And a release item asking to run any other helper kind unconfined is refused
  ```

- **Scenario:** E2E-G1-05 Default profiles mount no model route (INV-G1) `@required @proof:in-process`
  ```gherkin
  Given the embedded bundles (base, core, sdk, sdk-minimal, headless) and every shipped preset
  When each is resolved against the release catalogue
  Then none mounts llm.claude-code
  And profile.Coverage passes because optional.yml has one row for llm.claude-code
  ```

- **Scenario:** E2E-G1-06 A route `env` naming a stored secret is refused `@required @proof:in-process`
  ```gherkin
  Given an llm.claude-code config whose env map has a key equal to a name held by human.secrets
  When the item decodes and starts
  Then it fails with a config error naming the env key
  And no claude-code route is registered on llm.RuntimeKey
  ```

- **Scenario:** E2E-G1-07 `claudecode` tests unchanged after the stand-in moves to `testkit/claudestandin` `@required @proof:service:os-process`
  ```gherkin
  Given the claudecode package tests now drive internal/testkit/claudestandin
  When "go test -race -shuffle=on ./internal/llm/provider/claudecode/..." runs
  Then every pre-existing test passes with its original testdata/*.jsonl fixtures and assertions
  And "git diff" shows no change under internal/llm/provider/claudecode/testdata/
  ```

#### Feature: G3 -- TOOLCHAIN record and replay have runnable paths (Stage 1.2)

- **Scenario:** E2E-G3-01 Keyless release replay of `rehearsal-replay` passes `@required @proof:service:os-process`
  ```gherkin
  Given a release dsh built by TestMain
  And HOME, XDG_CONFIG_HOME, CLAUDE_CONFIG_DIR, COPILOT_HOME and DSH_HOME set to empty temp dirs
  And every modelKeyRefs name removed from the child environment
  When "dsh headless --replay src/harness/internal/testkit/scenarios/testdata/rehearsal-replay" runs
  Then it exits 0
  And stderr reports neither replay/unscripted nor replay/unconsumed
  And the run's workspace copy equals rehearsal-replay/workspace.expected/
  And the committed rehearsal-replay/workspace/ is byte-identical before and after
  ```

- **Scenario Outline:** E2E-G3-02 Replay failures exit 1 with a named cause `@required @proof:service:os-process`
  ```gherkin
  Given a copy of rehearsal-replay in <tmp> tampered by <tamper>
  When "dsh headless --replay <tmp>/rehearsal-replay" runs on the release binary
  Then it exits 1
  And the output names <cause>

  Examples:
    | tamper                                 | cause                  |
    | one extra recorded turn appended       | replay/unconsumed      |
    | session.jsonl truncated mid-turn       | replay/unscripted      |
    | one file edited in workspace.expected/ | a workspace difference |
  ```

- **Scenario Outline:** E2E-G3-03 Bad replay usage exits 64 before any route starts `@required @proof:in-process`
  ```gherkin
  Given dsh headless arguments <args>
  When headless.Parse and the run's manifest check handle them
  Then the result is exit 64 with cli/usage
  And no route is started

  Examples:
    | args                                                             |
    | --replay <dir> --session s1                                      |
    | --replay <dir> fix the bug                                       |
    | --replay <dir> --command /x                                      |
    | --replay <missing dir>                                           |
    | --replay <dir whose scenario.json has an unknown field>          |
    | --replay <dir whose scenario.json has profile "sdk">             |
    | --replay <dir whose scenario.json os list excludes the host OS>  |
  ```

- **Scenario:** E2E-G3-04 `--replay` never reaches a live route (INV-G4) `@required @proof:in-process`
  ```gherkin
  Given a valid scenario directory
  When the headless run builds its in-memory layer
  Then the layer inserts exactly one item
  And that item's name is "llm.replay"
  And its config holds scenario, route and model, with mode and requests empty
  ```

- **Scenario:** E2E-G3-05 `llm.replay` is a release item, unmounted by default `@required @proof:golden`
  ```gherkin
  Given the release catalogue
  When catalog.golden is compared and every shipped profile and preset is resolved
  Then the golden holds one "llm.replay" row
  And no shipped profile or preset mounts llm.replay
  And a testhook build lists llm.replay exactly once (not registered twice)
  ```

- **Scenario:** E2E-G3-06 The manifest move is schema-neutral `@required @proof:golden`
  ```gherkin
  Given every committed scenario.json under src/harness
  When each is decoded by replay.ReadScenario and by fixture.ReadManifest
  Then both decodes are equal field by field
  And a manifest with an unknown field is refused by both (DisallowUnknownFields kept)
  And the existing internal/testkit/fixture tests pass unchanged
  ```

- **Scenario:** E2E-G3-07 Committed rehearsal oracles stay as committed `@required @proof:golden`
  ```gherkin
  Given rehearsal-replay/ with committed log.expected.jsonl and requests.expected/
  When the replay-tagged test/replay runner replays it keyless with DSH_REPLAY_REFRESH unset
  Then every oracle compares equal
  And no file in the directory is rewritten (bytes and mtimes unchanged)
  ```

- **Scenario:** E2E-G3-08 Seed and layered directories are skipped, never passed `@required @proof:service:filesystem`
  ```gherkin
  Given a t.TempDir() testdata root holding
    | dir        | contents                                                     |
    | recorded   | copy of a committed recorded scenario (has session.jsonl)    |
    | toolchain-1| scenario.json (recording: live), workspace/, no session.jsonl |
    | layered    | its own layer.yml                                            |
    | broken     | scenario.json (recording: authored), no session.jsonl        |
  And DSH_REPLAY_REFRESH=1
  When classify runs on each dir and the per-entry subtest driver runs over the root with a stub play
  Then the kinds are recorded, seed, layered and an error respectively
  And the toolchain-1 subtest is SKIP with "toolchain-1 skipped (unrecorded live seed)"
  And the layered subtest is SKIP naming "own layer.yml"
  And the broken subtest FAILS
  And only the recorded entry reaches play
  And the seed dir's file list and bytes are identical before and after
  ```

- **Scenario:** E2E-G3-09 The committed `toolchain-1` seed keeps the replay suite green `@required @proof:golden`
  ```gherkin
  Given the committed src/harness/test/replay/testdata/toolchain-1/ with no session.jsonl
  When "go test -tags replay -v ./test/replay/..." runs in the worktree with no operator recording
  Then the package exits 0
  And toolchain-1 is reported SKIP "unrecorded live seed" in both TestReplayMatchesTheCommittedOracle
    and TestReplayIsDeterministicAndLeavesTheFixture
  And every recorded scenario still compares equal to its committed oracle
  ```

- **Scenario:** E2E-G3-10 `dsh-replay record` writes only after the comparison passes `@required @proof:service:os-process`
  ```gherkin
  Given a release dsh, claude-standin playing claudecode/testdata/tool-ran.jsonl, and a copy of toolchain-1/
  When "dsh-replay record --bin <dsh> --scenario <copy> --home <home> --workspace <ws>
        --route claude-code --model m-test --program <claude-standin>" runs
  Then it exits 0 and prints "toolchain-1 executed"
  And the copy gains session.jsonl, log.expected.jsonl and requests.expected/
  When the same command runs with workspace.expected/ edited so the comparison fails
  Then it exits 1
  And the copy's file list and bytes are unchanged (no partial rename)
  ```

- **Scenario:** E2E-G3-11 Canonical TOOLCHAIN-1 templates reach the front `@required @proof:in-process`
  ```gherkin
  Given the pinned DSH_SCENARIO_TOOLCHAIN1_RECORD and DSH_SCENARIO_TOOLCHAIN1_REPLAY templates
  When TestTemplatesRunTheFront expands each with test placeholders
  Then each argv's first word is dsh-replay and its verb is record or replay respectively
  And the remaining flags parse without a usage error
  ```

- **Scenario:** E2E-G3-12 The TOOLCHAIN-2 replay clause is no longer OPEN `@required @proof:in-process`
  ```gherkin
  Given replayCheckAt(root) pointed at a fake bin that exits 0, and at one that exits 1
  When (*Config).replay runs each with the rehearse.go:57 signature unchanged
  Then the first prints "replay of rehearsal-replay passed"
  And the second prints the failure and the clause fails
  And neither prints "OPEN, not built"
  And only the host-matching artifact is executed
  ```

- **Scenario:** E2E-SCOPE-1 Phase 1 touches no M2 record `@required @proof:in-process`
  ```gherkin
  Given the Stage 1.1 and Stage 1.2 commits
  When "git diff --name-only <base>..<stage head>" is listed
  Then no path starts with docs/stories/harness-DSH-M2/
  And docs/harness/areas/llm.md and util-test-support.md change only in implementation notes
  ```

---

# Phase 2: Instruction and storage wiring

Stages 2.1 (G6, release instruction files; K13, K14, K22) and 2.2 (G7, storage seed and
cache layout; K15, K16). Both depend on Stage 1.2 (`llm.replay` in release, `--replay`);
Stage 2.2 also depends on 2.1 (bootable workdir topology). Answers used: G6
`context2-workdir-scope` A, `context2-route-item` A; G7 `s18-storage6-cache-dir` A,
`s18-storage6-spill-refusal` A, `storage6-seed-path` A, `storage6-image-input` A. G7's
code follows these story answers; DH-S-18.md:380-381 keep their M2-era text (TS-R-11)
and no scenario reads or edits them.

### Setup
- **Type**: inline
- **Local**: `GOWORK=off go -C src/harness test -race -shuffle=on -count=1 ./internal/boot/... ./internal/context/instructions/... ./internal/session/views/... ./internal/storage/... ./internal/world/fs/tools/... ./internal/cli/headless/...`, then `GOWORK=off go -C src/harness test -tags replay -count=1 ./test/replay/...`. On Windows the privacy assertions use the owner-only ACL; on Linux the same tests assert POSIX modes.
- **CI runner**: GitHub-hosted `ubuntu-latest` and `windows-latest`, the `harness` job matrix of `.github/workflows/ci.yml`.
- **Secrets**: none. The `llm.deepseek` test key is a random value the test generates and supplies through `human.secrets`' env backend under a test-only name; it is not a stored credential and never leaves loopback.
- **Pre-test bootstrap**: none.
- **Gate provisioning**: release `dsh` is built by `TestMain` with no tags; the scripted model is the release `llm.replay` item reading committed `session.jsonl` and writing request bodies to a temp `requests/` dir; the `llm.deepseek` endpoint is an `httptest.NewServer` on `127.0.0.1` in the test; homes, workdirs, `AGENTS.md`, `spill/` and `cache/` live under `t.TempDir()`; the store is the embedded SQLite `<home>/dsh.db`. No connection env var exists, so nothing skips.

### Scenarios

#### Feature: G6 -- a release dsh loads instruction files (Stage 2.1)

- **Scenario:** E2E-G6-01 Catalogue lists the new release items `@required @proof:golden`
  ```gherkin
  Given Stage 2.1 applied with no build tags
  When TestCatalogListsComponentsByName compares with catalog.golden
  Then the golden has exactly one row each for context.instructions, session.views and llm.deepseek
  And llm.replay (from Stage 1.2) is still present once
  ```

- **Scenario:** E2E-G6-02 A release dsh sends `AGENTS.md` and sees an edit on the next request `@required @proof:service:os-process`
  ```gherkin
  Given a release dsh, a temp workdir <wd> holding AGENTS.md with text "T1-alpha"
  And a layer inserting {id: replay, name: llm.replay, config: {scenario: <two-turn dir>, requests: <tmp>/requests}}
  And the same layer merging preset.standard children {shellexec.tools: null, fs.tools: null}
  When turn one runs, AGENTS.md is rewritten to "T2-beta", and turn two runs
  Then the standard preset revision reported for the session is usable (not Broken)
  And <tmp>/requests/000.json contains an <instructions> block with "T1-alpha"
  And <tmp>/requests/001.json contains an <instructions> block with "T2-beta" and not "T1-alpha"
  And both turns exit 0 with no network access
  ```

- **Scenario:** E2E-G6-03 No instruction file means no instructions block `@required @proof:service:os-process`
  ```gherkin
  Given the same release run with no AGENTS.md in <wd> and empty user-chain homes
  When one scripted turn runs
  Then <tmp>/requests/000.json has no <instructions> block
  And the turn exits 0
  ```

- **Scenario:** E2E-G6-04 C-3 members mount in a release headless boot `@required @proof:in-process`
  ```gherkin
  Given builtin.Sets() with no tags plus the keyless fake-route item of internal/boot/profiles_test.go (launchOptions)
  And the edited core.yml and base.yml
  When TestReleaseHeadlessBootMountsC3Members launches the headless profile through boot.Process on a temp home
  Then the run reaches ready and stops with status 0
  And the composed tree mounts session.views, session.workdir, fs.local, fs.ops, sandbox.policy and session.title
  And none of them is disabled
  And session/views.Key resolves from a probe item's context
  ```

- **Scenario:** E2E-G6-05 The `core` composition carries the C-3 members statically `@required @proof:in-process`
  ```gherkin
  Given profile.Definitions()
  When the core definition's bundles are composed statically against the release catalogue
  Then the composed entries name session.views, session.workdir, fs.local, fs.ops and sandbox.policy
  And profile.Coverage reports no item that is both mounted and listed in optional.yml
  ```

- **Scenario:** E2E-G6-06 The `standard` preset gains `context.instructions` and pre-existing issues are pinned `@required @proof:in-process`
  ```gherkin
  Given the shipped agentpreset/presets/standard.yml and the release catalogue
  When TestReleaseStandardPresetChildren resolves standard without any layer
  Then persona and context.instructions resolve
  And the remaining child issues equal the pinned pre-existing list (children.shellexec.tools unknown)
  ```

- **Scenario:** E2E-G6-07 `llm.deepseek` answers through a layer only `@required @proof:service:loopback-http`
  ```gherkin
  Given the release catalogue and an httptest server on 127.0.0.1 scripted with one Anthropic Messages reply
  And a test key value K supplied through human.secrets' env backend under a test-only secret name
  When a layer inserts {name: llm.deepseek, config: {baseURL: <loopback URL>, key: "secret://<test name>"}}
    and one turn runs
  Then the loopback server, not deepseek.BaseURL, receives exactly one POST /v1/messages
  And that request carries K in its key header
  And the turn returns the scripted text
  ```

- **Scenario:** E2E-G6-08 Default profiles still mount no model route (INV-G1) `@required @proof:in-process`
  ```gherkin
  Given every shipped profile and preset
  When each is resolved against the release catalogue with no layer
  Then none mounts llm.replay, llm.claude-code or llm.deepseek
  ```

#### Feature: G7 -- STORAGE-6 has a seed path and a private cache layout (Stage 2.2)

- **Scenario:** E2E-G7-01 `home.Ensure` creates private cache directories `@required @proof:service:filesystem`
  ```gherkin
  Given an empty temp home
  When home.Ensure runs
  Then <home>/cache and <home>/cache/request-images exist
  And home.Layout.Dirs() lists both
  And on a Windows gate host each carries an owner-only ACL
  And on a Linux gate host each has mode 0700
  ```

- **Scenario:** E2E-G7-02 An older layout is upgraded in place `@required @proof:service:filesystem`
  ```gherkin
  Given a temp home created by the pre-change layout (no cache/)
  When home.Ensure runs again
  Then cache/ and cache/request-images/ are created private
  And every pre-existing directory and file is unchanged
  ```

- **Scenario:** E2E-G7-03 A group-writable `spill/` fails only the spill store `@required @proof:service:filesystem`
  ```gherkin
  Given a temp home whose spill/ is widened (group-writable mode on Linux, an added group ACE on Windows)
  And a stub catalogue holding storage.spill, storage.spill.policy and one unrelated item
  When a session boots in-process
  Then home.Check succeeds
  And storage.spill fails with spill/not-private
  And storage.spill.policy fails as its unsatisfied dependant
  And the unrelated item starts, and a session without spill items starts
  And "dsh status" exits 0 with the spill line marked refused
  ```

- **Scenario:** E2E-G7-04 Other private directories still refuse the whole home `@required @proof:service:filesystem`
  ```gherkin
  Given a temp home whose secrets/ is widened
  When home.Check runs
  Then it refuses the whole home exactly as before the change
  ```

- **Scenario:** E2E-G7-05 The seed path stores one spill file cited by one tool result `@required @proof:service:sqlite`
  ```gherkin
  Given a release dsh built by TestMain and the committed src/harness/test/replay/testdata/storage6-seed/
  When "dsh --home <home> --layer storage6-seed/layer.yml headless --replay storage6-seed --attach pixel.png" runs
  Then it exits 0
  And the standard preset revision is usable (the layer nulls shellexec.tools)
  And the agent's tool list holds "read"
  And <home>/spill/ holds exactly one file
  And <home>/dsh.db holds exactly one tool/result event whose footer cites that file
  ```

- **Scenario:** E2E-G7-06 The seed image leg stores one attachment and one request image `@required @proof:service:filesystem`
  ```gherkin
  Given the same seed run with workspace/pixel.png passed as --attach pixel.png
  When the run completes
  Then <home>/blobs/v1/names/ holds exactly one attachment
  And <home>/cache/request-images/ holds exactly one owner-only file
  ```

- **Scenario Outline:** E2E-G7-07 Bad `--attach` usage exits 64 `@required @proof:service:filesystem`
  ```gherkin
  Given dsh headless arguments <args> with fixture files under t.TempDir()
  When headless.Parse and the run's attachment check handle them
  Then the result is exit 64 with cli/usage and no route starts

  Examples:
    | args                     |
    | --attach <missing file>  |
    | --attach <notes.txt>     |
    | --attach                 |
  ```
  And two `--attach a.png --attach b.png` flags parse into two attachments in that order.

- **Scenario:** E2E-G7-07b `--attach` is honoured on an ordinary task run without `--replay` `@required @proof:service:sqlite`
  ```gherkin
  Given a release dsh built by TestMain, a temp home <home> and a workspace <ws> holding a.png and b.png
  And a layer (not the --replay flag) inserting
    {id: replay, name: llm.replay, config: {scenario: <one-turn dir>, requests: <tmp>/requests}}
    and {id: attach, name: storage.attachments}
  And the same layer applying the established test-local merge
    {id: preset.standard, name: agent.preset, merge: {children: {shellexec.tools: null}}}
    (the storage6-seed/layer.yml form; the shipped preset stays Broken without it, E2E-G7-08)
  When "dsh --home <home> --layer <layer> headless --attach a.png --attach b.png describe the images"
    runs in <ws> with no --replay flag
  Then the standard preset revision reported for the session is usable (not Broken) before the turn
  And it exits 0
  And <home>/blobs/v1/names/ holds exactly two attachments
  And <home>/cache/request-images/ holds exactly two owner-only files
  And <tmp>/requests/000.json carries two image parts, a.png's before b.png's, followed by the task text
  And the session in <home>/dsh.db holds the two image-part events in the same order
  ```
  This is the non-replay half of implementation-plan.md Stage 2.2 ("honoured with and
  without `--replay`"); E2E-G7-06 is the replay half.

- **Scenario:** E2E-G7-08 The shipped `standard` preset is unchanged by default and usable with the seed layer `@required @proof:in-process`
  ```gherkin
  Given the embedded presets, optional.yml and the release catalogue
  When TestStorage6SeedLayerMakesStandardUsable resolves standard without the seed layer
  Then persona and fs.tools resolve, exactly one issue remains (children.shellexec.tools, unknown component),
    and the preset is Broken
  When the seed layer.yml merge is applied
  Then standard resolves with no issue and installs as usable
  And CheckCoverage passes with fs.tools preset-mounted (no optional.yml row) and one row each for
    storage.spill, storage.spill.policy and storage.attachments
  ```

- **Scenario:** E2E-G7-09 `fs.tools` spill lookup is optional `@required @proof:service:filesystem`
  ```gherkin
  Given fs.tools mounted with no spill.Key provider
  When read is called on a file larger than the read limit
  Then the result carries today's no-reference footer and fs.tools has no hard dependency on storage.spill
  Given storage.spill mounted before fs.tools
  When the same read runs
  Then the footer cites a spill file that exists on disk under <home>/spill/
  ```

- **Scenario:** E2E-G7-10 The generic replay suite does not pass the seed `@required @proof:golden`
  ```gherkin
  Given the committed storage6-seed/ holding its own layer.yml
  When "go test -tags replay -v ./test/replay/..." runs
  Then storage6-seed is reported SKIP (layered; driven by its stage test), never PASS
  And the package exits 0
  ```

- **Scenario:** E2E-SCOPE-2 Phase 2 touches no M2 record `@required @proof:in-process`
  ```gherkin
  Given the Stage 2.1 and Stage 2.2 commits
  When "git diff --name-only <base>..<stage head>" is listed
  Then no path starts with docs/stories/harness-DSH-M2/ (DH-S-18.md:379-381 keep their text)
  And docs/harness/areas/context-compaction-skill.md, session-views.md and storage.md change only in
    implementation notes
  ```

---

# Phase 3: Scenario inputs and dispatch

Stages 3.1 (G2, STORE scenario driver; K3, K4) and 3.2 (G10, S17 dispatch job and
committed inputs; K20, K21). Stage 3.2 depends on 3.1 (the `tools/harness-gate/inputs`
package and encoding). The driver is test-only (`testhook,e2e`); STORE-6 seeding uses
`storage/attachments` and `storage/spill/local` in the driver's own process, so this
phase does not need Phase 2. No scenario dispatches the `s17` job or runs
`harness-gate guarded`.

### Setup
- **Type**: inline
- **Local**: `GOWORK=off go -C tools/harness-gate test -race -shuffle=on -count=1 ./...` and `GOWORK=off go -C src/harness test -tags testhook,e2e -race -count=1 ./internal/testkit/scenariodriver/...`. The workflow-lint test fetches the pinned `github.com/rhysd/actionlint` and `mvdan.cc/sh/v3` through the Go module cache like any other module dependency.
- **CI runner**: GitHub-hosted `ubuntu-latest` and `windows-latest`, the `harness` job matrix of `.github/workflows/ci.yml`. The `s17` job's own runner (`[self-hosted, linux, dsh-e1, dsh-signed-in-claude, dsh-signed-in-copilot]`) is only parsed as text here, never used.
- **Secrets**: none. `s17.env` and `guarded-dh-s-16.env` are committed data and are scanned by `modelKeyRefs` to prove they hold no credential or model-key name.
- **Pre-test bootstrap**: none.
- **Gate provisioning**: the driver tests build a testhook `dsh`, `dsh-scenario-driver` (`-tags testhook,e2e`) and the G2-owned `claude-stub` (`-tags e2e`, installed as `claude` in `<tmp>/stub/`) in `TestMain` into `t.TempDir()`; the stub plays a committed fixture so STORE-2's templates run without an installed, signed-in or networked Claude client. `serve` is started asynchronously, awaited for readiness under a deadline and killed and reaped in `t.Cleanup`; `delete-begin` is likewise started asynchronously, read until `chunk=1` and then killed and reaped; the FS-3 editor script is started and stopped by the test through its `<stop>` file (FS-3 has no driver templates); it listens on `127.0.0.1:0`; the scripted model is `llm.replay`; the store is the embedded SQLite `<home>/dsh.db`. Shell round-trips use the gate host's own shell (`cmd /C` and `powershell.exe` on Windows, `sh -c` on Linux), which is part of the OS image. A second shell (`pwsh` on Linux, `sh` on Windows) and `shellcheck` are optional and covered only by `@informational` scenarios. `GITHUB_ENV` is a temp file. Nothing reads a connection env var.

### Scenarios

#### Feature: G2 -- the guarded STORE and FS-3 inputs resolve to a real driver (Stage 3.1)

- **Scenario:** E2E-G2-01 Every STORE and FS-3 input has a committed value of the right shape `@required @proof:service:filesystem`
  ```gherkin
  Given the scenario sources of DH-E-STORE-1, DH-E-STORE-2, DH-E-STORE-6 and DH-E-FS-3
  And the committed tools/harness-gate/inputs/guarded-dh-s-16.env
  When guarded.Inputs derives the needed DSH_SCENARIO_STORE1_*, STORE2_*, STORE6_* and FS3_* names
    and inputs.Load decodes the file
  Then every derived name has exactly one entry and no entry is unneeded
  And every STORE1_*, STORE2_* and STORE6_* value is a command template whose first word is
    "dsh-scenario-driver"
  And the FS3_* values are not driver commands: FS3_EDITOR names the committed editor script
    beside the env file, FS3_LAYER is a layer template, FS3_ROUTE and FS3_MODEL are identifiers,
    and FS3_LOCK_TIMEOUT is a Go duration (shapes checked in E2E-G2-09c)
  And STORE-2's START template inserts llm.testkit-claude-code and leaves the claude program to the
    driver's exec.LookPath
  ```

- **Scenario Outline:** E2E-G2-02 The inputs grammar refuses ambiguous lines `@required @proof:in-process`

  Each fixture is a byte string written to `<tmp>/<fixture>.env`; `\n` in the `content`
  column is a literal LF between lines. The `reason` column is the exact text after
  `inputs: <tmp>/<fixture>.env:<line>: ` in the error, pinned by the test as the
  contract of `inputs.Load`.
  ```gherkin
  Given the file <tmp>/<fixture>.env with content <content>
  When inputs.Load decodes it
  Then it is refused with the error "inputs: <tmp>/<fixture>.env:<line>: <reason>"
  And no File value is returned

  Examples:
    | fixture   | content                                              | line | reason                                                     |
    | export    | export DSH_SCENARIO_X='v'                            | 1    | export prefix not allowed                                  |
    | spaced    | DSH_SCENARIO_X = 'v'                                 | 1    | space around '=' not allowed                               |
    | unquoted  | DSH_SCENARIO_X=v                                     | 1    | value must be single-quoted                                |
    | dquoted   | DSH_SCENARIO_X="v"                                   | 1    | value must be single-quoted                                |
    | trailing  | DSH_SCENARIO_X='v' # note                            | 1    | text after closing quote                                   |
    | prefix    | OTHER_PREFIX='v'                                     | 1    | name must start with DSH_SCENARIO_                         |
    | duplicate | # header\nDSH_SCENARIO_X='a'\n\nDSH_SCENARIO_X='b'   | 4    | duplicate name DSH_SCENARIO_X (first at line 2)            |
    | modelkey  | DSH_SCENARIO_X='$ANTHROPIC_API_KEY'                  | 1    | references model key name ANTHROPIC_API_KEY                |
  ```
  The duplicate fixture proves the line number counts comment and blank lines (line 4,
  first seen at line 2). The model-key fixture uses a name from the `modelKeyRefs` list
  in `tools/harness-gate/scenariorun.go`.

- **Scenario Outline:** E2E-G2-02b Well-formed lines decode to the exact quoted bytes `@required @proof:in-process`
  ```gherkin
  Given the file <tmp>/ok.env with content <content> and line ending <eol>
  When inputs.Load decodes it
  Then it returns exactly one entry named DSH_SCENARIO_X whose value is the bytes <value>

  Examples:
    | content                                          | eol  | value               |
    | DSH_SCENARIO_X='a b $HOME; && #'                 | LF   | a b $HOME; && #     |
    | DSH_SCENARIO_X='a b $HOME; && #'                 | CRLF | a b $HOME; && #     |
    | # comment\n\nDSH_SCENARIO_X='dsh-scenario-driver pid --home {home} --proc {proc}' | LF | dsh-scenario-driver pid --home {home} --proc {proc} |
  ```

- **Scenario:** E2E-G2-03 One encoding decodes identically under `inputs.Load` and the host's shell (INV-G9) `@required @proof:service:os-process`
  ```gherkin
  Given guarded-dh-s-16.env and the hostile-value fixture ($HOME, backquote, ";", "&&", "#", spaces)
  When TestInputsEncodingRoundTrips decodes them with inputs.Load
    and with the gate host's native decoder (the tools/harness-gate/lanes/inputs.ps1 loop under
    powershell.exe on Windows; "sh -c 'set -a; . FILE; env -0'" on Linux)
  Then both yield identical name/value bytes for every entry
  And win.ps1 still dot-sources inputs.ps1 with no behaviour change
  ```

- **Scenario:** E2E-G2-04 Cross-shell round-trip on hosts that have both shells `@informational @proof:service:os-process`
  ```gherkin
  Given the same files and a gate host that also has the other shell on PATH (pwsh on Linux, sh on Windows)
  When TestInputsEncodingRoundTrips runs the other decoder
  Then it yields the same bytes
  And when that shell is absent the test reports it skipped by name ("sh not on PATH" / "pwsh not on PATH")
  ```

- **Scenario:** E2E-G2-05 Driver session verbs work against a real `dsh --profile sdk` `@required @proof:service:sqlite`
  ```gherkin
  Given a testhook dsh and dsh-scenario-driver built by TestMain, a temp home <home> and an llm.replay script
  When the test starts "dsh-scenario-driver serve --home <home> --proc p1" asynchronously
    (exec.Cmd.Start, never Run: serve is a foreground process that exits only when its dsh child exits)
  And it waits, under a 30 s context deadline, until <home>.driver/p1.json exists and decodes
  Then the state file sits beside (not inside) the home with proc, driverPid, dshPid, addr, token,
    home and startedAt, and addr is a 127.0.0.1 address
  When it runs pid, create, resume, begin, prompt and close for p1 one after another, each as a
    short-lived child awaited with its own 30 s deadline
  Then each exits 0 and prints its documented line (pid=..., session=...)
  And a call with a wrong token is refused by the loopback API
  And serve is still running after close (it serves until its child exits)
  When the test's t.Cleanup runs kill for p1 and then waits on the serve process
  Then serve exits within 30 s and neither driverPid nor dshPid is alive afterwards
  ```
  The cleanup is registered before the first verb runs, so a failing assertion still
  kills the serve/dsh pair; a readiness timeout fails the test with the serve stderr
  attached instead of hanging.

- **Scenario:** E2E-G2-06 Store verbs operate on the home's SQLite store `@required @proof:service:sqlite`
  ```gherkin
  Given serve for p1 started and ready as in E2E-G2-05
  And a session S created through p1 and then closed, so no host holds S
  When fork, images, large and requests run against <home>
  Then fork prints "fork=<id>" and dsh.db holds the forked session
  And large writes 10,000 events with one spill reference
  When resume S runs through p1, so the host acquires S again
  And delete S runs
  Then delete exits 1 with session/owned and S's rows are still in dsh.db
  When close S runs through p1, releasing the host's hold on S
  And delete S runs again
  Then it exits 0 and S's rows are gone from dsh.db
  And the t.Cleanup of E2E-G2-05 kills and reaps p1
  ```

- **Scenario:** E2E-G2-07 STORE-6 seeding writes real store artefacts `@required @proof:service:sqlite`
  ```gherkin
  Given the driver's STORE-6 create on a temp home
  When it completes
  Then <home>/blobs/v1/names/ holds two image blobs and <home>/spill/ holds one file
  And dsh.db holds the matching image-part and spilled-tool-result events
  And images prints "image=<abs path>" for both blobs
  And no Stage 2.2 code is linked (the seeding uses storage/attachments and storage/spill/local directly)
  ```

- **Scenario:** E2E-G2-08 An interrupted chunked delete leaves a consistent store `@required @proof:service:sqlite`
  ```gherkin
  Given a session written by large
  When delete-begin prints "chunk=1" and kill terminates the worker (TerminateProcess on Windows, SIGKILL on POSIX)
  Then the worker pid is gone
  And dsh.db opens cleanly with no integrity error
  And a following delete removes the remaining rows and exits 0
  ```

- **Scenario:** E2E-G2-09 Templates run through the gate host's shell, keyless, with the driver first on PATH `@required @proof:service:os-process`

  STORE-2's production START template inserts the testhook `llm.testkit-claude-code` route
  with the `claude` path the driver resolves through `exec.LookPath`; architecture.md
  sec. 3.2.2 reserves the real signed-in client for the operators' guarded run. In this
  test that name resolves to a G2-owned stand-in, `claude-stub`, built by `TestMain` from
  `internal/testkit/scenariodriver/internal/claudestub` (`e2e` tag) into `<tmp>/stub/` as
  `claude` (`claude.exe` on Windows). The stub plays the committed one-turn fixture
  `internal/testkit/scenariodriver/testdata/claude-stub.jsonl` in the claude stream-json
  line format and opens no socket. It does not depend on G1's `claude-standin`.
  The STORE inputs are command templates over `{home}`, `{proc}`, `{session}`,
  `{workspace}` and `{prompt}` (readers: `store_two_process_scenario_test.go:124-129`,
  `store_crash_recovery_scenario_test.go:56-61`, `store_deletion_scenario_test.go:175-182`).
  Each template has one of three lifecycle kinds, and the test drives each kind
  differently. Only `short` commands are required to exit 0:

  | Kind | Inputs | How the test runs it | Pass condition |
  |---|---|---|---|
  | `start` (foreground until its child exits) | `STORE1_START`, `STORE2_START`, `STORE6_START` | `exec.Cmd.Start`; a `t.Cleanup` registered at once that runs the id's `KILL` template and then `Wait`s the process | readiness within 30 s: `{home}.driver/{proc}.json` exists, decodes, and its `dshPid` is alive. The process's own exit status is never asserted as success; it ends because `KILL` ended its child |
  | `long` (runs until killed) | `STORE6_DELETE_BEGIN` | `exec.Cmd.Start` with stdout piped; the test reads lines until `chunk=1` (30 s deadline), then runs `STORE6_KILL` and `Wait`s the worker | `chunk=1` seen; after `KILL` the worker has exited and `Wait` returns within 30 s. An exit by kill is the expected outcome, recorded as "terminated", not "passed" |
  | `short` | `STORE1_PID`, `_CREATE`, `_RESUME`, `_BEGIN`, `_KILL`; `STORE2_PROMPT`, `_REQUEST`, `_RESUME`, `_KILL`, `_DELETE`; `STORE6_CREATE`, `_FORK`, `_IMAGES`, `_LARGE`, `_DELETE`, `_KILL` | `exec.CommandContext` with a 30 s deadline, `Run`, one after another | exit 0 and the documented output line (`pid=`, `session=`, `fork=`, `image=`) |

  ```gherkin
  Given the STORE-1, STORE-2 and STORE-6 templates of guarded-dh-s-16.env with placeholders
    expanded to temp values ({home} a fresh temp home per id, {workspace} a temp workspace)
  And a child PATH of exactly <tmp>/bin (driver), <tmp>/stub (claude-stub as "claude") and the OS
    system directory (C:\Windows\System32 or /usr/bin:/bin), so no installed claude can be found
  And CLAUDE_STUB_LOG=<tmp>/stub.log, so the stub appends one line (argv and cwd) per invocation
  And HOME, CLAUDE_CONFIG_DIR and DSH_HOME pointed at empty temp dirs and every modelKeyRefs name unset
  And every template is run through "cmd /C" on a Windows gate host or "sh -c" on a Linux gate host

  When STORE-1 runs START (start), PID, CREATE, RESUME, BEGIN (short) and KILL (short)
  Then START was ready within 30 s, every short command exited 0, and after KILL the
    driverPid and dshPid of the state file are gone and START's process has been reaped

  When STORE-2 runs START (start), PROMPT and REQUEST (short), KILL (short), START again (start),
    RESUME (short), KILL (short) and DELETE (short, no host running)
  Then every short command exited 0
  And <tmp>/stub.log has at least one line whose argv[0] is <tmp>/stub/claude (or claude.exe)
  And PROMPT's output carries the reply text of claude-stub.jsonl
  And REQUEST prints at least one model request for the session

  When STORE-6 runs START (start), CREATE, FORK, IMAGES and LARGE (short), DELETE_BEGIN (long)
    until "chunk=1", KILL (short), then DELETE (short)
  Then every short command exited 0, IMAGES printed image=<abs path> lines, DELETE_BEGIN
    printed chunk=1 and was terminated by KILL, and DELETE removed the session's rows

  Then dsh-scenario-driver was always found without a path
  And after every t.Cleanup no driver, dsh, delete worker or stub pid started by the test is alive
  ```
  The proof that STORE-2 used the stub is the stub's own invocation log and its reply
  text, not a state-file field: the state file holds only `proc`, `driverPid`, `dshPid`,
  `addr`, `token`, `home` and `startedAt` (architecture.md sec. 4.3).

- **Scenario:** E2E-G2-09b The committed STORE-2 template names the production route, unchanged by the test `@required @proof:service:filesystem`
  ```gherkin
  Given the committed guarded-dh-s-16.env decoded by inputs.Load
  When the test reads DSH_SCENARIO_STORE2_START without expanding or running it
  Then it inserts llm.testkit-claude-code and leaves the claude program to the driver's exec.LookPath
    (no stub path, no absolute path and no tmp placeholder in the committed text)
  And the file holds no model-key name
  ```
  Running STORE-2 against the real signed-in `claude` is the operators' guarded run on the
  WSL runner, outside this story (pin 2); no scenario here installs, signs in to or calls a
  live model.

- **Scenario:** E2E-G2-09c The FS-3 inputs have the shapes their reader consumes, with a test-owned editor lifecycle `@required @proof:service:os-process`

  DH-E-FS-3's reader (`src/harness/internal/testkit/scenarios/fs_two_process_scenario_test.go:68-86`)
  launches its own two `dsh` processes through `startSDK`. It takes no START, PID or KILL
  template and does not use the driver. Its five inputs are: `FS3_EDITOR`, an executable
  run as `<editor> <file> <log> <stop>`; `FS3_LAYER`, a layer template over `{scenario}`,
  `{route}`, `{model}` and `{locks}`; `FS3_ROUTE` and `FS3_MODEL`, plain identifiers; and
  `FS3_LOCK_TIMEOUT`, a Go duration. This scenario checks each shape and runs the
  committed editor as the reader would. It does not run DH-E-FS-3.
  ```gherkin
  Given the FS3_* entries of guarded-dh-s-16.env decoded by inputs.Load
  Then FS3_LOCK_TIMEOUT parses with time.ParseDuration
  And FS3_ROUTE and FS3_MODEL are non-empty identifiers with no space or path separator
  When FS3_LAYER is expanded with scenario=<tmp>/s, route=<FS3_ROUTE>, model=<FS3_MODEL>, locks=<tmp>/locks
    and decoded by the boot/profile layer decoder
  Then it inserts exactly one llm.replay item with config scenario, route and model equal to the
    expanded values, and its configuration places file locks under <tmp>/locks
  Given FS3_EDITOR resolved beside the env file, a temp file <f> holding the FS-3 anchor line,
    a log path <log> and a stop path <stop> that does not exist yet
  When the test starts "<editor> <f> <log> <stop>" asynchronously through the gate host's shell
    and registers a t.Cleanup that creates <stop> and reaps the process
  And after at least five save lines appear in <log> (10 s deadline) it creates <stop>
  Then the editor exits 0 within 10 s
  And every <log> line matches "<RFC 3339 start> <RFC 3339 end> <64 hex sha256>"
  And <f> still holds exactly the anchor line (each save wrote back what it read)
  ```

- **Scenario:** E2E-G2-10 The guarded build step builds the driver beside `DSH_BIN` `@required @proof:in-process`
  ```gherkin
  Given guardedrun.go's build plan for a temp output dir
  When the plan is computed without executing the guarded batch
  Then it includes "go build -tags testhook,e2e -o <tmp>/bin/dsh-scenario-driver
    ./internal/testkit/scenariodriver/cmd/dsh-scenario-driver"
  And the scenario child's PATH starts with <tmp>/bin
  And the printed build summary carries the driver's SHA-256 beside DSH_BIN's
  ```

- **Scenario:** E2E-G2-11 The driver is absent from release builds (INV-G3) `@required @proof:service:go-toolchain`
  ```gherkin
  Given cmd/dsh
  When "go list -deps ./cmd/dsh" runs with no tags
  Then no internal/testkit/scenariodriver package is listed
  ```

#### Feature: G10 -- the s17 job is dispatch-only and its inputs are committed (Stage 3.2)

- **Scenario:** E2E-G10-01 The job equals the golden and is keyless and self-hosted `@required @proof:golden`
  ```gherkin
  Given .github/workflows/harness-scenarios.yml and the updated tools/harness-gate/testdata/s17_job.golden
  When TestS17JobIsKeylessAndSelfHosted runs
  Then the s17 job block equals the golden byte for byte
  And runs-on is [self-hosted, linux, dsh-e1, dsh-signed-in-claude, dsh-signed-in-copilot]
  And no model key name appears anywhere in the job
  And the golden's only new step is "Load the committed S17 inputs", directly after Entry
  ```

- **Scenario Outline:** E2E-G10-02 The job is dispatch-only `@required @proof:in-process`
  ```gherkin
  Given the parsed workflow
  When TestS17JobIsDispatchOnly evaluates the s17 job's if: for event <event> with stage <stage>
  Then the job <runs>

  Examples:
    | event             | stage     | runs        |
    | push              | -         | is skipped  |
    | pull_request      | -         | is skipped  |
    | schedule          | -         | is skipped  |
    | workflow_dispatch | DH-S-18   | is skipped  |
    | workflow_dispatch | DH-S-17   | can run     |
  ```
  And the workflow's `on:` still lists only `workflow_dispatch` and `schedule`.

- **Scenario:** E2E-G10-03 The workflows lint (Actions schema) `@required @proof:service:go-toolchain`
  ```gherkin
  Given every file under .github/workflows/ and .github/actionlint.yaml declaring the self-hosted labels
  When TestWorkflowsLint runs the pinned actionlint library
  Then it reports zero errors
  And a fixture workflow with an unknown runner label is reported as an error
  And a fixture workflow with a bad needs reference is reported as an error
  ```

- **Scenario:** E2E-G10-04 Embedded `run:` scripts parse `@required @proof:service:go-toolchain`
  ```gherkin
  Given every bash/sh run: script in .github/workflows/*.yml
  When TestWorkflowsLint's shell half parses each with the pinned mvdan.cc/sh/v3 syntax.Parser
  Then every script parses with zero errors
  And a fixture workflow whose run: holds an unterminated "if" fails naming the workflow, job and step
  ```

- **Scenario:** E2E-G10-05 Optional shell linters `@informational @proof:service:os-process`
  ```gherkin
  Given shellcheck and/or pwsh on the gate host's PATH
  When TestWorkflowsLint runs
  Then bash steps pass shellcheck and pwsh steps parse through the PowerShell parser
  And an absent tool is reported skipped by name
  ```

- **Scenario:** E2E-G10-06 Inputs load before the first reader and cover exactly what is read `@required @proof:service:filesystem`
  ```gherkin
  Given the s17 job and tools/harness-gate/inputs/s17.env
  When TestS17InputsLoadBeforeFirstReader runs
  Then the inputs step index is below both "Signed-in route preflight" steps and every step running
    go test or harness-gate scenarios
  And every name that TestSignedInRoutePreflight and the DH-S-17 tests need
    (guarded.Inputs over signedin_routes_test.go plus variants.InputsFor) is in s17.env
  And s17.env holds no extra name
  ```

- **Scenario:** E2E-G10-07 Input values match their readers `@required @proof:service:filesystem`
  ```gherkin
  Given s17.env and the committed files under tools/harness-gate/inputs/s17/
  When TestS17InputsValueShapes derives each input's reader kind from the scenario sources by go/ast
  Then every layer-text value (PREFLIGHT_LAYER, AGENT1..4_LAYER, LLM1_LAYER, ...) decodes to at least one
    layer item after placeholder substitution
  And DSH_SCENARIO_SDK1_LAYER names tools/harness-gate/inputs/s17/sdk1-layer.yml, which exists and decodes
  And text values are non-empty and not paths
  And a fixture giving a path to a layer-text reader fails
  And a name read by two reader kinds fails
  ```

- **Scenario:** E2E-G10-08 The GitHub env writer keeps runner overrides `@required @proof:service:filesystem`
  ```gherkin
  Given a decoded s17.env and DSH_SCENARIO_CLAUDE_CODE_MODEL already set in the environment
  When "harness-gate inputs --file tools/harness-gate/inputs/s17.env --github-env" writes to a temp GITHUB_ENV
  Then every other name appears as NAME<<DELIM with a random delimiter absent from its value
  And DSH_SCENARIO_CLAUDE_CODE_MODEL is not written
  And "kept from the runner: DSH_SCENARIO_CLAUDE_CODE_MODEL" is logged
  When the same command runs without --github-env
  Then it prints decoded names only, never values
  When --file names an unreadable or invalid file
  Then it exits 2
  ```

- **Scenario:** E2E-G10-09 Committed inputs hold no credential (INV-G7) `@required @proof:service:filesystem`
  ```gherkin
  Given every file under tools/harness-gate/inputs/ (including s17/ and guarded-dh-s-16.env)
  When modelKeyRefs scans them
  Then no model-key or credential name is found
  ```

- **Scenario:** E2E-SCOPE-3 Phase 3 touches no M2 record and dispatches nothing `@required @proof:in-process`
  ```gherkin
  Given the Stage 3.1 and Stage 3.2 commits
  When "git diff --name-only <base>..<stage head>" is listed
  Then no path starts with docs/stories/harness-DSH-M2/ and runbook-s17-wsl.md is unchanged
  And no test in the phase calls the GitHub API, "gh workflow run" or harness-gate guarded
  ```

---

# Phase 4: Independent product fixes

Stages 4.1 (G4, HOST-4 crash component; K10, K11), 4.2 (G5, EXEC owner and limits; K12),
4.3 (G8, Windows search speed-up; K17, K18) and 4.4 (G9, Windows swap refusal codes;
K19). All four are independent of every other gap and of each other. Answers used:
`host4-crash-boundary` A, `exec-owner-vocabulary` A, `exec-limits-source` A,
`fs1-swap-io-codes` A, and the brief's G8 answer "keep the 3 s budget".

### Setup
- **Type**: inline
- **Local**: `GOWORK=off go -C src/harness test -race -shuffle=on -count=1 ./internal/host/diag/... ./internal/boot/builtin/... ./internal/world/shellexec/... ./internal/world/fs/local/... ./internal/testkit/corpus/... ./internal/util/search/...`, and the budget alone with `GOWORK=off go -C src/harness test -run '^TestBudget' -count=1 ./internal/util/search` (uninstrumented, as the `budget` gate runs it). Run on a Windows workstation with the temp dir on NTFS to exercise the Windows halves.
- **CI runner**: GitHub-hosted `ubuntu-latest` and `windows-latest`, the `harness` job matrix of `.github/workflows/ci.yml`; the Windows job's temp dir is NTFS.
- **Secrets**: none.
- **Pre-test bootstrap**: none. The 22,247-file corpus is generated by the test from the committed `internal/testkit/corpus/testdata/deepseek-harness.shape.json`; no external repository is cloned.
- **Gate provisioning**: crash legs build a testhook `dsh` in `TestMain` and run it on temp homes; shell-exec tests use the existing fake process, and the real-process case starts a real child through `world/subprocess` on the gate host's own OS; search tests generate the corpus into `t.TempDir()`; swap tests use NTFS temp dirs and junctions on Windows and injected errors/identities on every OS. No connection env var exists, so nothing skips; the OS-specific halves are selected by build tags and assert that OS's expected result.

### Scenarios

#### Feature: G4 -- a test-only crash component drives the HOST-4 legs (Stage 4.1)

- **Scenario Outline:** E2E-G4-01 `diag.Go` turns a goroutine panic into a report and a stop `@required @proof:service:filesystem`
  ```gherkin
  Given diag.Go with a temp diag.Path and a fake fatal stop
  When the goroutine panics with <value>
  Then exactly one reports/report-*.txt is written holding the source name and the goroutine stack
  And stderr names that report's path
  And the fake stop is called exactly once

  Examples:
    | value                                          |
    | a string "boom"                                |
    | a runtime.Error from a nil-pointer dereference |
  ```

- **Scenario Outline:** E2E-G4-02 Each crash leg exits non-zero with an owner-only report `@required @proof:service:os-process`
  ```gherkin
  Given a testhook dsh built by TestMain and a temp home
  When it runs with layer "- insert: [{id: crash, name: diag.crashtest, config: {failure: <failure>}}]"
  Then it exits non-zero
  And exactly one new report file exists under <home>/reports/
  And the report is owner-only (owner-only ACL on Windows, mode 0600 on Linux)
  And stderr prints that report's path

  Examples:
    | failure |
    | load    |
    | panic   |
    | fault   |
  ```

- **Scenario:** E2E-G4-03 Twelve load failures keep ten reports `@required @proof:service:os-process`
  ```gherkin
  Given one temp home
  When the testhook dsh runs with failure "load" twelve times in sequence
  Then <home>/reports/ holds exactly diag.MaxReports (10) report files
  And the two oldest reports are gone
  ```

- **Scenario:** E2E-G4-04 Unknown failure value is refused at decode `@required @proof:in-process`
  ```gherkin
  Given crashtest.Config with failure "explode"
  When the item decodes it
  Then decoding fails with a config error naming load, panic and fault
  ```

- **Scenario:** E2E-G4-05 The crash component is absent from release builds (INV-G3) `@required @proof:golden`
  ```gherkin
  Given cmd/dsh with no tags
  When "go list -deps ./cmd/dsh" runs and catalog.golden is compared
  Then internal/host/diag/crashtest is not a dependency
  And catalog.golden has no diag.crashtest row and is otherwise unchanged by this stage
  ```

#### Feature: G5 -- the bash and pwsh results carry owner and limits (Stage 4.2)

- **Scenario:** E2E-G5-01 Configured resources reach the spawn spec `@required @proof:in-process`
  ```gherkin
  Given a bash.Config with resources {memoryBytes: 268435456, processes: 64} and the fake process
  When the executor starts a command
  Then the subprocess.Spec the fake receives has Limits{MemoryBytes: 268435456, Processes: 64}
  Given a config with no resources
  Then the Spec's Limits is the zero value, exactly as before the change
  And the same holds for pwsh.Config
  ```

- **Scenario:** E2E-G5-02 Negative resources are refused `@required @proof:in-process`
  ```gherkin
  Given resources {memoryBytes: -1} or {processes: -1}
  When shellexec.Limits.Validate runs
  Then it fails with shellexec/bad-limits
  ```

- **Scenario Outline:** E2E-G5-03 The result reports owner and limits per rung `@required @proof:in-process`
  ```gherkin
  Given the fake process reporting owner kind <internal> and limit state <state>
  When the bash and the pwsh tool build their result
  Then JSON owner.kind is "<kind>" with exact and fallback set from the process
  And JSON limits.state is "<state>" with the requested memoryBytes and processes
  And the model text has "owner: <kind>" and "limits: <state>" lines directly after "confinement:"
  And every pre-existing result field is unchanged

  Examples:
    | internal     | kind          | state       |
    | JobObject    | job-object    | enforced    |
    | ControlGroup | cgroup        | partial     |
    | ProcessGroup | process-group | unavailable |
    | JobObject    | job-object    | none        |
  ```

- **Scenario:** E2E-G5-04 Real owner rung on the gate host's OS `@required @proof:service:os-process`
  ```gherkin
  Given a real bash or pwsh command started through world/subprocess with resources set
  When it finishes
  Then on a Windows gate host the result reports owner.kind "job-object" and limits.state "enforced"
  And on a Linux gate host it reports "cgroup" with a delegated control group,
    otherwise "process-group" with "unavailable" (asserted, not skipped)
  ```

#### Feature: G8 -- search.DirSource meets 3 s on NTFS without changing results (Stage 4.3)

- **Scenario:** E2E-G8-01 The corpus generator is deterministic `@required @proof:golden`
  ```gherkin
  Given the committed deepseek-harness.shape.json and its seed
  When the generator writes the tree twice into two temp dirs
  Then both trees have exactly 22,247 files and the committed tree hash
  And "go run ./internal/testkit/corpus/cmd/gentree -shape <F> -out <dir>" exits 0 and produces the same hash
  And gentree with a missing -shape exits 2
  ```

- **Scenario Outline:** E2E-G8-02 First 250 matches within the 3 s budget on NTFS `@required @proof:service:filesystem`
  ```gherkin
  Given the generated 22,247-file tree in an NTFS t.TempDir() on a Windows gate host
  When TestBudgetDirSourceFirstMatches runs under the budget gate, uninstrumented
  Then the p95 over corpus.MinSamples (20) of the time to the 250th match of <pattern> is at most 3 s
  And the budget constant in the test is 3 s (unchanged)

  Examples:
    | pattern            |
    | TODO               |
    | return nil         |
    | license            |
    | (foo\|bar\|baz)\w*\( |
  ```

- **Scenario:** E2E-G8-03 Results identical to the reference path (INV-G5) `@required @proof:golden`
  ```gherkin
  Given the generated tree and every existing search contract case
  When the changed source and walker and the reference (os.Root source, readAhead = 0) both search
    each probe pattern at limits 1, 250 and unlimited
  Then files, lines and order are equal
  And they match the committed per-pattern reference output hashes
  ```

- **Scenario:** E2E-G8-04 Read-ahead keeps walk order and stops on cancel `@required @proof:in-process`
  ```gherkin
  Given a fake in-memory DirSource whose listings complete out of order
  When the walker runs with readAhead = 8 and is cancelled mid-walk
  Then files are handed on in sorted walk order
  And no listing is consumed after cancel
  And every fake handle is released
  ```

- **Scenario:** E2E-G8-05 Handle cache stays bounded and safe on reparse points `@required @proof:in-process`
  ```gherkin
  Given the Windows source's LRU handle cache with a fake opener and a size limit N
  When more than N distinct parent directories are opened
  Then at most N handles are open at any time and evicted handles are closed
  And a final component that is a reparse point falls back to os.Root's own Open
  ```

- **Scenario:** E2E-G8-06 Budget holds under the soft Go memory limit `@required @proof:service:filesystem`

  `corpus.MemoryLimit` (4 GiB, `internal/testkit/corpus/budget.go`) is a **soft** Go
  runtime limit applied with `debug.SetMemoryLimit` (GOMEMLIMIT semantics: the collector
  works harder near it, the process is not capped). The scenario asserts that contract
  and the unchanged latency budget, not hard memory isolation.
  ```gherkin
  Given the budget test calls corpus.Budget, which runs each probe pattern again as the
    "<name>/gomemlimit-4GiB" sub-run
  When that sub-run executes on the generated 22,247-file tree
  Then debug.SetMemoryLimit reports corpus.MemoryLimit (4 << 30) during the sub-run
  And the previous limit is restored after it
  And the sub-run's p95 time to the 250th match is at most 3 s for each probe pattern
  And the sub-run reports its p50, p95 and largest heap-after-operation metrics
  ```
  No assertion claims the process stays below 4 GiB of resident memory; the handle-cache
  and read-ahead bounds of R-6 are proven by E2E-G8-04 and E2E-G8-05.

- **Scenario:** E2E-G8-07 Linux does not regress `@informational @proof:service:filesystem`
  ```gherkin
  Given the committed testdata/budget-linux-baseline.txt
  When the budget test runs on a Linux gate host
  Then its ns/op is not worse than the baseline beyond the test's stated tolerance
  And on a Windows gate host the comparison is reported not applicable (non-blocking for this stage)
  ```

- **Scenario:** E2E-G8-08 The profile before the change is committed `@required @proof:golden`
  ```gherkin
  Given internal/util/search/testdata/profile-before.txt
  When the stage is reviewed
  Then the file exists, lists the top-20 functions of the pre-change run, and open/list calls dominate
  And if they had not dominated, the stage would have stopped with an operator question (TS-R-6)
  ```

#### Feature: G9 -- Windows swap refusals map into the FS-1 allowed set (Stage 4.4)

- **Scenario Outline:** E2E-G9-01 Swapped paths map into the allowed set `@required @proof:in-process`
  ```gherkin
  Given classifyWith with an injected errno 32 (sharing violation) and a re-resolution where <state>
  When it classifies the error
  Then the code is <code>

  Examples:
    | state                                   | code              |
    | the path now escapes the write root     | fs/sandbox-denied |
    | a path component is missing             | fs/not-found      |
    | the parent is not a directory           | fs/not-directory  |
    | the target file ID changed              | fs/not-found      |
  ```

- **Scenario:** E2E-G9-02 Stable or unrecorded paths keep their code (INV-G6) `@required @proof:in-process`
  ```gherkin
  Given an injected errno 32 with unchanged canonical path, parent ID and target ID
  And separately an injected errno 5 on a side without the reparse flag
  And separately an attempt with no recorded side
  When classifyWith runs on each
  Then each returns exactly mapErr's result (fs/io or fs/permission-denied)
  ```

- **Scenario:** E2E-G9-03 Errno 5 is transient only with a recorded reparse side `@required @proof:in-process`
  ```gherkin
  Given an injected errno 5 on a side recorded with reparse = true whose target ID changed
  When classifyWith runs
  Then the code is fs/not-found
  ```

- **Scenario:** E2E-G9-04 The exhausted change budget is classified `@required @proof:in-process`
  ```gherkin
  Given an attempt that returns changed{Errno(32)} 64 times
  When TestMutateClassifiesExhaustedChanges lets mutate end
  Then with a swapped identity the error is fs/not-found
  And with a stable identity it is mapErr's result, never a bare fs/io from the old path
  And the relinked branch, retry budget and rooted() are unchanged
  ```

- **Scenario:** E2E-G9-05 Real identity capture on NTFS `@required @proof:service:filesystem`
  ```gherkin
  Given an NTFS temp dir on a Windows gate host
  When identIn captures an unchanged path, a path after a junction swap, and a missing target
  Then the first two captures of the unchanged path have equal parent and target IDs
  And the swapped path has a different ID
  And the missing target reports exists = false
  And for nested sub/deeper/file an unswapped path keeps the original code
    (TestClassifyNestedStablePathKeepsCode) while a junction swap of sub gives fs/not-found
  ```

- **Scenario:** E2E-G9-06 Overlapping-root move stays stable `@required @proof:service:filesystem`
  ```gherkin
  Given write roots W and W/sub on NTFS and a move of W/sub/file to W/other with an injected sharing violation
  When TestClassifyMoveOverlappingRootsStable runs with real capture and no swap
  Then the result is fs/io (mapErr's code)
  When W/sub is replaced by a junction after capture
  Then the result is fs/not-found, or fs/sandbox-denied when the junction leaves every root
  ```

- **Scenario:** E2E-G9-07 The real link-swap loop yields only allowed codes `@required @proof:service:filesystem`
  ```gherkin
  Given the existing fs/local swap stress test on an NTFS temp dir
  When writes race a junction swap for the configured iterations
  Then every refusal code is one of fs/sandbox-denied, fs/not-found, fs/not-directory
  And none is fs/io or fs/permission-denied
  ```

- **Scenario:** E2E-G9-08 Non-Windows behaviour unchanged `@required @proof:in-process`
  ```gherkin
  Given the non-Windows build (ident_other.go, swap_other.go)
  When the existing fs/local tests run and isSwapTransient is called with any error
  Then all existing tests pass and isSwapTransient returns false
  And mapErr's signature and body are unchanged
  ```

- **Scenario:** E2E-SCOPE-4 Phase 4 touches no M2 record `@required @proof:in-process`
  ```gherkin
  Given the Stage 4.1, 4.2, 4.3 and 4.4 commits
  When "git diff --name-only <base>..<stage head>" is listed for each
  Then no path starts with docs/stories/harness-DSH-M2/
  And area docs (host-telemetry.md, execution.md, filesystem.md) change only in implementation notes
  And no DH-E-* scenario text, FS-1 allowed set or RIPGREP-1 budget is edited
  ```

---

## Traceability

| Gap | Stage | Scenarios | Unblocks later operator run (not run here) |
|---|---|---|---|
| G1 | 1.1 | E2E-G1-01..07 | DH-S-16 checks 16.3, 16.4; S17 `claude-code` legs |
| G3 | 1.2 | E2E-G3-01..12 | DH-E-TOOLCHAIN-1 record/replay; DH-E-TOOLCHAIN-2 replay clause |
| G6 | 2.1 | E2E-G6-01..08 | DH-E-CONTEXT-2 |
| G7 | 2.2 | E2E-G7-01..10, E2E-G7-07b | DH-E-STORAGE-6 |
| G2 | 3.1 | E2E-G2-01..11, E2E-G2-02b, E2E-G2-09b, E2E-G2-09c | DH-E-STORE-1, STORE-2 (WSL), STORE-6, DH-E-FS-3 (guarded) |
| G10 | 3.2 | E2E-G10-01..09 | S17 job dispatch |
| G4 | 4.1 | E2E-G4-01..05 | DH-E-HOST-4 load, panic, fault, twelve-failure legs |
| G5 | 4.2 | E2E-G5-01..04 | DH-E-EXEC-1, DH-E-EXEC-10 (owner, limits) |
| G8 | 4.3 | E2E-G8-01..08 | DH-E-RIPGREP-1 (Windows) |
| G9 | 4.4 | E2E-G9-01..08 | DH-E-FS-1 (Windows) |
| all | -- | E2E-SCOPE-1..4 | INV-G8 / HC-1 |
