# harness:DSH-M2-GAPS -- Architecture: code gaps for the guarded and acceptance runs

| Field | Value |
|---|---|
| Story | `harness:DSH-M2-GAPS` (13 points), code part C3 of the owner-reviewed M2 closure plan |
| Parent milestone | `harness:DSH-M2` (impl.md stages DH-S-12 to DH-S-18), not closed |
| Trigger | `harness-gate entry --story harness:DSH-M3` exits 1 on `main` (`bce3801d`, 2026-11-29) |
| Product module | `src/harness` (Go 1.27.4, `GOWORK=off` for release and rehearsal builds, DH-ADR-26) |
| Gate module | `tools/harness-gate` |
| Sibling documents | [tech-spec.md](tech-spec.md), [implementation-plan.md](implementation-plan.md), [e2e-scenarios.md](e2e-scenarios.md) (written in parallel; none existed when this iteration started) |
| Sources read | `docs/stories/harness-DSH-M2/{architecture,tech-spec}.md`, `evidence/DH-S-12.md`, `DH-S-16.md`, `DH-S-17.md`, `DH-S-18.md`, `docs/harness/areas/{llm,execution,util-test-support,bundle-preset}.md` and the code paths cited in each section |

---

## 0. Situation report

M2 cannot close for three kinds of reason: M1 is open (owner action), real-system runs are
owed (operator and lab action), and ten pieces of code the M2 records name do not exist.
This story builds only the third kind. Each of the ten gaps (G1 to G10 below) is one
implementation stage; each stage delivers code, tests that run in this worktree, and the
docs for that code, and is accepted on its own tests plus the existing `harness-gate`
gates (gofmt, vet with the project analyzers, race/shuffle test, coverage, trace,
scenario-index, policy-text, budget, cross-compile; `tools/harness-gate/main.go:8-15`).

Binding rules every section of this document obeys (operator pins and story scope):

- **M2-DEC-1 holds.** No stage runs an M2 scenario as evidence, edits any
  `docs/stories/harness-DSH-M2/evidence/DH-S-1..DH-S-18.md` record (status line, rows,
  manual checks, owner defaults), edits either `closure.md`, or changes built-through or
  impl.md ticks. The record lines this document cites are read, never written.
- **Lanes are not run by stages.** Lane evidence (`win.ps1`, `wsl.sh`), the guarded batch,
  S17 and S18 runs happen later, by operators, outside the iteration (pin 1, pin 2). No
  acceptance criterion here invokes a lane, a signed-in client, a lab VM or a two-account
  machine.
- **One gap per stage, no batching.** Where two gaps touch the same seam the ownership is
  assigned to exactly one gap and the other states the dependency (sec. 3.3).
- **Unrecorded product decisions are questions, not guesses.** Each is listed in sec. 8.2
  with a default that the stage must not build past until answered.

---

## 1. Scope

### 1.1 The ten gaps

| Gap | Record line (read only) | What is missing today | Stage delivers | Done when |
|---|---|---|---|---|
| G1 Claude Code route in release builds | DH-S-16.md:95-99 (`dh-s-16-claude-route`: "Pause until a stage adds the Claude Code route to the release build") | `llm/provider/claudecode` is wired only by `llm.testkit-claude-code` in `internal/boot/builtin/testhook.go` (`//go:build testhook`); `builtin.LLM()` holds only `llm.runtime` | A release catalogue item `llm.claude-code` that a profile layer inserts and a session selects | A build with no tags lists `llm.claude-code` in `dsh catalog` and a layer-inserted route answers a turn (against the stand-in client) |
| G2 STORE scenario driver | DH-S-16.md:72 (`store-command-templates`: "Add a follow-up workstream for a scenario driver") | No driver under any name (sec. 2.2); `harness-gate guarded` refuses while any `DSH_SCENARIO_STORE*`/`FS3_*` input is unset | `dsh-scenario-driver` (test-only program) and a committed guarded inputs file whose templates call it | Each of DH-E-STORE-1, STORE-2 (WSL only), STORE-6, DH-E-FS-3 has a real command for every input, proven by tests that do not need M1 |
| G3 TOOLCHAIN record and replay | DH-S-17.md:91; DH-S-18.md:134 | No record command; no `--replay` flag on `dsh headless`; no committed `testdata/rehearsal-replay`; `rehearse.ReplayCheck` nil; `llm.replay` not in the release catalogue | `llm.replay` release item, `dsh headless --replay <dir>`, a record/replay front for `test/replay`, two committed scenario directories, the rehearsal's `ReplayCheck` | TOOLCHAIN-1 record and replay clauses and TOOLCHAIN-2's replay clause each have a runnable path, with tests |
| G4 HOST-4 crash component | DH-S-18.md:172 (`s18-host4-crash-component`) | No component can fail at load, panic in a goroutine or fault; goroutine panics never reach `diag.Fatal` | `diag.crashtest` behind the `testhook` build tag, plus the `diag.Go` recovery helper it uses | The component exists only in tagged builds and the load, panic, fault and twelve-failure legs drive it, with tests |
| G5 EXEC owner and limits | DH-S-18.md:214 (`s18-exec-product-gaps`) | `shellexec/tools.Result` has no owner or limits field; `Executor.Start` builds `subprocess.Spec` without `Limits` | `owner` and `limits` objects in the bash/pwsh result; `limits` in `bash.Config` reaching `Spec.Limits` | The result reports both, covered by tests per owner rung |
| G6 CONTEXT-2 wiring | DH-S-18.md:352-354 | `context/instructions` has no non-test importer and no catalogue item; no release route can serve an HTTP endpoint (the scenario's `startScriptedModel`), though `llm/provider/deepseek` can; `session.workdir` and its C-3 peers wait on `session.views` | `context.instructions` item, standard-preset child, catalogue golden update, the `session.views` item that lets the C-3 members mount (settled `context2-workdir-scope` A); keyless proof through G3's `llm.replay` `requests` dir (G6 depends on G3); the `llm.deepseek` endpoint route item (K22) only if `context2-route-item` is answered A | A release `dsh` loads `AGENTS.md` files into the model request, with tests |
| G7 STORAGE-6 seed and cache | DH-S-18.md:355-357, questions :379-381 | No dsh path writes an attachment or a spill file; no `cache/` in `home.Layout`; `home.Check` refuses the whole home on a group-writable `spill/` | Private `cache/` and `cache/request-images/`; spill refusal scoped to the spill store and its users (`home.Check` changes); release items `storage.attachments`, `storage.spill`, `storage.spill.policy` (optional rows) and `fs.tools` (moved from testhook; covered as the standard preset's declared child); a committed `dsh headless --replay` seed scenario (G7 depends on G3 and G6). All four decisions settled; only the image input form waits on `storage6-image-input` | STORAGE-6 has a seed path and a `cache/` layout matching areas/storage.md, with tests |
| G8 RIPGREP-1 Windows speed-up | DH-S-18.md:312 (`ripgrep1-windows-budget`: 3 s budget stays) | `Grep` already scans in parallel with ordered results (`grep.go:85-177`), but its walker lists directories one at a time and `DirSource` resolves every path component through `os.Root` for each listing and each open; Windows NTFS takes 5-19 s to the first 250 matches | A Windows directory-handle `DirSource`, a directory read-ahead in the existing walker (no new scheduler), and a reproducible corpus benchmark | `TestBudgetDirSourceFirstMatches` meets 3 s on NTFS on a generated 22,247-file corpus, results equal the current code path, Linux does not regress |
| G9 FS-1 refusal codes | DH-S-18.md:284-285; DH-S-12.md:216-217 (`fs1-swap-io-codes`, answered A this story) | Windows returns `fs/io` (2-5 per 1,000) and once `fs/permission-denied` during a link swap | A Windows re-resolve classifier in `world/fs/local` with per-attempt identity capture (settled `fs1-swap-io-codes` A) | Windows swap refusals map into `fs/sandbox-denied`, `fs/not-found`, `fs/not-directory`, with tests |
| G10 s17 job and committed inputs | DH-S-17.md:187, :109, :140 | `harness-scenarios.yml` has no `s17` job although `tools/harness-gate/testdata/s17_job.golden` and `TestS17JobIsKeylessAndSelfHosted` exist; no `DSH_SCENARIO_*` S17 input is committed | The `s17` job (dispatch only, self-hosted signed-in WSL runner), `tools/harness-gate/inputs/s17.env`, and a job step that loads it into `$GITHUB_ENV` before the first preflight | The workflow lint (actionlint library plus embedded-shell parse) passes, the job is dispatch-only, the inputs file is committed and every input the job's tests `need` is read from it |

### 1.2 Out of scope

Closing M1 or any M2 stage; owner confirmations (I2 Q4, I2 Q5, U-K2-5); manual checks;
DH-S-15 step SHAs; lab provisioning (`dsh-m2-s18` environment, VMs, two-account machines,
SMB share); the inherited lane test failures of DH-S-14; any M3 work; the `survivors`
field of DH-E-EXEC-10 (G5 covers owner and limits only, as the story states); the
Copilot route in release builds (S17's `copilot-cli` legs stay recorded either way,
M2-DEC-4; see risk R-5); any edit to the area documents' scenario text.

---

## 2. Starting point in the repository

### 2.1 Facts each gap builds on

| Gap | Fact (file:line) | Consequence for the design |
|---|---|---|
| G1 | `testhook.go:74-81`: "No release build mounts the route yet, and no configuration layer can let a helper run unconfined, so the item plans the client's launch with a resolver of its own that lets only `claudecode.RouteID` run unconfined." | The testhook-only wiring is **not a deliberate product decision**: the comment says "yet", areas/llm.md DH-D-LLM-12 is P0 and says the route is "registered by a configuration layer", and `policy.Config.UnconfinedHelpers` (`world/sandbox/policy/policy.go:71-74`) is designed for exactly this: "each helper kind a compiled-in component allows to run unconfined ... Compiled in, so no configuration layer can set it." A compiled-in release item may carry the exemption. No question is raised; the tradeoff is recorded as risk R-1. |
| G1 | `claudecode.Config` (`llm/provider/claudecode/claudecode.go`): `Program` ("empty looks up `claude` on the child's PATH"), `Models`, `Env`, `Host`, `Secrets subprocess.SecretNames`, `TempDir`, `Listing`, `KeySources`, `MaxConcurrent`, `Sandbox`; `Route(cfg) (llm.Route, error)` | The release item is a thin configuration-to-`Config` mapping; no provider change |
| G1, G3, G6 | `internal/boot/catalog/testdata/catalog.golden` (40 item rows) locked by `TestCatalogListsComponentsByName` (DH-T-BOOT-3, `catalog_test.go:26-38`); `optional.yml` coverage check (`profile.Coverage`) fails when a catalogue item is neither mounted nor listed | Every new release item changes the golden and needs either a layer entry or an `optional.yml` row in the same change |
| G2 | `guardedrun.go:276-279`: the guarded run builds `dsh` with `-tags testhook` "because `llm.replay` ... is registered only in that build"; inputs are derived from test source by `guarded.Inputs` and supplied by the lane's `--inputs FILE` (`wsl.sh:26-33`) | The driver may rely on the testhook build; the committed guarded inputs file is the lane's `--inputs FILE` |
| G2 | SDK protocol (`src/sdk/protocol/methods.go:54-63`) has `session/create`, `resume`, `list`, `prompt`, `query`, `wait`, `cancel`, `close`, `history`, `model/set`, **no fork, delete or attachment upload**; `host/conversation.Commands.Fork` exists host-side; `session/store/sqlite.Store.Delete` and `WithDeleteChunk` exist; the crash hook `E2ESetAfterDeleteChunk` is behind `//go:build e2e` | Fork, delete, large-session and image listing are done by the driver on the home's store (question `store-driver-channel`) |
| G3 | `test/replay/doc.go`: scenario directory = `scenario.json`, `session.jsonl`, `workspace/`, `workspace.expected/`, `log.expected.jsonl`, `requests.expected/NNN.json`; `DSH_REPLAY_REFRESH=1` rewrites oracles from a replay; areas/util-test-support.md names modes `replay`, `record`, `refresh` | Only `record` is unbuilt; the layout is reused for both committed directories |
| G3 | `toolchain_rehearsal_scenario_test.go:29`: `replayScenario = "src/harness/internal/testkit/scenarios/testdata/rehearsal-replay"`, run as `dsh headless --replay <dir>` on a **rehearsed (untagged) binary**; `tools/harness-gate/rehearse.go:51-57` `ReplayCheck` nil prints `OPEN, not built` | `llm.replay` must be in the release catalogue, or no rehearsed binary can replay |
| G4 | `host/diag/diag.go`: `diag.Key`, `(*Path).Fatal(source, err) (report string, first bool)` writes `reports/report-*.txt`, names it on stderr, does not exit; `MaxReports = 10`; runtime crash output goes to `<home>/run/crash.txt` (`ring.go:61-75`); only `boot.go:188` recovers | A goroutine helper must recover into `Fatal` and then drive the existing fatal stop |
| G5 | `subprocess.Process.Owner() Owner{Kind, Exact, Fallback}` and `Process.Limits() LimitsReport{State, Detail}` (`subprocess.go:467,602-609`, `limits.go:38-53`); kinds `job-object`, `control-group`, `process-group`; states `none`, `enforced`, `partial`, `unavailable` | The data exists on the process; it is just not copied into the result |
| G6 | `context/instructions`: `Start(owner *cordis.Context, ServiceOptions) (*Service, error)` registers a `context/request` contributor and the `instructions.visible` fold (`service.go:60-105`); `session/views.Key = cordis.NewServiceKey[*Registry]("session.views")` (`views.go:346`) has no catalogue item | Two items: `context.instructions` and `session.views` (question `context2-workdir-scope`) |
| G7 | `home.Layout.Dirs()` returns home, `run`, `spill`, `blobs`, `config`, `reports`, `secrets` (`home.go:76-78`); `Check` runs `checkPrivate` on every layout directory (`private_unix.go`); `attachments.New(blobs, cfg)`, `spill/local.New(home.Layout)` | `cache/` is one more layout entry; the spill refusal is a `Check` scoping question |
| G8 | `Grep` (`util/search/grep.go:85-177`) already runs `GOMAXPROCS` workers, an `ordered` channel of depth `2*workers` released in walk order, the match cut and context cancellation; the walker (`walk.go:93-146`) runs on one producer goroutine, sorts entries, applies ignore rules; `search.DirSource` wraps `*os.Root`, and both `ReadDir` (`root.Open` then `ReadDir(-1)`) and `Open` resolve the full name from the root (`source.go:20-45`); no `_windows.go`; `testkit/corpus` has `Timer`, `MinSamples = 20` and p95 budgets; the `budget` gate runs `^TestBudget` alone, uninstrumented (`gates.go:29-33, 718-725`) | The speed-up goes into the source and the walker's directory reads, not the scan scheduler; the proof is a `TestBudget*` that the `budget` gate runs |
| G9 | `world/fs/local/local.go:239-263` `mapErr`: escape -> `fs/sandbox-denied`, `ErrNotExist` -> `fs/not-found`, `ErrPermission` -> `fs/permission-denied`, `ENOTDIR` -> `fs/not-directory`, otherwise `fs/io`; `mutate.go:53-57` already names Windows errno 32 and 5 | Windows swap errors fall through to `fs/io` or hit `ErrPermission` |
| G10 | `tools/harness-gate/testdata/s17_job.golden` is committed and `TestS17JobIsKeylessAndSelfHosted` (`scenarios_test.go:422-462`) checks `if: github.event_name == 'workflow_dispatch' && inputs.stage == 'DH-S-17'`, `runs-on: [self-hosted, linux, ...]`, entry then route preflight first, `harness-gate scenarios` last; the preflight steps run `TestSignedInRoutePreflight`, which needs `DSH_SCENARIO_PREFLIGHT_*` and model inputs; the workflow has `preflight`, `scenarios`, `s18-rehearsal`, `s18` | The job is authored to an existing golden; the golden gains one inputs-loading step after `Entry` |

### 2.2 G2: does a STORE driver exist under another name?

Searched `src/`, `tools/` and `test/` for any program or package that creates, resumes,
forks or deletes a session or attaches an image outside a model turn: the candidates are
`src/sdk/sdk` (no fork, delete or attachment methods), `host/conversation.Commands`
(host-internal, reachable only from the web routes and the SDK carrier, no delete),
`testkit/launcher` and `testkit/scenario` (start processes, expand templates, no
session verbs), and `harness-gate guarded` (an input-checking runner, no driver). **No
driver exists**, so G2 builds one (sec. 3.2.2).

---

## 3. Components

### 3.1 Component table

New components are marked **new**; changed ones **chg**. "Boundary" is the build in which
the code is compiled: `release` (no tags; every shipped and rehearsed binary), `testhook`
(the guarded build, `guardedrun.go:279`), `scenario` (the scenario test build), `e2e`,
`replay`, or `tool` (the `tools/harness-gate` module).

| Id | Component | Package or file | Kind | Boundary | Responsibility | Gap |
|---|---|---|---|---|---|---|
| K1 | Claude Code route item `llm.claude-code` | `internal/boot/builtin/routes.go` (in `builtin.LLM()`) | new | release | Map a layer's config onto `claudecode.Config`; compile in the one unconfined-helper exemption for `claudecode.RouteID`; register the route on `llm.RuntimeKey` as an effect | G1 |
| K2 | Catalogue golden and optional rows | `internal/boot/catalog/testdata/catalog.golden`, `internal/boot/profile/bundles/optional.yml` | chg | release | List every new release item; record that no shipped profile mounts K1, K5, K22 (INV-G1) | G1, G3, G6 |
| K3 | Scenario driver | `internal/testkit/scenariodriver` (library) and `internal/testkit/scenariodriver/cmd/dsh-scenario-driver` (main) | new | `testhook,e2e` program | One long-lived `serve` per `{proc}` owning a `dsh --profile sdk` child over stdio; short-lived verbs that talk to it over loopback; store-level verbs (fork, images, large, delete, delete-begin, requests) on the home's SQLite store; STORE-6 seeding through `storage/attachments` and `storage/spill/local` in its own process | G2 |
| K4 | Inputs package, guarded inputs file and driver build | `tools/harness-gate/inputs/inputs.go` (`inputs.Load`), `tools/harness-gate/inputs/guarded-dh-s-16.env`; `tools/harness-gate/guardedrun.go` (build step) | new, chg | tool | The one inputs encoding (sec. 4.4) and its decoder; the `DSH_SCENARIO_STORE1_*`, `STORE2_*`, `STORE6_*`, `FS3_*` templates, each a `dsh-scenario-driver` command line; the guarded build step builds K3 beside `DSH_BIN` and puts its directory first on `PATH` | G2 |
| K5 | Replay route item `llm.replay` in release, and `replay.Scenario` | `internal/boot/builtin/builtin.go` `LLM()` (moved from `testhook.go`); `internal/llm/replay/scenario.go` (manifest type moved from `testkit/fixture`) | chg | release | Make `llm/replay` insertable by a layer in every binary, mounted by no shipped profile; give release code a `scenario.json` reader | G3 (owner, settled `replay-item-owner` A); G6 and G7 depend on it |
| K6 | `dsh headless --replay <dir>` | `internal/cli/headless/args.go`, `run.go` | chg | release | Read `scenario.json` through `replay.ReadScenario`, insert an in-memory layer `{id: replay, name: llm.replay, config: {scenario, route, model}}`, seed the workspace copy, send the manifest's `input`; refuse a bad directory with `cli/usage` (64) | G3 |
| K7 | Replay front `dsh-replay` | `test/replay/cmd/dsh-replay` (main, `replay` tag) and `test/replay` runner | new, chg | `replay` program | `record` (live route, writes `session.jsonl` into the copy, renames after comparison), `replay` (keyless), `refresh`; prints the run report, one `<name> executed` or `<name> skipped` line per scenario | G3 |
| K8 | Committed replay directories | `src/harness/internal/testkit/scenarios/testdata/rehearsal-replay/`, `src/harness/test/replay/testdata/toolchain-1/` | new | data | The keyless rehearsal fixture (full oracle set) and the TOOLCHAIN-1 seed (manifest and workspace only) | G3 |
| K9 | Rehearsal replay seam | `tools/harness-gate/rehearse.go` (`ReplayCheck`, signature unchanged), `tools/harness-gate/replaycheck.go` (`replayCheckAt`) | chg, new | tool | Set in `runRehearse`; run the one host-matching rehearsed binary (the existing `(*Config).replay` selection) as `headless --replay <rehearsal-replay>` under a signed-out, keyless environment | G3 |
| K10 | Goroutine recovery helper `diag.Go` | `internal/host/diag/recover.go` | new | release | Start a goroutine whose panic, including a `runtime.Error` from a fault, is recovered into `(*Path).Fatal` and then the launch's fatal stop (non-zero exit) | G4 |
| K11 | Crash component `diag.crashtest` | `internal/host/diag/crashtest` (package, `//go:build testhook`) and its item in `internal/boot/builtin/testhook.go` | new | testhook | On config `failure: load` fail its construct; `panic` panic in a `diag.Go` goroutine; `fault` set `debug.SetPanicOnFault(true)` and read an unmapped address in a `diag.Go` goroutine | G4 |
| K12 | Bash result owner and limits | `internal/world/shellexec/tools/tools.go` (`Result`), `shellexec/executor.go`, `shellexec/limits.go` (`Resources`), `shellexec/bash/bash.go` and `shellexec/pwsh/pwsh.go` (`Config.Resources`) | chg | release | Copy `Process.Owner()` and `Process.Limits()` into the result; carry `Config.Resources` through `shellexec.Limits.Resources` into `subprocess.Spec.Limits` | G5 |
| K13 | Instructions item `context.instructions` | `internal/boot/builtin/context.go` (new `Context()` set), `agentpreset/presets/standard.yml` | new, chg | release | Wrap `instructions.Start` as a preset child so each session's request pipeline carries discovered instruction files | G6 |
| K22 | Endpoint route item `llm.deepseek` | `internal/boot/builtin/routes.go` (in `builtin.LLM()`) | new | release | Map `{baseURL, key, models, maxConcurrent}` onto `deepseek.Config` (Anthropic Messages dialect); register `deepseek-official` on `llm.RuntimeKey`; mounted by no shipped profile; built only if open question `context2-route-item` is answered A | G6 (conditional, sec. 3.2.6) |
| K14 | Views item `session.views` and C-3 mount | `internal/boot/builtin/builtin.go` `Session()`, `bundles/core.yml`, `bundles/optional.yml` | new, chg | release | Provide `session/views.Key`; move `session.workdir`, `fs.local`, `fs.ops`, `sandbox.policy` (and `session.title` per `title-boot-wiring`) from optional rows to their layers | G6 (settled `context2-workdir-scope` A) |
| K15 | Home cache layout and scoped spill check | `internal/storage/home/home.go`, `private_unix.go`, `private_windows.go`; `internal/storage/spill/local/local.go` | chg | release | Add `Cache()` = `<home>/cache` and `CacheRequestImages()` = `<home>/cache/request-images` to `Dirs()`, created private; `home.Check` stops refusing the home for `spill/`, whose privacy `spill/local.New` checks (settled `s18-storage6-cache-dir` A, `s18-storage6-spill-refusal` A) | G7 |
| K16 | Release storage and tool items, seed scenario | `internal/boot/builtin/builtin.go` `Storage()` (`storage.attachments`, `storage.spill`, `storage.spill.policy`), `World()` (`fs.tools`, moved from `testhook.go:268`), `world/fs/tools/tools.go` (optional `spill.Key` lookup), `internal/storage/spill` (`spill.Key`), `internal/cli/headless/args.go` (image input, per open question `storage6-image-input`), `src/harness/test/replay/testdata/storage6-seed/` | new, chg | release, data | Make the attachment store, spill store, spill policy and file tools mountable in a release binary (none is today; the shell tools stay testhook-only); commit the `--replay` seed scenario that stores one attachment, one spill file and one request image (settled `storage6-seed-path` A) | G7 |
| K23 | Standalone Claude Code stand-in | `internal/testkit/claudestandin` (library extracted from `llm/provider/claudecode/standin_test.go`) and `internal/testkit/claudestandin/cmd/claude-standin` (main) | new, chg | `e2e` program | The same recorded-line player the `claudecode` tests re-execute today, as a binary a test can build and name in `llm.claude-code`'s `program`; `claudecode` tests switch to the library with no behaviour change | G1 |
| K17 | Windows source and directory read-ahead | `internal/util/search/source_windows.go`, `source_other.go` (rename of the current `source.go` body), `walk.go` (read-ahead) | new, chg | release | Open and list relative to cached parent directory handles on Windows; prefetch the next subdirectories' listings while the walker keeps its sorted order; the scan scheduler in `grep.go` is untouched | G8 |
| K18 | Corpus generator and budget | `internal/testkit/corpus/tree.go` (generator), `internal/util/search/budget_test.go` (`TestBudgetDirSourceFirstMatches`), `internal/testkit/corpus/testdata/deepseek-harness.shape.json` | new | release (test code) | Deterministically generate the 22,247-file tree from a committed shape manifest into a temp directory; time first-250 searches against the 3 s budget | G8 |
| K19 | Windows swap classifier | `internal/world/fs/local/swap_windows.go`, `swap_other.go`, `ident_windows.go`, `ident_other.go` (new identity capture), `mutate.go` (`mutate`, `writeAt`, `deleteAt`, `moveAt` carry an attempt record), `local.go` (`mapErr` unchanged) | new, chg | release | Record the identity of the parent directory and target at each mutation attempt; after a Windows error typical of a concurrent link swap, re-resolve the path once and classify by the four rules of sec. 3.2.9 (settled `fs1-swap-io-codes` A) | G9 |
| K20 | `s17` job | `.github/workflows/harness-scenarios.yml`, `tools/harness-gate/testdata/s17_job.golden` (one step added) | chg | CI | The job of `testdata/s17_job.golden`, dispatch only, on `[self-hosted, linux, dsh-e1, dsh-signed-in-claude, dsh-signed-in-copilot]`, with the inputs step after `Entry` | G10 |
| K21 | S17 inputs file, loader subcommand, workflow lint | `tools/harness-gate/inputs/s17.env`, `tools/harness-gate/inputscmd.go` (`harness-gate inputs --github-env`), `tools/harness-gate/workflow_lint_test.go` | new | tool | Commit every S17 input; write them to `$GITHUB_ENV` before the first reader, runner environment winning; lint every workflow with the actionlint library and a shell parse of each `run:` | G10 |

### 3.2 Component detail

#### 3.2.1 G1 -- `llm.claude-code` (K1, K2)

- Lives in a new release file `routes.go` of `internal/boot/builtin`, added to
  `LLM()` beside `llm.runtime`. The testhook item `llm.testkit-claude-code` stays as it is
  (it points the route at an absolute stand-in path); the two never coexist in one
  profile.
- Injects `llm.RuntimeKey` and the secret store (`human.secrets`, so `Config.Secrets`
  scrubs every stored secret name from the child's environment, INV-11 of M2).
- Builds its own `policy.New(policy.Config{UnconfinedHelpers: {claude-code: <reason>}})`
  resolver exactly as the testhook item does, with the reason text "the signed-in Claude
  Code client needs its own configuration home and network (DH-D-LLM-12,
  DH-ADR-LLM-10)". This is the only unconfined helper kind a release item registers
  (INV-G2).
- Not mounted by `base`, `core`, `sdk`, `sdk-minimal` or any shipped preset: one
  `optional.yml` row, so default profiles still send nothing off the machine until a
  layer inserts the route (M2 INV-12).
- "Select" means: a layer inserts `{id: claude, name: llm.claude-code, config: {...}}`,
  the runtime lists route `claude-code`, and `dsh headless --model claude-code/<model>`
  (or the SDK's `session/model/set`) binds a session to it.
- **K23 makes the route testable as a release item.** The `claudecode` tests' stand-in
  is a re-execution of the test binary (`standin_test.go`, `STANDIN_ROLE=claude`), which
  no other package can launch. G1 moves its player into `internal/testkit/claudestandin`
  and adds `cmd/claude-standin`, built by tests with `go build -tags e2e`. The release
  item is then exercised exactly as shipped, with `config: {program: <abs path of
  claude-standin>}` and the `STANDIN_*` settings in `config.env`; the testhook item
  `llm.testkit-claude-code` is not involved. The `claudecode` package tests keep their
  fixtures (`testdata/*.jsonl`) and assertions, now driving the library.

#### 3.2.2 G2 -- the scenario driver (K3, K4)

The driver is one Go program with two halves:

- **Host half (`serve`)**: the START template's foreground process for `{proc}`. It starts
  `$DSH_BIN --home {home} --profile sdk` (plus the layer the template names) as its child
  through `src/sdk/sdk` over stdio, writes a state file `{home}.driver/{proc}.json`
  (beside the home, never inside it, so STORE-6's file listings of the home stay exact),
  and serves a loopback JSON API on `127.0.0.1:0`. It exits when its child exits; it
  forwards no signal it was not sent.
- **Verb half**: short-lived commands the other templates run. Session verbs (`pid`,
  `create`, `resume`, `begin`, `prompt`, `close`) call the `serve` of `{proc}` over
  loopback, which calls the SDK. Store verbs (`fork`, `images`, `large`, `delete`,
  `delete-begin`, `requests`) open `{home}`'s SQLite store in the driver's own process
  through `session/store/sqlite` (multi-process store with leases; `delete` of a session
  the host still holds is refused `session/owned`, so the templates `close` first).
  `kill` hard-kills the dsh pid of `{proc}` (and, for STORE-6, the `delete-begin`
  worker's pid), `TerminateProcess` on Windows, `SIGKILL` on POSIX.
- **STORE-6 seeding is G2-owned and test-only (no G7 dependency).** No release or testhook
  item mounts the attachment or spill stores today: `storage.attachments` and
  `storage.spill` are not in the catalogue (G7 adds them), and the only shell executors
  (`shellexec.testkit-shells`, `testhook.go:231-261`) build `shellexec.Options` without
  `Spill`, so no turn can spill. The driver therefore does not seed through a model turn.
  `create` runs one text turn through `serve` (the SDK, with an `llm.replay` script), so
  the host creates and owns the session; it then `close`s it and, in the driver's own
  process, opens `storage/attachments.New(<home>/blobs, ...)` and
  `storage/spill/local.New(home.Layout)` on `{home}` directly, saves two image blobs and
  one spill file, and appends the matching image-part and spilled-tool-result events
  through the `session/store/sqlite` writer. The rows and files are byte-for-byte what
  those packages write, which is all STORE-6's deletion checks read. `large` writes
  10,000 events with one spill reference the same way. `delete-begin` starts a worker
  child that deletes with `sqlite.WithDeleteChunk(n)` and the `E2ESetAfterDeleteChunk`
  hook, prints `chunk=1` after the first committed chunk and keeps going until killed.
  When G7 lands, nothing in the driver changes: G7 makes the same packages reachable from
  a product path, which the driver does not need.
- Built by the guarded run's `build` step with `go build -tags testhook,e2e -o
  <tmp>/bin/dsh-scenario-driver ./internal/testkit/scenariodriver/cmd/dsh-scenario-driver`
  and that directory is prepended to `PATH` of the scenario child, so templates name the
  program without a path in both `sh -c` and `cmd /C`. Its SHA-256 is printed beside
  `DSH_BIN`'s.
- STORE-2 needs the signed-in route: its START template inserts `llm.testkit-claude-code`
  with the absolute path the driver resolves for `claude` (`exec.LookPath`), so G2 does
  not depend on G1.

#### 3.2.3 G3 -- record and replay (K5 to K9)

- **K5** moves the `llm.replay` item from `testhook.go` into `builtin.LLM()`; the testhook
  build keeps it by inclusion. One `optional.yml` row: no shipped profile mounts it.
- **Manifest in release code (no schema change).** `scenario.json` is decoded today by
  `testkit/fixture.ReadManifest` into `fixture.Manifest{Profile, Input, Recording, Route,
  Model, OS}` (`profile`, `input`, `recording`, `route`, `model`, `os`;
  `DisallowUnknownFields`). Release code must not import `internal/testkit` (sec. 3.4
  rule 2), so G3 moves the type and its reader into the release package `llm/replay` as
  `replay.Scenario` and `replay.ReadScenario(dir)`, and `fixture` keeps its names as
  `type Manifest = replay.Scenario` and a one-line `ReadManifest` wrapper. The JSON
  fields, their meaning and the unknown-field refusal are unchanged; a test decodes every
  committed `scenario.json` with both names.
- **K6** `--replay <dir>` is sugar over K5, not a second replay implementation: it
  refuses `--session`, task words and `--command` with it (64); it calls
  `replay.ReadScenario(dir)`, refuses a manifest whose `profile` is not `headless` or
  whose `os` excludes the host (64), copies `workspace/` to a fresh workspace under the
  run's temporary directory, inserts the in-memory layer `{id: replay, name: llm.replay,
  config: {scenario: <dir>, route: <manifest route>, model: <manifest model>}}` (the
  existing `replay.Config{Scenario, Mode, Route, Model, Requests}`; `mode` left at its
  `replay` default, `requests` unset) and sends `input` headless. Pass criterion: the run
  ends with exit 0, no `replay/unscripted` or `replay/unconsumed` failure, and, when the
  directory has `workspace.expected/`, the workspace copy equals it (plain tree compare).
  The **request** oracle (`requests.expected/`) is not checked by `--replay`: committed
  recordings hold normalised typed tokens instead of request digests (`replay.go:151-152`),
  and normalisation lives in `testkit/fixture`; the request check stays with the
  `replay`-tagged runner in `test/replay`, which runs the same directory. K6 is the
  settled form of TOOLCHAIN-2's replay clause (`toolchain2-replay-form` A); there is no
  layer-only alternative to build.
- **K7** gives `test/replay` the `record` mode areas/util-test-support.md specifies
  ("needs a key" there; here, the signed-in route of G1 instead, DH-D-LLM-12): run the
  built dsh on a copy of the scenario directory with a layer inserting `llm.claude-code`
  (`{route}`, `{model}`, and an optional `{program}`), export the session, normalise,
  write `session.jsonl`,
  `log.expected.jsonl`, `requests.expected/` and, for a file-changing scenario, compare
  `workspace.expected/`; write to a temporary directory and rename only after the
  comparison. `replay` and `refresh` are the existing runner modes behind the same front.
  The canonical template strings are pinned in the package doc and in
  `TestTemplatesRunTheFront`:
  `DSH_SCENARIO_TOOLCHAIN1_RECORD = dsh-replay record --bin {bin} --scenario {scenario} --home {home} --workspace {workspace} --route {route} --model {model}` and
  `DSH_SCENARIO_TOOLCHAIN1_REPLAY = dsh-replay replay --bin {bin} --scenario {scenario} --home {home} --workspace {workspace}`.
- **Record is proven on the production path, with a stand-in client.** `dsh-replay
  record` takes `--program P` (default: empty, so `llm.claude-code` runs `claude` from
  `PATH`, which is the operator's S17 form). The stage's record test builds a release
  `dsh` (no tags) and K23's `claude-standin`, and runs `dsh-replay record --program
  <claude-standin> ...` with the stand-in playing `claudecode/testdata/text.jsonl` (`tool-ran.jsonl` is the refusal case: the adapter rejects it as `llm/client-contract`).
  The layer the front inserts is therefore the same `llm.claude-code` item, unchanged,
  that S17 uses; only the program path differs. No testhook item takes part.
- **K8** `testdata/rehearsal-replay/` is authored as a script and filled by
  `DSH_REPLAY_REFRESH=1` from a keyless replay (no live model ever); `toolchain-1/` holds
  only `scenario.json` and `workspace/`, because TOOLCHAIN-1's record step must write the
  first `session.jsonl` into the copy.
- **K9 keeps the existing seam unchanged.** `ReplayCheck` stays `var ReplayCheck
  func(ctx context.Context, w io.Writer, bin string) error` (`rehearse.go:57`), and its
  only caller stays `(*Config).replay` (`rehearse.go:178-195`), which already picks the
  one artifact whose `GOOS/GOARCH` match the host and reports "no archive matches this
  host" otherwise. The cross-compiled artifacts of the other five targets are never
  executed. G3 sets the variable in `runRehearse` (not in `init`, because the scenario
  path needs `--root`): `ReplayCheck = replayCheckAt(root)`, a closure that runs `bin
  headless --replay <root>/src/harness/internal/testkit/scenarios/testdata/rehearsal-replay`
  through `os/exec` with `HOME`, `XDG_CONFIG_HOME`, `CLAUDE_CONFIG_DIR`, `COPILOT_HOME`
  and `DSH_HOME` pointed at fresh empty temp directories and every name `modelKeyRefs`
  lists removed from the environment, copying its output to `w`. The clause then reads
  `replay of <name> passed` or the failure, never `OPEN, not built`.
- Stated dependency: K7's `record` mode inserts K1, so **G3 depends on G1**.

#### 3.2.4 G4 -- crash component (K10, K11)

- **K10** `diag.Go(ctx *cordis.Context, source string, fn func())` is release code: it
  gets `diag.Key` from `ctx`, runs `fn` in a goroutine under `defer recover()`, turns the
  recovered value (a `runtime.Error` for a fault) into an error with the goroutine's
  stack, calls `(*Path).Fatal(source, err)` (which writes the owner-only report and names
  it on stderr) and then the same fatal stop `boot.Run` uses after its own recover, so
  the process exits non-zero. In this story only K11 calls it; adopting it in product
  goroutines is follow-up work (R-4).
- **K11** `diag.crashtest` with config `{failure: load|panic|fault, delay: <duration>}`:
  `load` returns an error from its construct (the boot load-failure path, already
  reporting through `Fatal`); `panic` starts `diag.Go` that panics after `delay`; `fault`
  starts `diag.Go` that calls `debug.SetPanicOnFault(true)` and reads through an unmapped
  pointer. Compiled only with `-tags testhook`; the release catalogue golden does not
  list it (INV-G3). The twelve-failure leg needs no new code: twelve runs of `load` leave
  `MaxReports = 10` reports.
- `DSH_SCENARIO_HOST4_LAYER` becomes `- insert: [{id: crash, name: diag.crashtest,
  config: {failure: "{failure}"}}]`; those legs run on the testhook build of the same
  commit (settled `host4-crash-boundary` A).

#### 3.2.5 G5 -- owner and limits in the result (K12)

- `Result` gains `Owner ResultOwner` (`json:"owner"`) and `Limits ResultLimits`
  (`json:"limits"`), filled after the tree is gone from `Process.Owner()` and
  `Process.Limits()`; the model-visible text renders them as `owner: <kind>` and
  `limits: <state>` lines, the strings DH-E-EXEC-1/-10 match.
- **Naming avoids the existing `Limits()` methods.** `bash.Config.Limits()`
  (`bash.go:33`) and `pwsh.Config.Limits()` (`pwsh.go:46`) already return the budgets
  `shellexec.Limits{Timeout, MaxTimeout, TailBytes, SpillBytes, Grace, Drain}`, so no
  field may be called `Limits`. The path is:
  1. `bash.Config` and `pwsh.Config` gain `Resources shellexec.Resources`
     (`json:"resources,omitempty"`), with `shellexec.Resources{MemoryBytes int64; Processes
     int}`; zero means no limit requested.
  2. `shellexec.Limits` gains `Resources Resources`; each `Config.Limits()` copies
     `c.Resources` into it, so `Shell.Limits()` (`bash.go:126`, `pwsh.go:242`) and the
     executor's `e.limits` carry it with the other budgets.
  3. `Limits.Validate` refuses negative values (`shellexec/bad-limits`, the existing
     refusal).
  4. `Executor.Start` (`executor.go:156-165`) adds `Limits: e.limits.Resources.Spec()` to
     the `subprocess.Spec` it already builds; `Resources.Spec()` returns
     `subprocess.Limits{MemoryBytes, Processes}`.
  There is no tool-input field (settled `exec-limits-source` A: `bash.Config` and
  `pwsh.Config` only).
- The owner kinds are the area-doc names `job-object`, `cgroup`, `process-group`
  (settled `exec-owner-vocabulary` A).

#### 3.2.6 G6 -- instruction files in the release build (K13, K14)

- **K13** `context.instructions` item: config is `instructions.Config` (candidate names
  and byte budgets, `instructions.Default()`); injects the filesystem seam
  (`fs` from `fs.ops`), `session.workdir`, `tools`, `agent.Agents` and the request
  pipeline; calls `instructions.Start` per agent as a preset child. Added to
  `standard.yml` children (the preset comment already names it as "still to come").
- **K14** registers a `session.views` item over `session/views.Registry` in `Session()`,
  which lets `session.workdir`, `fs.local`, `fs.ops`, `sandbox.policy` (and, by
  `title-boot-wiring`, `session.title`) leave `optional.yml` for `core.yml` and
  `base.yml`. This is the "session working directory" blocker of DH-S-18.md:354 and is
  in G6 (settled `context2-workdir-scope` A).
- **G6 depends on G3 (settled `replay-item-owner` A).** G6's done criterion, "a release
  dsh loads instruction files", is proven keyless on G3's release `llm.replay` item. The
  test builds a release `dsh` (no tags), inserts `{id: replay, name: llm.replay, config:
  {scenario: <dir>, requests: <tmp>/requests}}` and runs two scripted turns. Its test
  layer also merges `preset.standard` children `{shellexec.tools: null, fs.tools: null}`
  (the null-merge form of `bundles/headless.yml:29-34`): in a release catalogue both
  children are unknown when G6 lands (G7 later moves `fs.tools` to release), and a
  preset with a child issue installs as `Broken` with no scope (`registry.go:213-243`,
  sec. 3.2.7), which would leave `context.instructions` unmounted. With the override
  `standard` resolves to `persona` and `context.instructions`, and the test first
  asserts the revision is usable. Between the turns it edits `AGENTS.md`. `llm.replay` writes each request it is given to
  `<requests>/NNN.json` (`replay.go:74-76,159-160`), and the test asserts that `000.json`
  carries the first `<instructions>` text and `001.json` the edited one. The stage
  therefore lands after G3 and rebases on G3's catalogue rows.
- **The CONTEXT-2 scenario's endpoint route is a separate, open question.**
  `TestInstructionFilesFollowTheSession` starts `startScriptedModel` (a loopback
  Anthropic Messages server, `POST /v1/messages`, `scripted_model_test.go:17-39,101`) and
  needs `DSH_SCENARIO_CONTEXT2_LAYER` "registering DSH_SCENARIO_CONTEXT2_ROUTE on
  {endpoint} with a scenario-local key". `llm.replay` answers attempts in process and
  never sends HTTP, so it cannot be that route. The release-capable provider for that
  dialect with a base-URL override already exists: `llm/provider/deepseek`
  (`RouteID = "deepseek-official"`, `Config{BaseURL, Key secret.Ref, Secrets, Transport,
  MaxConcurrent, Retry}`, `deepseek.go:32-76`), but no catalogue item wires it. Whether
  G6 adds that item (**K22 `llm.deepseek`**) is open question `context2-route-item`, and
  K22 is not built until it is answered. Under answer A, K22 maps `{baseURL, key, models,
  maxConcurrent}` onto `deepseek.Config` (`Secrets` from `human.secrets`, transport from
  `util.egress`), is unmounted by every shipped profile (INV-G1), and gets its own test
  against the test's own loopback server. The CONTEXT-2 layer would then read
  `- insert: [{id: ds, name: llm.deepseek, config: {baseURL: "{endpoint}", key:
  "secret://scenario/context2"}}]`. The scenario test is not changed and is not run as
  evidence (M2-DEC-1). K22 does not change the G6-to-G3 dependency: the instruction proof
  above uses `llm.replay` either way.

#### 3.2.7 G7 -- STORAGE-6 (K15, K16)

All four of G7's decisions are settled: `s18-storage6-cache-dir` A,
`s18-storage6-spill-refusal` A, `storage6-seed-path` A, and `replay-item-owner` A.
**G7 depends on G3 and G6.** G3 supplies the release `llm.replay` and `--replay`. G6
supplies the bootable filesystem topology that `fs.tools` needs (settled
`context2-workdir-scope` A): `fs.tools` injects `fs.ops`, which injects `fs.local`,
`sandbox.policy` and `session.workdir`, and `session.workdir` mounts only once
`session.views` boots in the binary, which is G6's change. G7 adds none of those
providers and does not duplicate G6's mounts; its seed layer runs on top of the
topology G6 makes bootable.

- **K15 cache layout.** `cache/` and `cache/request-images/` join `Dirs()`; `Ensure`
  creates them private (0700 directories; owner-only ACL on Windows) like the others.
- **K15 scoped spill refusal.** `home.Check` no longer refuses the whole home for a
  group-writable `spill/`. That one directory is checked by `spill/local.New`, which
  returns `spill/not-private`, so only the `storage.spill` item fails to construct. The
  components that require `spill.Key` (`storage.spill.policy`, and the testhook shell
  executors) then fail as unsatisfied dependencies of that item; `fs.tools`, which only
  looks the store up optionally (below), mounts without a spill reference, as it does
  today. Every other
  directory keeps the whole-home refusal, and `dsh status` exits 0 with the spill line
  marked refused.
- **K16 release wiring the seed needs.** Today the release catalogue has none of the
  pieces: no attachment store, no spill store, no spill policy, no file tools, and the
  shell tools and executors (`shellexec.testkit-shells`, `testhook.go:231-261`) are
  testhook-only. G7 does not move the shells to release. Instead it registers four
  release items. Their coverage differs, because `profile.CheckCoverage`
  (`coverage.go:190-215`) requires every catalogue item to be mounted XOR listed in
  `optional.yml`, and a preset child counts as mounted:

  - `storage.spill`, `storage.spill.policy`, `storage.attachments`: mounted by no
    shipped profile or preset; one `optional.yml` row each.
  - `fs.tools`: **no** `optional.yml` row. The shipped `standard` preset already
    declares it as a child (`agentpreset/presets/standard.yml:20-22`, `applyPatch:
    true`), so registering it in release makes that declared child resolve; it is
    covered as preset-mounted. The preset text does not change.
  - **The release `standard` preset is broken today, and stays broken by default.**
    `agentpreset.checkChild` (`declaration.go:278`) reports an issue for the unknown
    `shellexec.tools` child in a release catalogue (and, before G7, for `fs.tools`).
    `Registry.syncLocked` (`registry.go:213-243`) installs only declarations with no
    issue as usable revisions; one with an issue is listed `Broken` and gets no scope.
    So a release session on the shipped `standard` preset mounts no child at all.
    Registering `fs.tools` removes one of the two issues but not the other, so
    **no release proof may rely on the shipped `standard` preset as it is**. Making the
    shell tools release-capable, or editing the shipped preset, is a shipped-default
    change outside this story (R-10); G7 does neither.
  - **Seed-local preset override.** The seed's committed `layer.yml` therefore removes
    the unavailable child for the seed run only, with the same merge-a-null form
    `bundles/headless.yml:29-34` already uses for `tool.ask-user`:
    ```yaml
    - id: preset.standard
      name: agent.preset
      merge:
        children:
          shellexec.tools: null
    ```
    A nil child is skipped by the child check (`declaration.go:224-229`) and deleted
    from the resolved set (`declaration.go:252-255`), so `standard` resolves with
    `persona` and `fs.tools` and installs as a usable revision. `--layer` overlays
    compose after every bundle layer (`profile.go:7-8`), so the merge reaches the
    declaration the presets bundle built. Only a launch passing this layer sees the
    change: no bundle, preset file or `optional.yml` row changes, and a default `dsh`
    behaves as before.
  - `fstools.Item()` moves from `boot/builtin/testhook.go:268` into `World()` in
    `builtin.go`, so testhook builds keep it (the testhook catalogue extends the
    release one) and it is not registered twice.
  - **Optional spill lookup.** `fs.tools`' `Component` (`world/fs/tools/tools.go:156`)
    today calls `Mount(ctx, svc, o, nil, cfg)`. G7 adds `spill.Key =
    cordis.NewServiceKey[spill.Store]("storage.spill")`, provided by `storage.spill`,
    and the component passes `store, _ := spill.Key.Lookup(ctx)` (`cordis/keys.go:48`).
    With no `storage.spill` mounted (every shipped profile), `store` is nil and `read`
    behaves exactly as today; `WithInject` is unchanged, so `fs.tools` gains no hard
    dependency and a usable `standard` revision mounts it without the spill item.

  | Item | Wraps | Provides |
  |---|---|---|
  | `storage.spill` | `spill/local.New(home.Layout, Config)` | `spill.Store` |
  | `storage.spill.policy` | `spill/policy.Mount` | the over-budget result spiller of every tool |
  | `storage.attachments` | `attachments.New(blob.Store, Config)` | the attachment store; request images copied to `cache/request-images/` when a request is built |
  | `fs.tools` | `world/fs/tools.Mount(ctx, svc, ops, spill.Store, Config)` | `read` and the other file tools; `read` saves an over-limit file through `spill.Save` (`read.go:162`) |

- **K16 seed scenario `test/replay/testdata/storage6-seed/`.** Its manifest names
  route `replay`. Its committed `layer.yml` inserts the three storage items above at top
  level, carries the `preset.standard` merge above, and is passed with the existing
  global `--layer` flag beside `--replay`, so K6 is not changed by G7. `fs.tools` is not
  inserted by the layer: the seed agent uses the overridden `standard` preset, whose
  `fs.tools` child mounts inside the agent scope after the top-level items, so its
  `spill.Key.Lookup` finds `storage.spill`. G7's acceptance test asserts, before any
  spill check, that the run's `standard` revision is usable (not `Broken`) and that the
  agent's tool list contains `read`, so a broken preset fails loudly instead of
  producing a run with no tool call.
  The
  workspace holds `big.txt` (larger than `fs.tools`' read limit) and `pixel.png`. The
  scripted turn calls `read big.txt`: the result is spilled, which creates one spill
  file and one `tool/result` event citing it. The image enters as an attachment of the
  input; **how the input carries it is open question `storage6-image-input`**, because
  `dsh headless` has no image input today. The recommended answer adds `--attach FILE`,
  honoured with `--replay` and without it. Until that question is answered, the spill
  and cache legs are built and the image leg waits. `DSH_SCENARIO_STORAGE6_SEED` is
  `'dsh --home {home} --layer <root>/src/harness/test/replay/testdata/storage6-seed/layer.yml headless --replay <root>/src/harness/test/replay/testdata/storage6-seed'`.

#### 3.2.8 G8 -- search speed-up (K17, K18)

- **What already exists (kept, not replaced).** `Grep` (`util/search/grep.go:85-177`)
  already runs `GOMAXPROCS` scan workers fed by a `jobs` channel. Results go through an
  `ordered` channel of depth `2*workers` and are released strictly in walk order (the
  byte budget is also spent in walk order). The match cap sets `stopped = CutMatches`,
  and a context cancel stops the walker and the workers. **G8 adds no second scheduler
  and does not change this loop or its ordering.**
- **What is serial today, and what G8 changes.** Two parts of the pipeline are serial or
  repeat work:
  1. The walker (`walk.go:93-146`) lists one directory at a time on the producer
     goroutine. Each listing is `DirSource.ReadDir`, which runs `root.Open(name)` and
     then `ReadDir(-1)`. On Windows, `os.Root` resolves every path component of `name`
     from the root handle with a separate open and close, so listing a deep directory
     costs one open per ancestor.
  2. Each worker's `DirSource.Open(name)` repeats that per-component resolution for
     every file.
  On a 22k-file tree with sparse patterns the workers starve behind the walker, and
  every file pays the full resolution. G8 changes only these two parts:
  - **K17a `source_windows.go`**: `DirSource` keeps a bounded LRU cache of open
    directory handles keyed by slash name. `ReadDir` and `Open` resolve the parent from
    the cache and open only the final component relative to that handle (`NtCreateFile`
    with `RootDirectory` and `FILE_OPEN_REPARSE_POINT`, the mechanism `os.Root` uses
    internally). A reparse point on the final component goes back through `os.Root`'s
    own `Open`, so its link-escape rule is reused, not reimplemented. Directory
    listing uses `GetFileInformationByHandleEx(FileIdBothDirectoryInfo)` in 64 KiB
    batches.
  - **K17b `walk.go` directory read-ahead**: when the walker enters a directory, it
    issues the `ReadDir` of that directory's next `R` (default 8) subdirectories to a
    small pool ahead of need. It still consumes the listings in its existing sorted
    order, so the sequence of files it hands to `Grep` is unchanged. Read-ahead is
    cancelled with the walk context.
  - Other systems keep the current `source.go` code paths (`source_other.go` is a rename
    only). The read-ahead applies on every OS and is the only change Linux sees. Its
    no-regression proof is the Linux row of the Test & Environment Contract.
- The stage starts by profiling the current code on the K18 corpus (the existing
  `TestBudget*` harness with `-cpuprofile`). The profile is committed next to the
  benchmark as `testdata/profile-before.txt` (top-20 text, not the binary profile). If
  it shows the time is not in open and list, the stage stops and raises a question
  instead of building K17a.
- The reference for the equality proof is the walk with read-ahead disabled and the
  `os.Root` source, which is the current code path and stays reachable through an
  unexported test option.
- **K18** generates the tree from `deepseek-harness.shape.json` (directory depth and fan-
  out histogram, extension mix, file-size histogram, the four probe patterns' hit
  densities taken from the DH-S-18 probe: `TODO`, `return nil`, `license`,
  `(foo|bar|baz)\w*\(`) with a fixed seed, so every machine builds the same 22,247 files.
  `TestBudgetDirSourceFirstMatches` times the first 250 matches of each pattern, p95 over
  `corpus.MinSamples`, budget 3 s. `DSH_SCENARIO_REPOS` may name the generated tree
  (`go run ./internal/testkit/corpus/cmd/gentree -shape ... -out DIR`), which is how "a
  reproducible benchmark the scenario can use" is met without changing RIPGREP-1.

#### 3.2.9 G9 -- swap classifier (K19)

Settled answer A of `fs1-swap-io-codes`: map in the product by re-resolving the path.
FS-1 accepts `fs/sandbox-denied`, `fs/not-found` and `fs/not-directory`
(`fs_fence_scenario_test.go:58-61,165-173`).

**What exists today, and what does not.**

- `resolve(p, noFollowFinal)` (`resolve.go:64`) walks `p` with `os.Lstat` and returns a
  canonical path string. It keeps no handle and records no file identity.
- Every mutation runs in the retry loop `mutate(ctx, what, attempt)` (`mutate.go:238`).
  Its `default` branch returns `mapErr(err, what)` (`local.go:239`), which sees only the
  error and the path text.
- Each attempt of `writeAt` / `deleteAt` / `moveAt` opens the parent directory with
  `openRoot(dir)` (`mutate.go:142`, an `*os.Root`) and acts on the final name relative
  to it.

So the identity the classifier compares does not exist yet. G9 adds it, and `mapErr`
itself is not changed.

**New capture and context flow.** Everything the classifier reads is captured during
the attempt and handed to it in one value; nothing is recovered from the error or the
path text afterwards.

1. `ident_windows.go` adds `type objectID struct{ volume uint64; file [16]byte }` and
   `func identIn(root *os.Root, name string) (id ident, err error)`, where
   `ident{parent, target objectID; parentExists, exists, reparse bool}`. `root` is
   always the handle `openRoot(dir)` returned for the pinned **write root** `dir`
   (`c.rootFor(p)`), and `name` is `rel(dir, p)`, which may hold subdirectories
   (`sub/deeper/file`). The parent boundary is therefore defined once, the same on
   both passes: **the immediate parent of the target, `filepath.Dir(name)`, opened
   relative to the write-root handle**, never the write root itself (unless `name`
   has no directory part, when the two coincide):
   - `parent` is read from `root.OpenRoot(filepath.Dir(name))` (`"."` when `name` has
     no directory part; the open goes through `os.Root`, so it cannot leave the write
     root) with `GetFileInformationByHandleEx(FileIdInfo)`. A missing intermediate
     directory (a write whose `mkdirAll` has not run yet) gives `parentExists = false`,
     a zero `parent`, and no target lookup.
   - `target` is read by opening `filepath.Base(name)` relative to that parent handle (`NtCreateFile`
     with `RootDirectory`, `FILE_READ_ATTRIBUTES` only, so the open conflicts with no
     share mode, plus `FILE_OPEN_REPARSE_POINT`, so a link is identified as itself).
     On that same handle `GetFileInformationByHandleEx(FileAttributeTagInfo)` sets
     `reparse` from `FILE_ATTRIBUTE_REPARSE_POINT`. The handle is closed at once.
   - A missing target gives `exists = false`, a zero `target` and `reparse = false`:
     the create case (or a move destination that does not exist yet).
   - `ident_other.go` returns a zero `ident` and `nil`; nothing calls it off Windows.
2. `mutate` becomes `mutate(ctx, what string, c *pinned, attempt func(*attemptRec) error)`.
   Its three callers (`mutate.go:336`, `:449`, `:530`) already hold `c := pin(pol)` and
   pass it through. `attemptRec` is the per-attempt context and is reset at the start of
   each attempt:

   | Field | Set by | Used for |
   |---|---|---|
   | `pin *pinned` | `mutate`, once per call (the policy pinned when the call started) | rule 1: `pin.fence` and `pin.rootFor` on the re-resolved path, never a freshly read policy |
   | `sides [2]side` | `capture` | `side{role string; path, dir, name string; id ident; recorded bool}`; `path` is the canonical path `p` the call addressed, `dir` its pinned write root, `name` = `rel(dir, p)`; `role` is `target`, or `source` / `destination` for a move |
   | `n int` | `capture` | number of sides captured (1 for write and delete, 2 for move) |

   - `writeAt` and `deleteAt` call `rec.capture("target", root, p, dir, name)` right
     after `openRoot(dir)` succeeds and before the call that can fail. `writeAt` calls
     it again after `mkdirAll(root, d)` (`mutate.go:393-397`), so the side the staged
     rename can fail on records the parent that now exists; the later capture replaces
     the earlier one for that side.
   - `moveAt` (`mutate.go:577-630`) opens one write root for both names
     (`c.rootOf(sp, dp)`, then `openRoot(dir)`), so it captures twice on that same
     handle right after `openRoot`: `capture("source", root, sp, dir, sname)` and
     `capture("destination", root, dp, dir, dname)`, and re-captures `destination`
     after its `mkdirAll`. Each side's parent is `filepath.Dir` of its own relative
     name, so a swap on either side is classified against that side's own identity.
   - On Windows `capture` runs `identIn`. A capture failure leaves that side's
     `recorded = false`. Off Windows `capture` does nothing.
3. **Both terminal branches classify.** Today a Windows swap error ends in one of two
   places. `rooted()` (`mutate.go:40-50`) turns `busy(err)` (errno 32 or 5), missing
   entries and `ENOTDIR` into `changed{err}`, and `mutate`'s `changed` branch returns
   `mapErr(ch.err, what)` once `maxChanges` (64) is spent (`mutate.go:251-253`). Any
   other error reaches the `default` branch. G9 changes both returns:
   ```go
   case errors.As(err, &ch):
       if changes++; changes >= maxChanges {
           return classify(ch.err, what, rec) // was mapErr(ch.err, what)
       }
   default:
       return classify(err, what, rec) // was mapErr(err, what)
   ```
   The `relinked` branch already returns `fs/sandbox-denied`, which is in the allowed
   set, and is unchanged. The retry budget, the sleep and `rooted()` are unchanged, so a
   transient swap is still retried first. Only the final answer, after the budget is
   spent, goes through the classifier.
4. `classify(err, what, rec)` returns `mapErr(err, what)` unchanged when
   `!isSwapTransient(err, rec)`, when no side has `recorded = true`, or off Windows.
   `isSwapTransient` is true for `ERROR_SHARING_VIOLATION` 32, `ERROR_DELETE_PENDING`
   303, `ERROR_CANT_ACCESS_FILE` 1920, `ERROR_CANT_RESOLVE_FILENAME` 1921 and
   `ERROR_NOT_A_REPARSE_POINT` 4390. It is also true for `ERROR_ACCESS_DENIED` 5 only
   when some recorded side has `id.reparse = true`; a plain denial on an ordinary file is
   never transient.

**The second resolution and its four rules.** For each recorded side, in `sides` order,
`classify` re-runs `resolve(side.path, true)` once to get the canonical path `q`.
**Root selection is not recomputed for the comparison.** `rootFor` picks the
*deepest* write root containing its arguments (`mutate.go:96-125`), and `moveAt` calls
it with both names (`c.rootOf(sp, dp)`, `mutate.go:578`). With write roots `W` and
`W/sub`, moving `W/sub/file` to `W/other` captures both sides under `W`, while
`rootFor(W/sub/file)` alone would choose `W/sub`: a different, equivalent
root-relative form of the same unchanged object. So the root is used only as a sandbox
check, and the measurement reuses the root the attempt captured under:

- **Sandbox check (rule 1 input):** `rec.pin.fence` admits `q` and
  `rec.pin.rootFor(q)` finds *some* pinned write root. Which root it finds is ignored.
- **Measurement:** `fs.Within(side.dir, q)` must hold (otherwise the side is swapped:
  a link now redirects it out of the root the call worked under). Then
  `root2 := openRoot(side.dir)` (an `errRelinked` here is rule 1), `name2 := rel(side.dir,
  q)` and `identIn(root2, name2)`. That is exactly the capture call shape, on the same
  write root: same handle base, same parent boundary `filepath.Dir(name2)`. For an
  unchanged `sub/deeper/file` both passes read `sub/deeper`; for the overlapping-roots
  move above both passes read `W/sub` as the source parent, under `W`.

1. The path now leaves the root: `isEscape`, the fence refuses `q`, `rec.pin.rootFor(q)`
   finds no pinned write root, or `openRoot(side.dir)` returns `errRelinked`. Return
   `fs/sandbox-denied`.
2. A component is missing: return `fs/not-found`.
3. A parent is not a directory: return `fs/not-directory`.
4. It resolves.
   - **Stable side:** `q` equals `side.path` (compared as `key` compares paths,
     case-insensitively on Windows), the parent state is unchanged (same `parent` ID, or
     still absent where `parentExists` was false), and either the target existed with
     the same ID or it is still absent where `exists` was false. The identity of the
     object is what is compared; the root-relative spelling is not.
   - **Swapped side:** `q` differs from `side.path` or is no longer within `side.dir`
     (a link above the target now redirects it), the parent ID changed, a parent or
     target appeared where none was recorded, or the target ID changed.

The first side that hits rule 1, 2 or 3 decides the result. Otherwise, if any side is
swapped, the result is `fs/not-found`, because the object the call addressed is no
longer at that path. Only when every recorded side is stable does `classify` return the
original error through `mapErr` unchanged (`fs/permission-denied` for `ErrPermission`,
otherwise `fs/io`). A genuine error on a path nobody swapped is never rewritten
(INV-G6).

Tests:
- **Seam.** Unit tests inject the error, the `attemptRec` and the re-resolution results
  through an unexported seam, `classifyWith(err, what, rec, reresolve func(side) (ident,
  error))`, so all four rules, the create case, the reparse-gated errno 5 and the two
  sides of a move run on every OS.
- **Exhausted retries.** `TestMutateClassifiesExhaustedChanges` drives `mutate` with an
  attempt that returns `changed{Errno(32)}` 64 times, with an injected swapped identity.
  It expects `fs/not-found`; with a stable identity it expects the `mapErr` result.
- **Real `identIn`.** A Windows-only test drives the real `identIn` on an NTFS temp
  directory.
- **Stable move under overlapping roots.** `TestClassifyMoveOverlappingRootsStable`
  pins write roots `W` and `W/sub`, creates `W/sub/file`, and drives `moveAt(W/sub/file,
  W/other)` with an injected `ERROR_SHARING_VIOLATION` on the rename and no swap. Both
  sides are captured under `W`; re-resolution measures under `W` too, so the result is
  the original `mapErr` code (`fs/io`), not `fs/not-found`. It runs in-process through
  `classifyWith` on every OS and once more on NTFS with the real `capture`/`identIn`. A
  twin replaces `W/sub` with a junction after capture and expects `fs/not-found` (or
  `fs/sandbox-denied` when the junction leaves every root).
- **Nested stable path (real).** `TestClassifyNestedStablePathKeepsCode` (Windows,
  NTFS temp write root) creates `sub/deeper/file`, captures the side through the real
  `capture`, injects `ERROR_SHARING_VIOLATION` as the attempt's error, and runs the real
  `classify` with no swap: re-resolution reads the same `sub/deeper` parent ID and the
  same target ID, so the result is the original `mapErr` code (`fs/io`), not
  `fs/not-found`. A twin swaps `sub` for a junction between capture and classify and
  expects `fs/not-found` (or `fs/sandbox-denied` when the junction leaves the root).

#### 3.2.10 G10 -- `s17` job and inputs (K20, K21)

- **Inputs are loaded before the first step that reads one.** The golden's two
  "Signed-in route preflight" steps run `TestSignedInRoutePreflight`
  (`signedin_routes_test.go:171-177`), which `need`s `DSH_SCENARIO_PREFLIGHT_LAYER`,
  `DSH_SCENARIO_PREFLIGHT_PROMPT` and `DSH_SCENARIO_<CLAUDE_CODE|COPILOT_CLI>_MODEL`
  before the scenarios step runs. So the inputs cannot be loaded only by that last step.
  **K20** inserts the job text of `s17_job.golden` after `scenarios` in
  `harness-scenarios.yml`. The golden changes by exactly one step, placed directly after
  `Entry` and before both preflight steps:
  ```yaml
      - name: Load the committed S17 inputs
        run: GOWORK=off go -C tools/harness-gate run . inputs --root ../.. --file tools/harness-gate/inputs/s17.env --github-env
  ```
  `harness-gate inputs --github-env` decodes the file with `inputs.Load` (sec. 4.4) and
  appends each entry to `$GITHUB_ENV` in the multi-line-safe `NAME<<DELIM` form, with a
  random delimiter checked to be absent from the value. A name already set in the
  process environment is skipped and logged as `kept from the runner: NAME`, so a
  runner-level override wins. Every later step, including both preflights and
  `harness-gate scenarios`, sees the inputs as ordinary environment. `harness-gate
  scenarios` gains no `--inputs` flag.
- The workflow's `on:` stays `workflow_dispatch` and `schedule`. The job's `if:`
  excludes the schedule, so the job is dispatch-only. No agent session dispatches it
  (runbook-s17-wsl.md "never an agent session").
- **K21** `s17.env` uses the encoding of sec. 4.4. It holds the union of
  - the `DSH_SCENARIO_PREFLIGHT_*` and model inputs of `TestSignedInRoutePreflight`, and
  - every input `harness-gate require --stage DH-S-17 --inputs` lists,

  and nothing else; there are no credentials to exclude.
  `DSH_SCENARIO_CLAUDE_CODE_MODEL` and `DSH_SCENARIO_COPILOT_CLI_MODEL` are set to a
  default the runner may override.
- **Each value has the shape of the reader that consumes that input, not of its name.**
  Two readers in `internal/testkit/scenarios` consume `_LAYER` inputs differently, so a
  suffix rule cannot be right:
  - `need(t, name, ...)` returns the environment value as text. For example,
    `signedin_routes_test.go:176-182` expands `PREFLIGHT_LAYER` over `{route}` and
    passes the result to dsh as layer text, and sends `PREFLIGHT_PROMPT` as the prompt
    itself. `writeLayer(t, need(...))` also takes text.
  - `layerInput(t, name, ...)` (`laterrun_test.go:78-84`) opens the value as a file
    name, reads the file and expands it. `sdk_stdio_scenario_test.go:67` reads
    `DSH_SCENARIO_SDK1_LAYER` that way.

  Shapes are therefore pinned per reader kind:

  | Reader kind (derived from the source) | Value shape | Example (single-quoted per sec. 4.4) |
  |---|---|---|
  | `layer-text`: `need` of an input whose value is used as a layer (`*_LAYER` read by `need`, including through `writeLayer`) | one-line YAML flow sequence, a profile layer, `{placeholders}` allowed | `'[{insert: [{id: r, name: "llm.{route}", config: {}}]}]'` |
  | `layer-file`: `layerInput` | a path relative to the repository root of a committed layer template under `tools/harness-gate/inputs/s17/` | `'tools/harness-gate/inputs/s17/sdk1-layer.yml'` |
  | `text`: `need` of a prompt or task input | the prompt text itself, one line | `'Reply with the word ready and use no tool.'` |
  | `ident`: `need` of a `_MODEL`, `_ROUTE` or `_EFFORT` input | a bare identifier | `'claude-sonnet-4-5'` |
  | `path`: a reader that opens or stats the value (`_REPOS`, `_DIR`, `_FILE`) | a repository-relative path that exists | `'src/harness/test/replay/testdata/toolchain-1'` |
  | `template`: a reader that runs the value through the shell (`_RECORD`, `_REPLAY`, ...) | a command template | `'dsh-replay replay --bin {bin} ...'` |

  For the S17 stage this gives `layer-file` for `DSH_SCENARIO_SDK1_LAYER`, and
  `layer-text` for `PREFLIGHT_LAYER`, `AGENT1_LAYER` to `AGENT4_LAYER`, `LLM1_LAYER`,
  `LLM3_LAYER`, `VIEW1_LAYER`, `VIEW1_BAD_LAYER`, `TOOLS1_LAYER`, `SESSION1_LAYER`,
  `SESSION2_LAYER` and `SANDBOX7_LAYER` (each name prefixed `DSH_SCENARIO_`). The
  committed `layer-file` templates live beside `s17.env` and are part of K21.

  `TestS17InputsValueShapes` does not trust a hand-kept list.
  - It derives each input's reader kind from the scenario sources with the same
    `go/ast` walk `guarded.Inputs` uses:
    - the string literal argument of a `layerInput(t, "NAME", ...)` call is
      `layer-file`;
    - the literal of a `need(t, "NAME", ...)` call is `layer-text` when the name ends
      in `_LAYER`, `ident` for `_MODEL`, `_ROUTE` and `_EFFORT`, `path` for `_REPOS`,
      `_DIR` and `_FILE`, `template` when the result reaches `shell` or `exec`, and
      otherwise `text`.
  - An input read by two different reader kinds fails the test.
  - It then checks every `s17.env` entry against its derived kind:
    - `layer-text`: after every placeholder is replaced with a dummy, the value is
      decoded by the real layer decoder (`boot/profile`) and must yield at least one
      item.
    - `layer-file`: the path exists, and the file's contents, after the same
      substitution, decode the same way.
    - `text`: non-empty, and names no existing file.
    - `path`: the path exists in the checkout.
  - An input with no derivable reader fails, so a new input cannot slip through with
    an unchecked shape.

  This catches both directions of the original defect: a path given to a `need` layer
  reader, and YAML text given to `layerInput`.

- Ordering is covered statically: `TestS17InputsLoadBeforeFirstReader` parses the job
  and asserts that the inputs step's index is lower than the index of every step whose
  `run:` invokes `go test` or `harness-gate scenarios`, and that the file covers every
  name those steps' tests `need`. The test derives those names with `guarded.Inputs`
  over `signedin_routes_test.go` plus `variants.InputsFor` for the stage.
- **Stated dependency: G10 depends on G2**, which owns the `tools/harness-gate/inputs`
  package and its encoding (sec. 3.3).

### 3.3 Cross-gap ownership and stated dependencies

| Shared seam | Owner gap | Users | Dependency stated |
|---|---|---|---|
| `llm.claude-code` release item (K1) and stand-in K23 | G1 | G3 record mode and its test | G3 depends on G1 |
| `llm.replay` release item (K5), `replay.Scenario`, `--replay` (K6) | G3 (settled `replay-item-owner` A) | G6 (keyless instruction proof through `requests`), G7 (seed scenario) | **G6 depends on G3; G7 depends on G3** |
| Bootable `session.views`, so `session.workdir`, `fs.local`, `fs.ops`, `sandbox.policy` mount in release (K14) | G6 (settled `context2-workdir-scope` A) | G7 (`fs.tools` injects `fs.ops`, which needs all four) | **G7 depends on G6** |
| `llm.deepseek` release item (K22) | G6, only if `context2-route-item` is answered A | -- | none beyond G6's dependency on G3 |
| Catalogue golden (K2) | each gap edits its own rows | G1, G3, G4 (testhook golden only), G6, G7 | none: each change adds disjoint rows; a later stage rebases |
| `tools/harness-gate/inputs` package and file encoding (K4) | G2 (first user: `guarded-dh-s-16.env`) | G10 (`s17.env`, `harness-gate inputs --github-env`) | **G10 depends on G2** |
| `testhook.go` | G4 adds `diag.crashtest`; G3 removes `llm.replay` from it | -- | none: disjoint hunks |
| STORE-6 seeding | G2 (driver writes through `storage/attachments` and `storage/spill/local` directly) | -- | none: G2 does not need G7's product wiring |

The full dependency list: G3 depends on G1; G6 depends on G3; G7 depends on G3 and G6;
G10 depends on G2. G2, G4, G5, G8 and G9 are independent. A valid stage order is G1, G2,
G3, then G4 to G10 in any order that keeps G6 after G3, G7 after G6 (hence after G3)
and G10 after G2.

### 3.4 Boundaries that are rules

1. No new spawn path: K1, K3's child start and K7 go through `world/subprocess` (or the
   SDK launcher, which does), M2-C-9; the `onespawn` analyzer stays green.
2. No release code imports `internal/testkit/...`. K3, K11 and K23 are the only new
   testkit/testhook code, and all three are reached only through tags (`archtest`, the
   `scenarioimport` analyzer). The manifest reader `--replay` needs is therefore
   release code (`replay.Scenario` in `llm/replay`), and `testkit/fixture` imports it,
   never the reverse.
3. No component writes outside the harness home and the session's roots except K3's
   `{home}.driver/` state directory and K18's temp tree, both under the test's temp
   directory.
4. No workflow or inputs file names a model key (`modelKeyRefs`, `scenarios_test.go`).
5. No stage edits `docs/stories/harness-DSH-M2/evidence/**`.

---

## 4. Data model

Field names are the Go names; the JSON or YAML key follows in backticks where it is a
wire or file contract. Exact validation rules and error codes are the tech-spec's.

### 4.1 Catalogue item configurations

| Entity | Fields | Notes |
|---|---|---|
| `routes.ClaudeCodeConfig` (K1) | `Program string` `program` (empty: `claude` on the child's PATH); `Models []string` `models` (empty: the client's own list through `Listing`); `TempDir string` `tempDir`; `Env map[string]string` `env` (names refused if they are stored secret names); `MaxConcurrent int` `maxConcurrent` | No `Sandbox` field: the exemption is compiled in (INV-G2) |
| `replay.Config` (K5, existing, `replay.go`) | `Scenario string` `scenario` (required), `Mode string` `mode` (`replay` default, or `refresh`), `Route string` `route`, `Model string` `model`, `Requests string` `requests` | **Unchanged**; only its catalogue item moves to release. `--replay` sets `scenario`, `route`, `model` and leaves `mode` and `requests` empty. The `{locks}` placeholder of `DSH_SCENARIO_FS3_LAYER` configures `fs.local`'s lock directory in the same layer, not `llm.replay` |
| `replay.Scenario` (K5, moved from `fixture.Manifest`) | `Profile` `profile`, `Input` `input`, `Recording` `recording` (`authored` or `live`), `Route` `route`, `Model` `model`, `OS` `os` | **Unchanged JSON schema**, unknown fields still refused; `fixture.Manifest` becomes an alias |
| `routes.DeepSeekConfig` (K22; built only if `context2-route-item` is answered A) | `BaseURL string` `baseURL` (empty: `deepseek.BaseURL`); `Key string` `key` (a `secret://` reference; empty: `deepseek.KeyRef`); `MaxConcurrent int` `maxConcurrent` | The key is resolved from `human.secrets` on every attempt; the transport is `transport.New` under a model-request permit for the base-URL host |
| `crashtest.Config` (K11) | `Failure string` `failure` (`load`, `panic`, `fault`); `Delay time.Duration` `delay` (default 0) | Unknown failure refused at decode |
| `instructions.Config` (K13, existing, `discover.go:19`) | `MaxBytes` `maxBytes`, `MaxSourceBytes` `maxSourceBytes`, `MaxTotalSourceBytes` `maxTotalSourceBytes`, `Candidates` `candidates` (default `AGENTS.md`, `CLAUDE.md`), `LocalCandidates` `localCandidates`, plus the user chain homes (`$DSH_HOME/AGENTS.md`, `$AGENTS_HOME/AGENTS.md`) | `instructions.Default()`; zero fields take the defaults |
| `shellexec.Resources` (K12) | `MemoryBytes int64` `memoryBytes`; `Processes int` `processes` | Field `Resources` of `bash.Config`, `pwsh.Config` and `shellexec.Limits`; zero means no limit; `Spec()` maps onto `subprocess.Limits` |

### 4.2 Bash and pwsh result additions (K12)

| Field | JSON | Type | Values |
|---|---|---|---|
| `Owner.Kind` | `owner.kind` | string | per `exec-owner-vocabulary`; default `job-object`, `cgroup`, `process-group` |
| `Owner.Exact` | `owner.exact` | bool | true when every descendant was guaranteed in the owner |
| `Owner.Fallback` | `owner.fallback` | string | why a stronger rung was not used (empty on the first rung) |
| `Limits.State` | `limits.state` | string | `none`, `enforced`, `partial`, `unavailable` |
| `Limits.Detail` | `limits.detail` | string | which limit is missing and why |
| `Limits.MemoryBytes`, `Limits.Processes` | `limits.memoryBytes`, `limits.processes` | int | the requested values, echoed |

Model text gains two lines after `confinement:`: `owner: <kind>` and `limits: <state>`.

### 4.3 Driver state and verbs (K3)

| Entity | Fields |
|---|---|
| Driver state file `{home}.driver/{proc}.json` | `proc`, `driverPid`, `dshPid`, `addr` (loopback `host:port`), `token` (random, per serve), `home`, `startedAt` |
| Verb output (stdout, one per line) | `pid=<n>`, `session=<id>`, `fork=<id>`, `image=<abs path>`, `chunk=<n>`, `request=<json>`; exit 0 on success, 1 on a product refusal (message on stderr), 2 on usage |
| `driver.Spec` (template inputs) | `home`, `proc`, `session`, `route`, `model`, `layer` (path of a layer file the START template passes to `dsh --layer`) |

### 4.4 Inputs files (K4, owned by G2; reused by G10)

**One encoding, pinned.** Three readers consume these files: `wsl.sh --inputs`
(`set -a; . FILE`, `wsl.sh:196-202`), `win.ps1 -Inputs` (KEY=VALUE, one level of
matching quotes stripped, no expansion, `win.ps1:107-126`) and `inputs.Load`. The only
form all three decode to the same bytes is the following, and `inputs.Load` accepts only
this form:

```
# tools/harness-gate/inputs/<name>.env  -- no credentials, no model keys
# Every value is single-quoted; a value never contains a single quote.
DSH_SCENARIO_STORE1_START='dsh-scenario-driver serve --bin {bin} --home {home} --proc {proc}'
DSH_SCENARIO_STORE1_PID='dsh-scenario-driver pid --home {home} --proc {proc}'
...
```

Grammar (line by line, LF or CRLF):

- A blank line, or a line whose first non-space character is `#`, is skipped.
- Every other line must match `^NAME='VALUE'$` exactly, where `NAME` is
  `[A-Z][A-Z0-9_]*` with the `DSH_SCENARIO_` prefix and `VALUE` is any run of printable
  ASCII except `'`.
- Refused (`inputs: <file>:<line>: <reason>`): no leading `export`, no space around
  `=`, no unquoted or double-quoted value, no trailing text after the closing quote
  (sh would read a trailing `# x` as a comment and PowerShell would not), and no
  duplicate name.

Why it decodes identically everywhere:

- In POSIX sh, single quotes suppress every expansion (`$`, backquote, `\`), and the
  whole value is one word, so sourcing assigns it literally and executes nothing.
- `win.ps1` strips the one pair of matching quotes and expands nothing.
- `inputs.Load` strips the same pair.

A value that needs a quote character uses `"` inside the single quotes, which the
templates' own `sh -c` / `cmd /C` expansion then reads.

`TestInputsEncodingRoundTrips` checks the equality three ways for every committed
`*.env` file and a fixture of hostile values (`$HOME`, backquote, `;`, `&&`, `#`,
spaces):

1. `inputs.Load` against the grammar.
2. When `sh` is on PATH, `sh -c 'set -a; . FILE; env -0'`.
3. When `pwsh` is on PATH, the exact parsing loop of `win.ps1`, extracted to
   `lanes/inputs.ps1` and dot-sourced by both `win.ps1` and the test.

When `sh` or `pwsh` is not on the gate host, that comparison is reported as skipped by
name; the grammar check still runs.

| Entity | Fields | Rules |
|---|---|---|
| `inputs.File` | `Path`, `Entries []Entry` | Grammar above; any name `modelKeyRefs` matches is refused |
| `inputs.Entry` | `Name`, `Value`, `Line` | `Value` is the bytes between the quotes, unmodified |

### 4.5 Replay scenario directory (K7, K8)

The `test/replay` layout of sec. 2.1, with two states:

| State | Files present | Producer |
|---|---|---|
| Seed (`toolchain-1/`) | `scenario.json`, `workspace/` (and `workspace.expected/` for a file-changing task) | Committed by hand |
| Recorded | seed plus `session.jsonl` (or `session.vN.jsonl` after N record runs), `log.expected.jsonl`, `requests.expected/NNN.json` | `dsh-replay record` (live) or `refresh` (keyless) |

`scenario.json` is `replay.Scenario` (the former `fixture.Manifest`, schema unchanged):
`profile` (`headless`), `input` (the prompt sent), `recording` (`authored` or `live`;
`toolchain-1/` is `live`, `rehearsal-replay/` is `authored`), `route`, `model`, `os`.
The run report line is `<name> executed` or `<name> skipped (<reason>)`, where `<name>`
is the scenario directory's base name.

### 4.6 Home layout (K15)

```
<home>/
  dsh.db
  run/        reports/   secrets/   config/
  spill/      blobs/v1/names/
  cache/                    (new, 0700 / owner-only ACL)
    request-images/         (new; files 0600)
```

### 4.7 Windows swap mapping (K19, settled `fs1-swap-io-codes` A)

| Windows error during a call | Re-resolution finds | Code returned |
|---|---|---|
| 32, 303, 1920, 1921, 4390, or 5 on a captured reparse point | path now leaves the root | `fs/sandbox-denied` |
| same | a component is missing | `fs/not-found` |
| same | a parent is not a directory | `fs/not-directory` |
| same | the same canonical path, measured under the captured write root `side.dir`, with the same immediate-parent ID (or parent still absent) and the same target ID (or still no target, create case); which write root `rootFor` would pick now is not compared | the unchanged mapping (`fs/permission-denied` or `fs/io`) |
| same | a different canonical path or one no longer within `side.dir`, a different parent ID, a parent or target where none was, or a different target ID | `fs/not-found` |
| same, but no side was recorded for the attempt | -- (not re-resolved) | the unchanged mapping |
| 5 where no recorded side is a reparse point | -- (not transient) | the unchanged mapping |

The table applies to both terminal results of `mutate`: the `default` branch and the
`changed` branch once `maxChanges` is spent. For a move it is applied per side
(`source`, then `destination`), and any swapped side gives `fs/not-found`.

Per-attempt context (in memory only, reset each attempt):
- `attemptRec{pin *pinned; sides [2]side; n int}`, where `pin` is the policy pinned
  when the call started.
- `side{role, path, dir, name string; id ident; recorded bool}`: `dir` is the pinned
  write root, `name` the relative name under it (may contain subdirectories).
- `ident{parent, target objectID; parentExists, exists, reparse bool}`: `parent` is the
  immediate parent `filepath.Dir(name)` opened under the write-root handle, on capture
  and on re-resolution alike.
- `objectID{volume uint64; file [16]byte}` is the `FILE_ID_INFO` of a handle;
  `reparse` comes from `FILE_ATTRIBUTE_TAG_INFO` on the same handle.

### 4.8 Search corpus shape (K18)

`deepseek-harness.shape.json`: `seed`, `files` (22,247), `dirs`, `depthHistogram`,
`fanoutHistogram`, `extensions` (share per extension), `sizeHistogram`, `patterns`
(`{pattern, regex, hitsPerMillionLines}` for the four DH-S-18 probe patterns),
`ignore` (the committed `.gitignore` lines of the original). Generator output is
byte-identical for a given shape and seed (golden hash test).

---

## 5. Interfaces

### 5.1 Go contracts

```go
// internal/host/diag (K10, release)
func Go(ctx *cordis.Context, source string, fn func())

// internal/world/shellexec (K12)
type Resources struct { MemoryBytes int64; Processes int }
func (r Resources) Spec() subprocess.Limits
// shellexec.Limits gains: Resources Resources
// bash.Config, pwsh.Config gain: Resources shellexec.Resources `json:"resources,omitempty"`
// (their existing Limits() methods keep their names and now copy Resources)

// internal/llm/replay (K5)
type Scenario struct { Profile, Input, Recording, Route, Model string; OS []string }
func ReadScenario(dir string) (Scenario, error)

// internal/util/search (K17); public API unchanged:
// Grep and its scheduler (grep.go) keep their signature, workers and result order.
type walkOptions struct { /* existing fields */ readAhead int } // 0 in the reference walk
// source_windows.go: DirSource keeps its exported methods; adds an unexported handle cache.

// internal/world/fs/local (K19); mapErr(err, p) keeps its signature and body
func isSwapTransient(err error, rec *attemptRec) bool // false on every non-Windows system
type objectID struct { volume uint64; file [16]byte } // FILE_ID_INFO of a handle
type ident struct { parent, target objectID; parentExists, exists, reparse bool }
// root: the write-root handle from openRoot(dir); name: rel(dir, p); parent = filepath.Dir(name) under root
func identIn(root *os.Root, name string) (ident, error)
func (r *attemptRec) capture(role string, root *os.Root, path, dir, name string)
func mutate(ctx context.Context, what string, c *pinned, attempt func(*attemptRec) error) error
func classify(err error, what string, rec *attemptRec) error // default and exhausted-changed branches
func classifyWith(err error, what string, rec *attemptRec, reresolve func(side) (ident, error)) error // test seam

// internal/storage/home (K15)
func (l Layout) Cache() string
func (l Layout) CacheRequestImages() string

// tools/harness-gate/inputs (K4, G2)
func Load(path string) (File, error)
func (f File) GitHubEnv(environ []string, w io.Writer) error // G10: skips names set in environ

// tools/harness-gate (K9): signature unchanged, caller unchanged ((*Config).replay)
var ReplayCheck func(ctx context.Context, w io.Writer, bin string) error
func replayCheckAt(root string) func(ctx context.Context, w io.Writer, bin string) error
```

### 5.2 Command-line surface

| Command | Exit codes | Gap |
|---|---|---|
| `dsh headless --replay <dir> [--json]` | 0 ran to the end of the script (and workspace matched `workspace.expected/` when present); 1 `replay/unscripted`, `replay/unconsumed`, a workspace difference or a run failure; 64 bad directory, manifest or flag combination | G3 (K6) |
| `dsh-replay record\|replay\|refresh --bin B --scenario S --home H --workspace W [--route R --model M] [--program P]` | 0, 1 comparison failed, 2 usage | G3 (K7); `--program` sets `llm.claude-code`'s `program` (record only) |
| `claude-standin` (env `STANDIN_FIXTURE`, `STANDIN_RECORD`, ...; the existing stand-in contract) | as the recorded fixture says | G1 (K23), test builds only |
| `dsh headless --attach FILE` (repeatable) | 64 on an unreadable or non-image file | G7 (K16), only if `storage6-image-input` is answered A |
| `dsh-scenario-driver serve\|pid\|create\|resume\|begin\|prompt\|close\|fork\|images\|large\|delete\|delete-begin\|requests\|kill --home H --proc P [--session S] ...` | 0, 1 product refusal, 2 usage | G2 (K3) |
| `go run ./internal/testkit/corpus/cmd/gentree -shape F -out DIR` | 0, 2 | G8 (K18) |
| `harness-gate inputs --file FILE [--github-env]` | 0; 2 on an unreadable or invalid inputs file. Without `--github-env` it prints the decoded names (no values) | G10 (K21), on G2's `inputs` package |
| `harness-gate guarded --inputs FILE` | as today; the build step also builds `dsh-scenario-driver` | G2 (K4) |

### 5.3 Configuration layers

```yaml
# G1: select the Claude Code route in a release build
- insert:
  - {id: claude, name: llm.claude-code, config: {models: ["{model}"]}}
# G3 (used by G6 and G7): the keyless scripted route; G6's test also sets `requests`
- insert:
  - {id: replay, name: llm.replay, config: {scenario: "{scenario}", route: "{route}", model: "{model}", requests: "{requests}"}}
# G6, only under `context2-route-item` A: the CONTEXT-2 scripted Anthropic Messages endpoint
- insert:
  - {id: ds, name: llm.deepseek, config: {baseURL: "{endpoint}", key: "secret://scenario/context2"}}
# G7: storage6-seed/layer.yml
- insert:
  - {id: spill, name: storage.spill}
  - {id: spillpolicy, name: storage.spill.policy}
  - {id: attach, name: storage.attachments}
  # fs.tools is not inserted: it is the seed agent's `standard` preset child (sec. 3.2.7)
# G7 (same file): seed-local removal of the testhook-only shell child, so `standard`
# resolves in a release build; shipped bundles and presets are unchanged
- id: preset.standard
  name: agent.preset
  merge:
    children:
      shellexec.tools: null
# G4: testhook build only
- insert:
  - {id: crash, name: diag.crashtest, config: {failure: "{failure}"}}
```

### 5.4 Workflow job and workflow lint (K20, K21)

The `s17` job is `tools/harness-gate/testdata/s17_job.golden` with one added step,
`Load the committed S17 inputs`. That step comes immediately after `Entry` and before
both signed-in route preflight steps; its exact text is in sec. 3.2.10.
`TestS17JobIsKeylessAndSelfHosted` compares the job block byte for byte with the golden,
and `TestS17InputsLoadBeforeFirstReader` checks the step order statically (sec. 3.2.10).

"The workflow lints" is met by `TestWorkflowsLint` in `tools/harness-gate`. It is a
workflow-aware linter, not a YAML decode:

- **Actions schema, expressions, `needs`, `on:` triggers, runner labels.** The
  test calls the `actionlint` Go library (`github.com/rhysd/actionlint`, MIT) on every
  file under `.github/workflows/`.
  - The library is pinned in `tools/harness-gate/go.mod` as a `tool` line and
    requirement, the same way the module already pins `staticcheck` and `govulncheck`.
    It is fetched through the module cache the gate already uses, so no binary is
    assumed on the gate host.
  - The self-hosted labels (`self-hosted`, `wsl`, `signed-in`, ...) are declared in a
    committed `.github/actionlint.yaml`, so an unknown label is a lint error, not a
    pass.
- **Embedded shell.**
  - Every `run:` script whose shell is bash or sh is parsed with actionlint's
    shellcheck integration when `shellcheck` is on PATH.
  - The script is always parsed with `mvdan.cc/sh/v3/syntax` (pure Go, bash dialect,
    BSD-3-Clause, also pinned in the tools module). A parse error fails the test on
    every host.
  - `pwsh` steps are parsed with `pwsh -NoProfile -Command
    [System.Management.Automation.Language.Parser]::ParseInput(...)` when `pwsh` is on
    PATH, and are otherwise reported as skipped by name.
- **Dispatch-only.** `TestS17JobIsDispatchOnly` asserts two things:
  - the `s17` job's `if:` restricts it to `github.event_name == 'workflow_dispatch'`;
  - no `push`, `pull_request` or `schedule` trigger can reach the job.

Adding the two module requirements is a dependency change to the tools module. Its
policy (license, newest release verified on the go1.27.4 floor) is the one the
`go.mod` comments already state. If the owner refuses new tool dependencies, the
fallback is question `workflow-lint-tool`.

---

## 6. Sequence flows

### 6.1 G1 -- a release session on the Claude Code route

```
operator        dsh (release)        boot/profile        llm.claude-code       subprocess     claude
   |  --layer claude.yml  |                 |                    |                 |            |
   |--------------------->| load profile    |                    |                 |            |
   |                      |---------------->| insert item        |                 |            |
   |                      |                 |------------------->| policy.New(UnconfinedHelpers)  |
   |                      |                 |                    | claudecode.Route(cfg)          |
   |                      |                 |                    | rt.Register(route) (effect)    |
   |  prompt              |                 |                    |                 |            |
   |--------------------->| session turn -> llm.runtime -> route "claude-code"      |            |
   |                      |                                      |-- Start(plan) ->|-- spawn -->|
   |                      |<------------- streamed events ------------------------------------- |
```

### 6.2 G2 -- STORE-6 deletion through the driver

```
scenario test   sh/cmd         dsh-scenario-driver              dsh --profile sdk     home on disk
                               (serve a | verb process)         (child of serve)      (dsh.db, blobs/, spill/)
   | START a      |                 |                                |                     |
   |------------->| driver serve -->| sdk.Start(child) ------------->| opens store         |
   | CREATE a     |                 |                                |                     |
   |------------->| driver create ->| (loopback) prompt "hello" ---->| text turn           |
   |              |                 |   (llm.replay script, no tool) |-- session + events ->|
   |              |                 | (loopback) close ------------->| releases session    |
   |              |                 | verb process, own store handle:                      |
   |              |                 |   attachments.New(blobs).Save x2 ------------------->| blobs/v1/names/...
   |              |                 |   spill/local.New(layout).Create x1 ---------------->| spill/<id>
   |              |                 |   sqlite writer: image-part + spilled tool/result -->| events rows
   |<-- session=<id> ---------------|                                |                     |
   | FORK         | driver fork ---------------------------------------------------------->| Fork(id)
   | IMAGES       | driver images -------------------------------------------------------->| list blob paths
   | DELETE       | driver delete (session already closed) ------------------------------->| Delete(id)
   | DELETE_BEGIN | driver delete-begin (worker) --- chunk=1 ----------------------------->| WithDeleteChunk
   | KILL         | driver kill (worker pid) -> hard kill                                 |
   | (test) check no rows, no blobs, no spill files remain after restart ---------------->|
```
No model turn creates an image or a spill file: the only turn is plain text, and the
attachment, spill and event writes are the driver's own (sec. 3.2.2).

### 6.3 G3 -- TOOLCHAIN-1 record then keyless replay

```
scenario test        dsh-replay           dsh (release)             claude (signed in, S17)
  | copy toolchain-1 to {scenario}            |                     or claude-standin (stage test)
  | RECORD ---------->| layer llm.claude-code |                          |
  |                   |   {program: P or ""}  |                          |
  |                   |---------------------->| turn ------------------->|
  |                   |<-- export ------------|                          |
  |                   | normalise, write session.jsonl, oracles (tmp, rename)
  |<- "<name> executed"
  | (sign out, clear keys)
  | REPLAY ---------->| layer llm.replay ---->| turn (scripted) -- no network
  |<- "<name> executed" and workspace == workspace.expected
```
The stage test runs this flow with `--program <claude-standin>` (K23) on a release
`dsh`; the signed-in column is the operator's later S17 run.

TOOLCHAIN-2 replay clause: `harness-gate rehearse --root R` -> `runRehearse` (`main.go:237`; G3 adds the assignment) sets
`ReplayCheck = replayCheckAt(R)` (the repository root) -> `(*Config).replay` picks the
one artifact matching the host GOOS/GOARCH (the other cross-compiled targets are built,
not executed) -> `ReplayCheck(ctx, w, bin)` runs `bin headless --replay
R/src/harness/internal/testkit/scenarios/testdata/rehearsal-replay` (K8, committed by G3;
the same path as `toolchain_rehearsal_scenario_test.go:29`) in a signed-out environment
-> exit 0 -> clause `passed`; exit 1 -> `failed` with the reason line.

### 6.4 G4 -- HOST-4 panic leg

```
dsh (testhook build) boot           diag.crashtest           diag.Go goroutine        diag.Path
   | construct item (failure=panic)   |                          |                        |
   |--------------------------------->| diag.Go(ctx, "crash", f) |                        |
   |                                  |------------------------->| panic(...)             |
   |                                  |                          | recover -> Fatal(src, err)
   |                                  |                          |----------------------->| write report-*.txt (0600)
   |<----------- fatal stop, exit non-zero, stderr names the report -------------------- |
```
Load leg: construct returns an error, boot's existing path calls `Fatal`. Fault leg: as
panic with `debug.SetPanicOnFault(true)` and an unmapped read. Twelve-failure leg:
twelve load runs, `MaxReports` keeps ten.

### 6.5 G5 -- bash call with limits

```
model -> tools.bash(cmd) -> Executor.Start(Spec{..., Limits: e.limits.Resources.Spec()})
      (bash.Config.Resources -> Config.Limits() -> shellexec.Limits.Resources)
      -> subprocess: owner rung chosen (job-object | control-group | process-group)
      -> tree ends -> Result{..., Owner: p.Owner(), Limits: p.Limits()} -> model text
```

### 6.6 G6 -- instruction files reach the request

```
G6 stage test (release dsh, keyless):
session start -> context.instructions (preset child) -> instructions.Start(owner, opts)
  -> Discover(user chain, then workdir root .. cwd; Config.Candidates AGENTS.md, CLAUDE.md)
  -> request.Pipeline contributor: "<instructions>\n" ...
  -> llm.replay (G3; config.requests = <tmp>/requests) -> writes 000.json, answers turn 1
test edits AGENTS.md -> watch event -> Reconciler re-reads
  -> turn 2 request carries the new text -> llm.replay writes 001.json
test asserts 000.json has the first text and 001.json the edited text
```
CONTEXT-2 (operator, later; only if `context2-route-item` is answered A): the same
pipeline, with `llm.deepseek` (baseURL `{endpoint}`) sending `POST {endpoint}/v1/messages`
to the scenario's `startScriptedModel`. That scenario is not run in this story (M2-DEC-1).

### 6.7 G7 -- STORAGE-6 seed (settled `storage6-seed-path` A)

```
DSH_SCENARIO_STORAGE6_SEED:
dsh --home H --layer storage6-seed/layer.yml headless --replay storage6-seed/ [--attach pixel.png]
  boot: storage.spill (spill/local.New: spill/ private? else spill/not-private, only it fails)
        storage.spill.policy, storage.attachments (layer), llm.replay (G3)
        on G6's bootable session.views -> session.workdir, fs.local, fs.ops, sandbox.policy
  agent (standard preset, shellexec.tools nulled by the seed layer -> usable revision)
        -> fs.tools child: spill.Key.Lookup finds storage.spill
  input (+ image, per storage6-image-input) -> storage.attachments.Save -> blobs/v1/names/...
  request built -> image copied -> cache/request-images/<hash> (0600)
  scripted turn: tool call read(big.txt) -> fs.tools read over limit
       -> spill.Save -> spill/<id> ; tool/result event cites spill:<id>
  scripted final text -> exit 0
scenario then checks modes / ACLs of each directory and file (operator, later)
```
No bash tool and no shell executor is involved; the shell items stay testhook-only.

### 6.8 G8 -- first-250 search: existing pipeline, faster source and walker

```
walker (sorted, ignores; K17b read-ahead of the next R=8 subdirectory listings)
   |  ReadDir via DirSource (K17a on Windows: parent from handle cache, open final component)
   |--(file, seq)--> jobs chan --> GOMAXPROCS workers (existing grep.go)
                                     | DirSource.Open (K17a handle cache) + scan
                                     v
                   ordered chan (depth 2*workers, existing) -> released in walk order to Visitor
                                     | matches == MaxMatches -> CutMatches, cancel walker,
                                     | workers and read-ahead (existing ctx path)
```
Only the two boxes marked K17a/K17b change; the scheduler, its ordering and its
cancellation are `grep.go` as it is today.

### 6.9 G9 -- link swap during a write (Windows)

```
fs.ops.Write(p) -> c := pin(pol) -> mutate(ctx, p, c, attempt)
  attempt k: rec reset {pin: c} -> openRoot(dir) -> rec.capture("target", root, p, dir, name)
       identIn(root, name): parent = Dir(name) under the write root; records parent ID,
       target ID, reparse flag (or exists=false for a create); re-captured after mkdirAll
  -> CreateFile -> ERROR_SHARING_VIOLATION (swap in progress)
  -> rooted(): busy -> changed{err} -> retry (budget 64, as today)
  ... budget spent, or an error that is not `changed`:
  -> classify(err, p, rec): isSwapTransient(err, rec) && some side recorded
     -> per side: q = resolve(side.path); fence(q) and rec.pin.rootFor(q) != "" (check only);
        identIn(openRoot(side.dir), rel(side.dir, q))  (captured root, same boundary)
       -> now escapes                          -> fs/sandbox-denied
       -> component missing                    -> fs/not-found
       -> parent not a directory               -> fs/not-directory
       -> same path, parent ID, target ID      -> mapErr(err, p) unchanged (stable path)
       -> path, parent or target differs       -> fs/not-found (swapped)
```
A move captures `source` and `destination` sides in the same attempt and classifies
each.

### 6.10 G10 -- dispatched S17 run (operator, later)

```
operator dispatch stage=DH-S-17 -> s17 job on self-hosted signed-in WSL runner
  -> harness-gate entry
  -> harness-gate inputs --file tools/harness-gate/inputs/s17.env --github-env
       -> inputs.Load -> $GITHUB_ENV (NAME<<DELIM; names already set by the runner kept)
  -> signed-in route preflights (read PREFLIGHT_LAYER, PREFLIGHT_PROMPT, *_MODEL)
  -> require -> preflight (count)
  -> harness-gate scenarios --stage DH-S-17 (unchanged; go test -tags scenario, need() reads env)
```
In this story only the static proofs of this flow run (`TestS17JobIsKeylessAndSelfHosted`,
`TestS17InputsLoadBeforeFirstReader`, `TestWorkflowsLint`, `TestS17JobIsDispatchOnly`).

---

## 7. Invariants

| Id | Invariant | Checked by |
|---|---|---|
| INV-G1 | No shipped profile or preset mounts `llm.claude-code`, `llm.replay`, `llm.deepseek` (if built), `storage.attachments`, `storage.spill` or `storage.spill.policy`; a default `dsh` sends nothing off the machine. `fs.tools` is deliberately not in this list: it is a declared child of the shipped `standard` preset (DH-D-BUNDLE-5), local-only, and is covered as preset-mounted, not by an `optional.yml` row | `profile.Coverage` and a test resolving every shipped profile; `TestReleaseStandardPresetChildren` (G7) |
| INV-G2 | `claudecode.RouteID` is the only unconfined helper kind compiled into a release item | test over the release catalogue's resolvers; policy-text gate |
| INV-G3 | `diag.crashtest` and `dsh-scenario-driver` are absent from a build without `testhook` | release catalogue golden; `go list -deps` test on `cmd/dsh` |
| INV-G4 | `--replay` never reaches a live route: the inserted layer names only `llm.replay` | `headless` unit test |
| INV-G9 | Every committed inputs file decodes to the same bytes under `inputs.Load`, `set -a; . FILE` and the `win.ps1` parser | `TestInputsEncodingRoundTrips` |
| INV-G5 | The changed source and walker return the same files, lines and order as the current code path (`os.Root` source, no read-ahead) for every pattern and limit | differential test over the generated corpus and the existing search contract tests |
| INV-G6 | The swap classifier never rewrites an error when re-resolution, measured under the write root the attempt captured under (never a freshly chosen one), finds the same canonical path, the same parent ID and the same target state (same target ID, or still absent for a create) as the attempt recorded (stable path), and never rewrites when no identity was recorded | `fs/local` unit tests through `classifyWith` with an injected error and unchanged identities, including `TestClassifyMoveOverlappingRootsStable` |
| INV-G7 | No committed inputs file contains a credential or model-key name | `modelKeyRefs` over `tools/harness-gate/inputs/*.env` |
| INV-G8 | No stage writes under `docs/stories/harness-DSH-M2/evidence/` or changes built-through | review checklist; trace gate unchanged |

---

## Test & Environment Contract

The gate host has **no docker and no pre-provisioned services**. Every stage criterion
below is proven by tests that run in this worktree under `harness-gate` (default gates)
with only these gate-local resources, all supplied by the host the gate runs on:

| Gate-local resource | What it is | How the gate provides it |
|---|---|---|
| `service:filesystem` | `t.TempDir()` trees, homes and workspaces | the OS temp directory of the gate process |
| `service:os-process` | child processes the test starts (a built `dsh`, the driver, a stand-in `claude`) | `os/exec` through `world/subprocess` or `testkit/launcher`; binaries built by the test with the gate's Go toolchain |
| `service:go-toolchain` | `go build` of `cmd/dsh` and the test programs, with or without tags | the toolchain the gate already runs on (`GOWORK=off`, Go 1.27.4) |
| `service:sqlite` | the embedded SQLite store of a home | compiled into the product (no extension beyond the bundled build); a temp `dsh.db` |
| `service:loopback-http` | the driver's `127.0.0.1:0` API and a stand-in client | `net.Listen` on loopback in the test |

No criterion of this story uses a provided service (`service:model-route-claude-code`,
`service:windows-host`, `service:git-and-editor`) or `lab`: those are the venues of the
later operator runs (guarded, S17, S18, lanes), which pins 1 and 2 put outside
acceptance.

**Acceptance of every stage is exactly two things.** First, the tests below as they
run on the gate host's OS in this worktree. Second, the existing harness-gate gates
on the changed packages; these include the cross-compile gate and `vet`'s per-OS
build, which compile the other OS's files on every host. Where a criterion has an OS
half that the gate host's OS cannot execute, that half is compiled by the gate and runs
later on the operators' lanes, outside the iteration. That later run is
**informational and never blocks, defers or fails a stage**. This worktree's host is
Windows (NTFS), so the Windows halves run here.

| Area | Criterion | Proof strategy | Dependency and how the gate provides it |
|---|---|---|---|
| G1 | Release catalogue lists `llm.claude-code`; testhook-only items absent | `golden` (`catalog.golden`, regenerated with `-update` and reviewed) | none beyond `go test` |
| G1 | Layer inserting `llm.claude-code` registers route `claude-code`; a turn is answered through the stand-in client; only `claude-code` is unconfined | `in-process` plus `service:os-process` + `service:go-toolchain` | `claude-standin` (K23) built by the test; the layer sets `config.program` to its path; no signed-in client |
| G1 | No shipped profile mounts it | `in-process` | profile resolution over the embedded bundles |
| G2 | Every STORE-1, STORE-2, STORE-6 and FS-3 input the scenario tests read has a template in `guarded-dh-s-16.env`, and each template's first word is `dsh-scenario-driver` (or, for `FS3_EDITOR`, a committed editor script) | `service:filesystem` (reads the scenario sources and the committed env file) | `guarded.Inputs` over the scenario sources plus `inputs.Load` (K4, G2's own package; no other gap's code) |
| G2 | The driver's verbs work: serve/pid/create/resume/fork/images/large/delete/delete-begin/kill against a real `dsh --profile sdk` on a temp home with `llm.replay`; STORE-6 seeding writes one attachment and one spill file through the driver's own `storage/attachments` / `storage/spill/local` wiring | `service:os-process` + `service:sqlite` + `service:loopback-http` + `service:go-toolchain` | the test builds `dsh` (`-tags testhook`) and the driver (`-tags testhook,e2e`) into a temp dir; no G7 code |
| G2 | Templates expand and run through the gate host's shell (`cmd /C` here; `sh -c` on a Linux host) | `service:os-process` | the gate host's own shell; the other shell's half is compiled by the gate and runs later on a lane, non-blocking |
| G2 | `inputs` grammar: quoting, escapes and rejection of unquoted values | `in-process` (pure decoder over byte strings) | none |
| G2 | `guarded-dh-s-16.env` and the encoding fixture decode identically under `inputs.Load`, `sh` and the `win.ps1` parser | `service:filesystem` + `service:os-process` | `TestInputsEncodingRoundTrips`; `sh`/`pwsh` comparisons run when on PATH, else reported skipped by name; the grammar check always runs |
| G2 | STORE-2 legs (signed-in `claude-code`) | out of story: operator guarded run | -- |
| G3 | `llm.replay` in release catalogue; not mounted by shipped profiles | `golden` + `in-process` | catalogue golden |
| G3 | `dsh headless --replay` runs `rehearsal-replay` keyless and exits 0; a scenario with an extra recorded turn fails `replay/unconsumed`, a truncated one fails `replay/unscripted`, an edited `workspace.expected/` fails the workspace comparison (all exit 1); bad flags or a manifest with an unknown field exit 64 | `service:os-process` + `service:go-toolchain` + `service:filesystem` | release `dsh` built by the test with no tags, `HOME`/client homes pointed at empty temp dirs |
| G3 | `replay.Scenario` decodes every committed `scenario.json` exactly as `fixture.Manifest` did | `golden` (the committed manifests) + `service:filesystem` | existing `fixture` tests rerun against the alias |
| G3 | Committed `rehearsal-replay` oracles stay as committed | `golden` (the directory's own expected files) | `test/replay` runner, `replay` tag, keyless |
| G3 | `dsh-replay record` on a release `dsh` (no tags) writes `session.jsonl`, renames only after comparison, prints the report line | `service:os-process` + `service:go-toolchain` + `service:filesystem` | the test builds release `dsh` and `claude-standin` (K23, G1); `record --program <claude-standin>` with `STANDIN_FIXTURE=claudecode/testdata/text.jsonl`; the production `llm.claude-code` item is the route, no testhook item, no live model |
| G3 | `ReplayCheck` turns the TOOLCHAIN-2 clause from OPEN to passed/failed with its signature `func(ctx, io.Writer, bin)` unchanged, executing only the host-matching artifact | `in-process` (`replayCheckAt` against a fake bin) + `service:go-toolchain` (rehearse test that already builds the six targets and runs the host one) | existing rehearse tests |
| G3 | Live record on a signed-in client | out of story: S17 operator run | -- |
| G4 | `diag.crashtest` compiled only with `testhook` | `golden` (release catalogue lacks it) + `in-process` (`go list -deps` check) | `service:go-toolchain` |
| G4 | `diag.Go` recovers a panic and a fault into `Fatal`: report written owner-only, named on stderr, non-zero exit | `in-process` (helper with a fake stop) + `service:os-process` (built testhook `dsh` with each `failure`) | temp home |
| G4 | Twelve load failures keep ten reports | `service:os-process` | twelve runs of the built binary on one temp home |
| G5 | Result carries `owner` and `limits`; text has `owner:` and `limits:` lines; `Config.Resources` reaches `subprocess.Spec.Limits` | `in-process` | executor tests with the existing fake process, asserting the `Spec` the fake receives |
| G5 | Real owner rung and limit state on the gate host's OS (job object on this Windows host; control group or process group on a Linux host) | `service:os-process` | the gate host's own OS; when the host has no delegated control group the expected state is `unavailable` / rung `process-group`, asserted, not skipped; the other OS's run happens later on a lane, non-blocking |
| G6 | Release catalogue lists `context.instructions`, `session.views` and (from G3) `llm.replay`; the standard preset gains `context.instructions` as a child and mounts no model item | `golden` (catalogue) + `in-process` (preset resolution) | catalogue golden, preset tests; INV-G1 test |
| G6 | Only if `context2-route-item` is answered A: the catalogue lists `llm.deepseek`, an explicit `--layer` inserting it registers its route, and no shipped profile or preset mounts it | `golden` + `in-process` | catalogue golden; layer registration test; INV-G1 test |
| G6 | A release `dsh` with an `AGENTS.md` in the workdir sends `<instructions>` content in the request; an edit is seen on the next request | `service:os-process` + `service:filesystem` + `service:go-toolchain` | release `dsh` with an `llm.replay` layer (G3) whose `requests` directory is a temp dir, plus the test-local `preset.standard` null merge of `shellexec.tools` and `fs.tools` (sec. 3.2.6); the test asserts the `standard` revision is usable, then `000.json` and `001.json`; keyless, no network |
| G7 | `cache/` and `cache/request-images/` created private by `home.Ensure` | `service:filesystem` | temp home; on this Windows host the owner-only ACL is asserted; POSIX modes are asserted on a Linux host and run later on a lane, non-blocking |
| G7 | Scoped spill refusal: a group-writable `spill/` fails only `storage.spill` (and items needing it) with `spill/not-private`; `home.Check` no longer refuses the whole home for it; other items and a session without spill still start | `service:filesystem` + `in-process` (boot with a stub catalogue) | temp home with a widened `spill/` |
| G7 | Seed path (`--layer storage6-seed/layer.yml headless --replay storage6-seed`, run on a binary built from a tree with G6's bootable workdir): the run's `standard` revision is usable, not `Broken` (the layer nulls `shellexec.tools`), the agent's tool list holds `read`, the scripted `read big.txt` executes and stores one spill file cited by one `tool/result` event, and one attachment is stored; the image leg asserts one request image | `service:os-process` + `service:sqlite` + `service:filesystem` + `service:go-toolchain` | release `dsh` built by the test; the image leg is built only after `storage6-image-input` is answered |
| G7 | Release preset resolution: against the release catalogue, the shipped `standard` resolves `persona` and `fs.tools` with exactly one issue (`children.shellexec.tools`, unknown component) and is `Broken`, i.e. shipped defaults unchanged; the same set with the seed `layer.yml` merge applied resolves with no issue and installs as usable; `CheckCoverage` passes with `fs.tools` preset-mounted and no `optional.yml` row for it, and with one row each for the three storage items | `in-process` (embedded presets, the committed seed layer and `optional.yml` against the `builtin` release catalogue, through `resolveAll`/`Registry`) | `TestReleaseStandardPresetChildren`, `TestStorage6SeedLayerMakesStandardUsable`, existing coverage test |
| G7 | `fs.tools` with no `spill.Key` provider mounts and `read` over limit returns today's no-reference footer; with `storage.spill` mounted first, the footer cites a spill file | `in-process` + `service:filesystem` (temp home and workspace) | `fs/tools` component tests |
| G8 | Source and walker equivalence logic (merge of read-ahead listings, handle-cache eviction) | `in-process` (fake `DirSource` in memory) | none |
| G8 | Changed source and walker output identical to the current code path (`os.Root` source, no read-ahead) over the generated corpus and the existing contract cases | `golden` (reference output hash per pattern, committed) + `service:filesystem` | generated corpus written to `t.TempDir()` |
| G8 | First 250 matches within 3 s on the generated 22,247-file tree | `service:filesystem` (`TestBudgetDirSourceFirstMatches`, run by the existing `budget` gate uninstrumented) | the gate host's filesystem: this worktree's host is Windows/NTFS, so the budget is proven here. Linux no-regression is the same test comparing ns/op with the committed Linux baseline whenever the gate runs on Linux; that comparison is non-blocking for this stage |
| G8 | Generator is deterministic | `golden` (tree hash for the committed shape and seed) + `service:filesystem` | the generator writes the tree to `t.TempDir()`, the test hashes it |
| G9 | Swap-transient errors map into the allowed set by the four rules of sec. 3.2.9, on both terminal branches: the default branch and the exhausted `changed` budget (`TestMutateClassifiesExhaustedChanges`: 64 `changed{Errno(32)}` then classified, not `fs/io`); each `moveAt` side (`source`, `destination`) is classified against its own record, measured under the move's captured common root (a stable move of `W/sub/file` to `W/other` with write roots `W` and `W/sub` keeps the original code, `TestClassifyMoveOverlappingRootsStable`), with `rec.pin.rootFor` used only as the sandbox check; errno 5 is transient only with a recorded `reparse` side; same-identity re-resolution keeps the original code; no recorded side keeps the original code; non-Windows unchanged | `in-process` (`classifyWith` with injected errors and identities, all OSes via the build-tag split) | none |
| G9 | `identIn` returns stable parent and target IDs and the `reparse` flag for an unchanged path, a different ID after a swap, and `exists=false` for a missing target; for a nested `sub/deeper/file` the capture and the re-resolution read the same `sub/deeper` parent and an unswapped path keeps the original code (`TestClassifyNestedStablePathKeepsCode`), while a junction swap of `sub` gives `fs/not-found` | `service:filesystem` on this Windows host | the gate host's NTFS temp dir; compiled elsewhere by `vet` |
| G9 | Real link-swap loop on NTFS | `service:filesystem` on this Windows host (existing `fs/local` swap stress test, extended to assert codes) | the gate host's NTFS temp dir; the FS-1 scenario run itself is out of story |
| G10 | `s17` job equals `s17_job.golden`; dispatch-only; keyless; the workflow lints (Actions schema, expressions, needs, runner labels, embedded shell) | `golden` + `service:filesystem` (reads `.github/workflows/*.yml`) + `service:go-toolchain` | `TestS17JobIsKeylessAndSelfHosted`, `TestS17JobIsDispatchOnly`, `TestWorkflowsLint` (actionlint and `mvdan.cc/sh` Go libraries pinned in `tools/harness-gate/go.mod`, fetched by `service:go-toolchain` through the module cache), `modelKeyRefs` |
| G10 | `s17.env` holds every input the preflight steps and `require --stage DH-S-17 --inputs` need, no extras, no credentials; the inputs step precedes every reader | `service:filesystem` (reads `s17.env`, the workflow and the scenario sources) | `TestS17InputsLoadBeforeFirstReader` over `guarded.Inputs` and `variants.InputsFor` |
| G10 | Each `s17.env` value has the shape its actual reader consumes (sec. 3.2.10 reader-kind table): `layer-text` values (read by `need` then `writeLayer`, e.g. `PREFLIGHT_LAYER`) parse as YAML after `{route}` expansion; `layer-file` values (read by `layerInput`, i.e. `os.ReadFile(need(...))`, e.g. `SDK1_LAYER`) are committed repository paths under `tools/harness-gate/inputs/s17/` whose contents parse as YAML; `text` values are non-empty and not a path; `ident` values match their pattern; the reader kind is derived from the scenario sources by AST and a name read by two kinds fails | `service:filesystem` | `TestS17InputsValueShapes` |
| G10 | `harness-gate inputs --github-env` writes `NAME<<DELIM` entries and keeps runner-set names | `in-process` (encoder over a buffer) + `service:filesystem` (a temp `GITHUB_ENV` file) | unit tests |
| G10 | The job's real run | out of story: operator dispatch on the signed-in runner | -- |

Downstream documents (implementation-plan, e2e-scenarios) must keep these strategies:
no row may be re-planned as a live service, a lane invocation or a lab step.

---

## 8. Risks, open questions and inconsistencies

### 8.1 Risks

| Id | Risk | Mitigation |
|---|---|---|
| R-1 | G1 puts an unconfined helper exemption into release code | Compiled-in only for `claudecode.RouteID`; INV-G1 keeps it unmounted by default; policy-text gate unaffected because no policy text changes |
| R-2 | Moving `llm.replay` to release (G3) widens the release surface | It reads only a scenario directory the operator names and contacts nothing; unmounted by default (INV-G1) |
| R-3 | The driver reaches the store directly, bypassing the host for fork and delete | Store-level leases and `session/owned` still apply; the driver is test-only (`testhook,e2e`); settled `store-driver-channel` A |
| R-4 | `diag.Go` adopted only by the crash component | Product goroutines keep crashing to `run/crash.txt`; adoption is follow-up work, recorded in the area doc |
| R-5 | S17 also needs a Copilot route in release | Not one of the ten gaps; S17's `copilot-cli` legs stay recorded per M2-DEC-4 |
| R-6 | The K17b read-ahead and the K17a handle cache raise memory and handle use on huge trees | Read-ahead bounded at `R=8` listings and the handle cache at a fixed LRU size, both released on walk cancel; `TestBudget` memory-limited rerun (`corpus.MemoryLimit`) |
| R-7 | The Windows classifier hides a real permission bug | It rewrites only when re-resolution fails or finds a different volume/file ID (INV-G6) |
| R-8 | New tool-module dependencies (actionlint, `mvdan.cc/sh`) for the workflow lint | Pinned under the tools module's existing policy; question `workflow-lint-tool` |
| R-9 | G7 adds three release storage items and moves `fs.tools` to release; G6 adds `context.instructions` to the standard preset, widening the release surface | The three storage items are mounted by no shipped profile (INV-G1); `fs.tools` was already declared by the standard preset and is local-only, and without `storage.spill` its `read` is today's; `context.instructions` reads only files under the user chain and the workdir; each addition is a separately revertible row (sec. 8.4) |
| R-10 | The shipped `standard` preset is `Broken` in a release build (its `shellexec.tools` child is testhook-only, `registry.go:213-243`), so a default release session mounts none of its children, including G6's `context.instructions` and G7's `fs.tools` | Pre-existing and not one of the ten gaps; G6 and G7 proofs use a test- or seed-local `preset.standard` null merge and assert the revision is usable; `TestReleaseStandardPresetChildren` pins today's single issue so any change is visible. Making the shell tools release-capable is follow-up work for the owner |

### 8.2 Decisions: settled and open

**Settled by operator answer (iteration 3). These are contracts; no stage offers an
alternative branch.**

| Id | Gap | Settled contract |
|---|---|---|
| `toolchain2-replay-form` | G3 | `dsh headless --replay <dir>` (K6) inserts an `llm.replay` layer; `ReplayCheck` runs it |
| `replay-item-owner` | G3, G6, G7 | G3 moves `llm.replay` into the release catalogue; G6 and G7 depend on G3 |
| `host4-crash-boundary` | G4 | `diag.crashtest` behind `testhook`; HOST-4 legs run on the testhook build of the same commit |
| `exec-owner-vocabulary` | G5 | `owner.kind` is `job-object`, `cgroup` or `process-group` |
| `exec-limits-source` | G5 | limits come from `bash.Config` only (operator configuration) |
| `store-driver-channel` | G2 | SDK stdio for turns plus direct store operations in the driver |
| `context2-workdir-scope` | G6 | G6 also boots `session.views` and mounts `session.workdir`, `fs.local`, `fs.ops`, `sandbox.policy` |
| `s18-storage6-cache-dir` | G7 | `home.Ensure` creates `cache/` and `cache/request-images/` private now |
| `s18-storage6-spill-refusal` | G7 | a group-writable `spill/` fails only the spill store and items needing it; `home.Check` changes |
| `storage6-seed-path` | G7 | a committed `dsh headless --replay` seed scenario under `test/replay/testdata/storage6-seed/` |
| `fs1-swap-io-codes` | G9 | the product maps Windows swap errors by re-resolving the path (sec. 3.2.9) |

**Open (structured in the Iteration Summary). The affected part is not built until
answered; the rest of the stage proceeds.**

| Id | Gap | What waits on it |
|---|---|---|
| `context2-route-item` | G6 | K22 only (the CONTEXT-2 scenario's route). G6's keyless proof uses `llm.replay` and does not wait |
| `workflow-lint-tool` | G10 | the embedded-shell half of `TestWorkflowsLint` |
| `storage6-image-input` | G7 | the request-image leg of the seed scenario (attachment input form) |

### 8.3 Inconsistencies noticed

1. Resolved: the recorded `s18-rehearsal-replay` answer (layer-based replay) and this
   story's `--replay` flag agree after `toolchain2-replay-form` A: the flag inserts the
   layer.
2. Resolved: S18 rows run on rehearsal binaries, but HOST-4's crash legs run on the
   testhook build of the same commit (`host4-crash-boundary` A).
3. `testdata/s17_job.golden` predates the inputs file; G10 updates it by one step
   (`Load the committed S17 inputs`, after `Entry`).
4. `guardedrun.go:276-279` builds with `-tags testhook` for `llm.replay`; after G3 that
   reason no longer holds, but the guarded build must stay tagged for the stand-in routes
   and `diag.crashtest`. The comment is updated by G3, not the build arguments.
5. Sibling docs did not exist at the time of writing; nothing to reconcile yet.
6. The story brief says "no gap depends on another unless stated". This document states
   five dependencies: G3 on G1, G6 on G3, G7 on G3 (all through `replay-item-owner` and
   the record route), G7 on G6 (the bootable filesystem topology of
   `context2-workdir-scope`), and G10 on G2 (the shared `inputs` package). Downstream
   stage ordering must honor them.

### 8.4 Rollback and compatibility

Every stage lands as one commit (or one squash) that a plain `git revert` undoes. No
stage migrates stored data, so no rollback needs a data step.

| Gap | What changes | Compatibility while shipped | Rollback |
|---|---|---|---|
| G1 | release `llm.claude-code` item, catalogue row, K23 stand-in | additive: unmounted by default; existing layers that named it under `testhook` keep working | revert the commit; regenerate `catalog.golden`; the `claudecode` tests keep their fixtures because K23 reads the same `testdata/*.jsonl` |
| G2 | test-only driver, `inputs` package, `guarded-dh-s-16.env` | test-only binary (`testhook,e2e`); the env file is data | revert; the guarded STORE rows return to OPEN, which is their state today |
| G3 | `llm.replay` moved to release, `--replay`, `dsh-replay`, `replay.Scenario` | `fixture.Manifest` stays as a type alias, so old callers compile; committed replay directories are data only; `testhook.go` keeps building | revert; `llm.replay` returns to `testhook.go`; G6 and G7 must be reverted first (they depend on it) |
| G4 | `diag.crashtest` (testhook), `diag.Go` | release binaries unchanged (INV-G3) | revert |
| G5 | `Resources` field on `bash.Config`; `owner`/`limits` result fields | additive JSON fields: readers that ignore unknown fields are unaffected; an absent `Resources` means no limits, as today | revert; the result loses the two fields |
| G6 | `context.instructions` preset child, `session.views` and workdir items, optional K22 | an existing home and config keep working; a workdir without `AGENTS.md` produces no `<instructions>` block | remove the preset child row (one-line edit) to disable without reverting the code; full revert regenerates the golden; G7 must be reverted first (it depends on G6's workdir topology) |
| G7 | `cache/` dirs, scoped spill check, three optional storage items, `fs.tools` moved to release (resolving the standard preset's declared child), optional `spill.Key` lookup, seed scenario | an older binary ignores `cache/`; a newer binary on an older home creates it in `Ensure`; the scoped check refuses less than today, never more; with no `storage.spill`, `fs.tools` `read` behaves as today | revert restores the whole-home `home.Check` refusal and returns `fstools.Item()` to `testhook.go` (the release standard preset's `fs.tools` child is then unknown again, as today); leftover `cache/` dirs are harmless and private |
| G8 | Windows `DirSource`, walker read-ahead | output identical to today (INV-G5); `os.Root` path stays reachable | `source_windows.go` sits behind a build tag: deleting it (or reverting) restores the reference source; read-ahead `R=0` disables K17b |
| G9 | `identIn`, `attemptRec`, `classify` on both terminal branches | `mapErr` keeps its signature and body; with no recorded side `classify` returns `mapErr`'s result | revert, or make `classify` return `mapErr(err, p)` unconditionally |
| G10 | `s17` job, `s17.env`, `inputs --github-env`, workflow lint | dispatch-only job: no push or PR run changes | revert; the job and golden go together |
