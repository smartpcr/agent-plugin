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
| G6 CONTEXT-2 wiring | DH-S-18.md:352-354 | `context/instructions` has no non-test importer and no catalogue item; no route a layer can register on the scripted endpoint; `session.workdir` and its C-3 peers wait on `session.views` | `context.instructions` item, standard-preset child, catalogue golden update, the `session.views` item that lets the C-3 members mount | A release `dsh` loads `AGENTS.md` files into the model request, with tests |
| G7 STORAGE-6 seed and cache | DH-S-18.md:355-357, questions :379-381 | No dsh path writes an attachment or a spill file; no `cache/` in `home.Layout`; `home.Check` refuses the whole home on a group-writable `spill/` | Per the answers to `s18-storage6-cache-dir`, `s18-storage6-spill-refusal` and `storage6-seed-path` | STORAGE-6 has a seed path and a `cache/` layout matching areas/storage.md, with tests |
| G8 RIPGREP-1 Windows speed-up | DH-S-18.md:312 (`ripgrep1-windows-budget`: 3 s budget stays) | `search.DirSource` walks serially through `os.Root`; Windows NTFS takes 5-19 s to the first 250 matches | A parallel, order-preserving scan in `util/search` with a Windows directory-handle source, and a reproducible corpus benchmark | `TestBudgetDirSourceFirstMatches` meets 3 s on NTFS on a generated 22,247-file corpus, results equal the serial reference, Linux does not regress |
| G9 FS-1 refusal codes | DH-S-18.md:284-285; DH-S-12.md:216-217 (`fs1-swap-io-codes`, unanswered) | Windows returns `fs/io` (2-5 per 1,000) and once `fs/permission-denied` during a link swap | Per the answer to `fs1-swap-io-codes` (default: a Windows re-resolve classifier in `world/fs/local`) | Windows swap refusals map into `fs/sandbox-denied`, `fs/not-found`, `fs/not-directory`, with tests |
| G10 s17 job and committed inputs | DH-S-17.md:187, :109, :140 | `harness-scenarios.yml` has no `s17` job although `tools/harness-gate/testdata/s17_job.golden` and `TestS17JobIsKeylessAndSelfHosted` exist; no `DSH_SCENARIO_*` S17 input is committed | The `s17` job (dispatch only, self-hosted signed-in WSL runner) and `tools/harness-gate/inputs/s17.env`, read through `harness-gate scenarios --inputs` | The workflow lint passes, the job is dispatch-only, the inputs file is committed and every S17 input `require --inputs` lists is read from it |

### 1.2 Out of scope

Closing M1 or any M2 stage; owner confirmations (I2 Q4, I2 Q5, U-K2-5); manual checks;
DH-S-15 step SHAs; lab provisioning (`dsh-m2-s18` environment, VMs, two-account machines,
SMB share); the inherited lane test failures of DH-S-14; any M3 work; the `survivors`
field of DH-E-EXEC-10 (G5 covers owner and limits only, as the story states); the
Copilot route in release builds (S17's `copilot-cli` legs stay recorded either way,
M2-DEC-4; see risk R-5); any edit to the area documents' scenario text except where an
answer in sec. 8.2 explicitly chooses that option.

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
| G8 | `search.DirSource` wraps `*os.Root`, `ReadDir(-1)` and `root.Open` per file (`util/search/source.go:20-45`); walker sorts entries, applies ignore rules, stops on visitor request (`walk.go:93-146`); no `_windows.go`; `testkit/corpus` has `Timer`, `MinSamples = 20` and p95 budgets; the `budget` gate runs `^TestBudget` alone, uninstrumented (`gates.go:29-33, 718-725`) | The speed-up is internal to `util/search`; the proof is a `TestBudget*` on both lanes |
| G9 | `world/fs/local/local.go:239-263` `mapErr`: escape -> `fs/sandbox-denied`, `ErrNotExist` -> `fs/not-found`, `ErrPermission` -> `fs/permission-denied`, `ENOTDIR` -> `fs/not-directory`, otherwise `fs/io`; `mutate.go:53-57` already names Windows errno 32 and 5 | Windows swap errors fall through to `fs/io` or hit `ErrPermission` |
| G10 | `tools/harness-gate/testdata/s17_job.golden` is committed and `TestS17JobIsKeylessAndSelfHosted` (`scenarios_test.go:422-462`) checks `if: github.event_name == 'workflow_dispatch' && inputs.stage == 'DH-S-17'`, `runs-on: [self-hosted, linux, ...]`, entry then route preflight first, `harness-gate scenarios` last; the workflow has `preflight`, `scenarios`, `s18-rehearsal`, `s18` | The job is authored to an existing golden; the golden gains one `--inputs` argument |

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
| K2 | Catalogue golden and optional rows | `internal/boot/catalog/testdata/catalog.golden`, `internal/boot/profile/bundles/optional.yml` | chg | release | List every new release item; record that no shipped profile mounts K1, K5 (INV-G1) | G1, G3, G6 |
| K3 | Scenario driver | `internal/testkit/scenariodriver` (library) and `internal/testkit/scenariodriver/cmd/dsh-scenario-driver` (main) | new | `testhook,e2e` program | One long-lived `serve` per `{proc}` owning a `dsh --profile sdk` child over stdio; short-lived verbs that talk to it over loopback; store-level verbs (fork, images, large, delete, delete-begin, requests) on the home's SQLite store | G2 |
| K4 | Guarded inputs file and driver build | `tools/harness-gate/inputs/guarded-dh-s-16.env`; `tools/harness-gate/guardedrun.go` (build step) | new, chg | tool | The `DSH_SCENARIO_STORE1_*`, `STORE2_*`, `STORE6_*`, `FS3_*` templates, each a `dsh-scenario-driver` command line; the guarded build step builds K3 beside `DSH_BIN` and puts its directory first on `PATH` | G2 |
| K5 | Replay route item `llm.replay` in release | `internal/boot/builtin/builtin.go` `LLM()` (moved from `testhook.go`) | chg | release | Make `llm/replay` insertable by a layer in every binary, mounted by no shipped profile | G3 (owner); used by G6, G7 |
| K6 | `dsh headless --replay <dir>` | `internal/cli/headless/args.go`, `run.go` | chg | release | Read a scenario directory's `scenario.json`, insert an in-memory layer `{id: replay, name: llm.replay, config: {scenario, route, model}}`, seed the workspace copy, run the manifest's prompt; refuse a bad directory with `cli/usage` (64) | G3 |
| K7 | Replay front `dsh-replay` | `test/replay/cmd/dsh-replay` (main, `replay` tag) and `test/replay` runner | new, chg | `replay` program | `record` (live route, writes `session.jsonl` into the copy, renames after comparison), `replay` (keyless), `refresh`; prints the run report, one `<name> executed` or `<name> skipped` line per scenario | G3 |
| K8 | Committed replay directories | `src/harness/internal/testkit/scenarios/testdata/rehearsal-replay/`, `src/harness/test/replay/testdata/toolchain-1/` | new | data | The keyless rehearsal fixture (full oracle set) and the TOOLCHAIN-1 seed (manifest and workspace only) | G3 |
| K9 | Rehearsal replay seam | `tools/harness-gate/rehearse.go` (`ReplayCheck`) | chg | tool | Run each executable rehearsed binary as `headless --replay <rehearsal-replay>` under a signed-out, keyless environment | G3 |
| K10 | Goroutine recovery helper `diag.Go` | `internal/host/diag/recover.go` | new | release | Start a goroutine whose panic, including a `runtime.Error` from a fault, is recovered into `(*Path).Fatal` and then the launch's fatal stop (non-zero exit) | G4 |
| K11 | Crash component `diag.crashtest` | `internal/host/diag/crashtest` (package, `//go:build testhook`) and its item in `internal/boot/builtin/testhook.go` | new | testhook | On config `failure: load` fail its construct; `panic` panic in a `diag.Go` goroutine; `fault` set `debug.SetPanicOnFault(true)` and read an unmapped address in a `diag.Go` goroutine | G4 |
| K12 | Bash result owner and limits | `internal/world/shellexec/tools/tools.go` (`Result`), `shellexec/executor.go`, `shellexec/bash/bash.go` (`Config`) | chg | release | Copy `Process.Owner()` and `Process.Limits()` into the result; carry `bash.Config.Limits` into `subprocess.Spec.Limits` | G5 |
| K13 | Instructions item `context.instructions` | `internal/boot/builtin/context.go` (new `Context()` set), `agentpreset/presets/standard.yml` | new, chg | release | Wrap `instructions.Start` as a preset child so each session's request pipeline carries discovered instruction files | G6 |
| K14 | Views item `session.views` and C-3 mount | `internal/boot/builtin/builtin.go` `Session()`, `bundles/core.yml`, `bundles/optional.yml` | new, chg | release | Provide `session/views.Key`; move `session.workdir`, `fs.local`, `fs.ops`, `sandbox.policy` (and `session.title` per `title-boot-wiring`) from optional rows to their layers | G6 (per `context2-workdir-scope`) |
| K15 | Home cache layout | `internal/storage/home/home.go`, `private_unix.go`, `private_windows.go` | chg | release | Add `Cache()` = `<home>/cache` and `CacheRequestImages()` = `<home>/cache/request-images` to `Dirs()`; scope the privacy check per the spill answer | G7 |
| K16 | Storage items and seed path | `internal/boot/builtin/builtin.go` `Storage()` (`storage.attachments`, `storage.spill`), `core.yml`, and the seed path chosen by `storage6-seed-path` | new, chg | release | Mount the attachment and spill stores; give `DSH_SCENARIO_STORAGE6_SEED` a dsh command that stores one of each | G7 |
| K17 | Parallel ordered scan | `internal/util/search/scan.go`, `source_windows.go`, `source_other.go` | new | release | Bounded worker pool that opens and greps files ahead of the walk and releases results strictly in walk order, stopping at the match limit; on Windows, opens files relative to a cached parent directory handle | G8 |
| K18 | Corpus generator and budget | `internal/testkit/corpus/tree.go` (generator), `internal/util/search/budget_test.go` (`TestBudgetDirSourceFirstMatches`), `internal/testkit/corpus/testdata/deepseek-harness.shape.json` | new | release (test code) | Deterministically generate the 22,247-file tree from a committed shape manifest into a temp directory; time first-250 searches against the 3 s budget | G8 |
| K19 | Windows swap classifier | `internal/world/fs/local/swap_windows.go`, `swap_other.go`, `local.go` (`mapErr`) | new, chg | release | After a Windows error typical of a concurrent link swap, re-resolve the path once through the fence and return the fence's answer (per `fs1-swap-io-codes`) | G9 |
| K20 | `s17` job | `.github/workflows/harness-scenarios.yml` | chg | CI | The job of `testdata/s17_job.golden`, dispatch only, on `[self-hosted, linux, dsh-e1, dsh-signed-in-claude, dsh-signed-in-copilot]` | G10 |
| K21 | S17 inputs file and reader | `tools/harness-gate/inputs/s17.env`, `tools/harness-gate/inputs/inputs.go` (`inputs.Load`), `scenariorun.go` (`--inputs`) | new, chg | tool | Commit every non-credential S17 input; merge the file into the scenario child's environment, process environment winning; fail on unknown or duplicate names | G10 |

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
- `create` for STORE-6 writes a replay script (`llm.replay`, test layout of sec. 2.1)
  whose turn attaches two images (SDK prompt content blocks with image data) and calls
  `bash` with output above `bash.Config.SpillBytes`, so the session holds images and a
  spilled tool result through the product's own paths. `large` writes 10,000 events with
  one spill reference directly through a store writer. `delete-begin` starts a worker
  child that deletes with `sqlite.WithDeleteChunk(n)` and the `E2ESetAfterDeleteChunk`
  hook, prints `chunk=1` after the first committed chunk and keeps going until killed.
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
- **K6** `--replay <dir>` is sugar over K5, not a second replay implementation: it
  refuses `--session`, task words and `--command` with it (64); it reads `scenario.json`
  (`fixture.Manifest`: prompt, route, model, workspace), copies `workspace/` to a fresh
  workspace under the run's temporary directory, inserts the in-memory layer and runs
  the prompt headless; the replay component compares live and recorded requests
  (`replay/request-mismatch` fails the run, exit non-zero). The answer to
  `toolchain2-replay-form` may drop K6 (option C); K5 and K8 stay either way.
- **K7** gives `test/replay` the `record` mode areas/util-test-support.md specifies
  ("needs a key" there; here, the signed-in route of G1 instead, DH-D-LLM-12): run the
  built dsh on a copy of the scenario directory with a layer inserting `llm.claude-code`
  (`{route}`, `{model}`), export the session, normalise, write `session.jsonl`,
  `log.expected.jsonl`, `requests.expected/` and, for a file-changing scenario, compare
  `workspace.expected/`; write to a temporary directory and rename only after the
  comparison. `replay` and `refresh` are the existing runner modes behind the same front.
  The canonical template strings are pinned in the package doc and in
  `TestTemplatesRunTheFront`:
  `DSH_SCENARIO_TOOLCHAIN1_RECORD = dsh-replay record --bin {bin} --scenario {scenario} --home {home} --workspace {workspace} --route {route} --model {model}` and
  `DSH_SCENARIO_TOOLCHAIN1_REPLAY = dsh-replay replay --bin {bin} --scenario {scenario} --home {home} --workspace {workspace}`.
- **K8** `testdata/rehearsal-replay/` is authored as a script and filled by
  `DSH_REPLAY_REFRESH=1` from a keyless replay (no live model ever); `toolchain-1/` holds
  only `scenario.json` and `workspace/`, because TOOLCHAIN-1's record step must write the
  first `session.jsonl` into the copy.
- **K9** sets `ReplayCheck` so `harness-gate rehearse` runs each executable rehearsed
  binary on K8 with every client configuration home empty and every credential variable
  emptied; the clause reads `passed` or names the failure, never `OPEN, not built`.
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
  config: {failure: "{failure}"}}]`; the binary those legs need is per the answer to
  `host4-crash-boundary`.

#### 3.2.5 G5 -- owner and limits in the result (K12)

- `Result` gains `Owner ResultOwner` (`json:"owner"`) and `Limits ResultLimits`
  (`json:"limits"`), filled after the tree is gone from `Process.Owner()` and
  `Process.Limits()`; the model-visible text renders them as `owner: <kind>` and
  `limits: <state>` lines, the strings DH-E-EXEC-1/-10 match.
- `bash.Config` (and `pwsh.Config` by the same shared `shellexec.Limits`) gains
  `Limits *LimitsConfig{MemoryBytes, Processes}`; `Executor.Start` copies it into
  `subprocess.Spec.Limits`. No tool-input field (default of `exec-limits-source`).
- The owner kind vocabulary in the result is per the answer to `exec-owner-vocabulary`.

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
  in G6 only if `context2-workdir-scope` says so.
- The CONTEXT-2 route is K5 (`llm.replay`) on the scripted endpoint: **G6 depends on G3**
  (question `replay-item-owner`).

#### 3.2.7 G7 -- STORAGE-6 (K15, K16)

- **K15** adds `cache/` and `cache/request-images/` to `Dirs()`; `Ensure` creates them
  private like the others (default answer A of `s18-storage6-cache-dir`).
- Under answer A of `s18-storage6-spill-refusal`, `Check` keeps refusing the home for
  every directory except `spill/`, whose privacy is checked by `spill/local.New` instead:
  a group-writable `spill/` refuses the spill store (`spill/not-private`) and only the
  components that inject it, while `dsh status` exits 0. Under answer B nothing changes in
  `home` and the stage only documents the boot refusal.
- **K16** mounts `storage.attachments` and `storage.spill` in `core.yml` (core.yml's own
  comment lists "attachments, spill store and policy" as owed) and builds the seed path
  `storage6-seed-path` selects.
- Under option A of `storage6-seed-path`, the seed uses K5's replay route, so G7 depends
  on G3 (stated in that question).

#### 3.2.8 G8 -- search speed-up (K17, K18)

- The walker stays the single source of order (sorted names, ignore rules). K17 puts a
  bounded look-ahead between the walker and the grep visitor: the walker emits file
  entries with a sequence number into a channel of depth `2*W`; `W =
  min(GOMAXPROCS, 8)` workers open and scan; a reorder buffer releases each file's
  matches in sequence order; when the released match count reaches
  `Limits.MaxMatches`, a cancel stops the walker and the workers and drops unreleased
  results. Output is therefore identical to the serial walk (INV-G5).
- On Windows `source_windows.go` keeps one open handle per directory being scanned and
  opens children relative to it (`NtCreateFile` with `RootDirectory`, the same mechanism
  `os.Root` uses, without re-walking each path component), and uses `os.Root`'s
  link-escape rule unchanged. Other systems keep the current `os.Root` source.
- `Serial` (the current code path) stays as an unexported option used only as the
  differential test's reference.
- **K18** generates the tree from `deepseek-harness.shape.json` (directory depth and fan-
  out histogram, extension mix, file-size histogram, the four probe patterns' hit
  densities taken from the DH-S-18 probe: `TODO`, `return nil`, `license`,
  `(foo|bar|baz)\w*\(`) with a fixed seed, so every machine builds the same 22,247 files.
  `TestBudgetDirSourceFirstMatches` times the first 250 matches of each pattern, p95 over
  `corpus.MinSamples`, budget 3 s. `DSH_SCENARIO_REPOS` may name the generated tree
  (`go run ./internal/testkit/corpus/cmd/gentree -shape ... -out DIR`), which is how "a
  reproducible benchmark the scenario can use" is met without changing RIPGREP-1.

#### 3.2.9 G9 -- swap classifier (K19)

Default (answer A of `fs1-swap-io-codes`): in `mapErr`, before the `ErrPermission` and
`fs/io` branches, `isSwapTransient(err)` (Windows only: `ERROR_SHARING_VIOLATION` 32,
`ERROR_ACCESS_DENIED` 5 on a reparse point, `ERROR_DELETE_PENDING` 303,
`ERROR_CANT_ACCESS_FILE` 1920, `ERROR_CANT_RESOLVE_FILENAME` 1921,
`ERROR_NOT_A_REPARSE_POINT` 4390; always false elsewhere) triggers one re-resolution of
`p` through the same `resolve.go` fence: an escape gives `fs/sandbox-denied`, a missing
component `fs/not-found`, a non-directory parent `fs/not-directory`; if the second
resolution succeeds, the call is reported as the original error's `fs/not-found`
(the object the call addressed was gone at the time it was addressed). A genuine
permission error on a stable path is unchanged (`fs/permission-denied`), because the
re-resolution finds the same object and the classifier only rewrites when the
resolution changed between the call and the check.

#### 3.2.10 G10 -- `s17` job and inputs (K20, K21)

- **K20** inserts the job text of `s17_job.golden` after `scenarios` in
  `harness-scenarios.yml`; the golden's one change is `--inputs
  ../../tools/harness-gate/inputs/s17.env` on the `harness-gate scenarios` step. The
  workflow's `on:` stays `workflow_dispatch` and `schedule`; the job's `if:` excludes
  the schedule, so the job is dispatch-only. No agent session dispatches it (runbook-s17-
  wsl.md "never an agent session").
- **K21** `s17.env`: one `NAME=value` per line, `#` comments, no quoting beyond what
  `set -a; . FILE` reads identically, so `wsl.sh --inputs` can source the same file. It
  holds every input `harness-gate require --stage DH-S-17 --inputs` lists except
  credentials (there are none) and `DSH_SCENARIO_CLAUDE_CODE_MODEL` /
  `DSH_SCENARIO_COPILOT_CLI_MODEL`, which it sets to a default the operator may override
  from the shell. Layer, prompt and task values point at committed files under
  `src/harness/internal/testkit/scenarios/testdata/s17/`. `harness-gate scenarios
  --inputs FILE` calls `inputs.Load` and merges into the child environment (process
  environment wins, so the runner's own values override).

### 3.3 Cross-gap ownership and stated dependencies

| Shared seam | Owner gap | Users | Dependency stated |
|---|---|---|---|
| `llm.claude-code` release item (K1) | G1 | G3 record mode | G3 depends on G1 |
| `llm.replay` release item (K5) | G3 | G6 (CONTEXT-2 route), G7 (seed, option A) | G6 and G7 depend on G3 (question `replay-item-owner`) |
| Catalogue golden (K2) | each gap edits its own rows | G1, G3, G4 (testhook golden only), G6, G7 | none: each change adds disjoint rows; a later stage rebases |
| `inputs` file format (K21) | G10 | G2's `guarded-dh-s-16.env` uses the same format, read by the lanes' existing `--inputs` sourcing | none: G2 does not need `inputs.Load` |
| `testhook.go` | G4 adds `diag.crashtest`; G3 removes `llm.replay` from it | -- | none: disjoint hunks |

All other gaps (G2, G4, G5, G8, G9, G10) are independent.

### 3.4 Boundaries that are rules

1. No new spawn path: K1, K3's child start and K7 go through `world/subprocess` (or the
   SDK launcher, which does), M2-C-9; the `onespawn` analyzer stays green.
2. No release code imports `internal/testkit/...`; K3 and K11 are the only new
   testkit/testhook code and are reached only through tags (`archtest`, the
   `scenarioimport` analyzer).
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
| `replay.Config` (K5, existing) | `Scenario string` `scenario`, `Route string` `route`, `Model string` `model`, `Locks string` `locks` | Unchanged; now in the release catalogue |
| `crashtest.Config` (K11) | `Failure string` `failure` (`load`, `panic`, `fault`); `Delay time.Duration` `delay` (default 0) | Unknown failure refused at decode |
| `instructions.Config` (K13, existing, `discover.go:19`) | `MaxBytes` `maxBytes`, `MaxSourceBytes` `maxSourceBytes`, `MaxTotalSourceBytes` `maxTotalSourceBytes`, `Candidates` `candidates` (default `AGENTS.md`, `CLAUDE.md`), `LocalCandidates` `localCandidates`, plus the user chain homes (`$DSH_HOME/AGENTS.md`, `$AGENTS_HOME/AGENTS.md`) | `instructions.Default()`; zero fields take the defaults |
| `shellexec.LimitsConfig` (K12) | `MemoryBytes int64` `memoryBytes`; `Processes int` `processes` | Zero means no limit; maps onto `subprocess.Limits` |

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

### 4.4 Inputs files (K4, K21)

```
# tools/harness-gate/inputs/<name>.env  -- no credentials, no model keys
# NAME=value; values are template strings with {placeholders}; one name per line
DSH_SCENARIO_STORE1_START=dsh-scenario-driver serve --bin {bin} --home {home} --proc {proc}
DSH_SCENARIO_STORE1_PID=dsh-scenario-driver pid --home {home} --proc {proc}
...
```

| Entity | Fields | Rules |
|---|---|---|
| `inputs.File` | `Path`, `Entries []Entry` | Duplicate names, names without the `DSH_SCENARIO_` prefix, and any name `modelKeyRefs` matches are refused |
| `inputs.Entry` | `Name`, `Value`, `Line` | Value is literal (no `$` expansion); readable unchanged by `set -a; . FILE` |

### 4.5 Replay scenario directory (K7, K8)

The `test/replay` layout of sec. 2.1, with two states:

| State | Files present | Producer |
|---|---|---|
| Seed (`toolchain-1/`) | `scenario.json`, `workspace/` (and `workspace.expected/` for a file-changing task) | Committed by hand |
| Recorded | seed plus `session.jsonl` (or `session.vN.jsonl` after N record runs), `log.expected.jsonl`, `requests.expected/NNN.json` | `dsh-replay record` (live) or `refresh` (keyless) |

`scenario.json` (`fixture.Manifest`): `name`, `prompt`, `route`, `model`, `agent`,
`approval`, `tasks`. The run report line is `<name> executed` or `<name> skipped
(<reason>)`.

### 4.6 Home layout (K15)

```
<home>/
  dsh.db
  run/        reports/   secrets/   config/
  spill/      blobs/v1/names/
  cache/                    (new, 0700 / owner-only ACL)
    request-images/         (new; files 0600)
```

### 4.7 Windows swap mapping (K19, default answer)

| Windows error during a call | Re-resolution finds | Code returned |
|---|---|---|
| 32, 303, 1920, 1921, 4390, or 5 on a reparse point | path now leaves the root | `fs/sandbox-denied` |
| same | a component is missing | `fs/not-found` |
| same | a parent is not a directory | `fs/not-directory` |
| same | same object as before the call | the unchanged mapping (`fs/permission-denied` or `fs/io`) |
| same | a different object than the call addressed | `fs/not-found` |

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
type LimitsConfig struct { MemoryBytes int64; Processes int }
func (c LimitsConfig) Spec() subprocess.Limits

// internal/util/search (K17); public API unchanged:
// Grep(ctx, Source, Pattern, Limits, Visitor) keeps its signature and result order.
type scanOptions struct { workers int; serial bool } // serial: reference walk, tests only

// internal/world/fs/local (K19)
func isSwapTransient(err error) bool // false on every non-Windows system

// internal/storage/home (K15)
func (l Layout) Cache() string
func (l Layout) CacheRequestImages() string

// tools/harness-gate/inputs (K21)
func Load(path string) (File, error)
func (f File) Merge(environ []string) []string // environ wins on a name in both

// tools/harness-gate (K9)
var ReplayCheck func(ctx context.Context, bin, scenario string) error // now set
```

### 5.2 Command-line surface

| Command | Exit codes | Gap |
|---|---|---|
| `dsh headless --replay <dir> [--json]` | 0 ran and matched; 1 replay mismatch or run failure; 64 bad directory or flag combination | G3 (K6) |
| `dsh-replay record\|replay\|refresh --bin B --scenario S --home H --workspace W [--route R --model M]` | 0, 1 comparison failed, 2 usage | G3 (K7) |
| `dsh-scenario-driver serve\|pid\|create\|resume\|begin\|prompt\|close\|fork\|images\|large\|delete\|delete-begin\|requests\|kill --home H --proc P [--session S] ...` | 0, 1 product refusal, 2 usage | G2 (K3) |
| `go run ./internal/testkit/corpus/cmd/gentree -shape F -out DIR` | 0, 2 | G8 (K18) |
| `harness-gate scenarios --stage DH-S-17 --inputs FILE` | as today; 2 on an unreadable or invalid inputs file | G10 (K21) |
| `harness-gate guarded --inputs FILE` | as today; the build step also builds `dsh-scenario-driver` | G2 (K4) |

### 5.3 Configuration layers

```yaml
# G1: select the Claude Code route in a release build
- insert:
  - {id: claude, name: llm.claude-code, config: {models: ["{model}"]}}
# G3 / G6: the scripted endpoint
- insert:
  - {id: replay, name: llm.replay, config: {scenario: "{scenario}", route: "{route}", model: "{model}"}}
# G4: testhook build only
- insert:
  - {id: crash, name: diag.crashtest, config: {failure: "{failure}"}}
```

### 5.4 Workflow job (K20)

`s17` job exactly as `tools/harness-gate/testdata/s17_job.golden` with the one added
`--inputs` argument; `TestS17JobIsKeylessAndSelfHosted` compares the job block
byte-for-byte with the golden; "the workflow lints" is met by that test plus a new
`TestWorkflowParses` that decodes `harness-scenarios.yml` as YAML and checks every job's
`needs:` names an existing job (no `actionlint` binary is assumed on the gate host).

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
scenario test     sh/cmd      dsh-scenario-driver (serve a)     dsh --profile sdk    store (sqlite)
   | START a        |                 |                             |                   |
   |--------------->|---------------->| sdk.Start(child) ---------->|                   |
   | CREATE a       |                 |                             |                   |
   |--------------->| driver create ->| (loopback) prompt + images  |-- turn, spill --->|
   |<-------- session=<id> -----------|                             |                   |
   | FORK           | driver fork ----------------------------------------------------->| Fork(id)
   | IMAGES         | driver images --------------------------------------------------->| list blob paths
   | CLOSE, DELETE  | driver delete ---------------------------------------------------->| Delete(id)
   | DELETE_BEGIN   | driver delete-begin (worker) --- chunk=1 ------------------------->| WithDeleteChunk
   | KILL           | driver kill (worker pid) -> hard kill                              |
   | (test) check no rows, no blobs, no spill files remain after restart -------------->|
```

### 6.3 G3 -- TOOLCHAIN-1 record then keyless replay

```
scenario test        dsh-replay           dsh (release)             claude (signed in)
  | copy toolchain-1 to {scenario}            |                          |
  | RECORD ---------->| layer llm.claude-code |                          |
  |                   |---------------------->| turn ------------------->|
  |                   |<-- export ------------|                          |
  |                   | normalise, write session.jsonl, oracles (tmp, rename)
  |<- "<name> executed"
  | (sign out, clear keys)
  | REPLAY ---------->| layer llm.replay ---->| turn (scripted) -- no network
  |<- "<name> executed" and workspace == workspace.expected
```

TOOLCHAIN-2 replay clause: `harness-gate rehearse` -> `ReplayCheck(bin, rehearsal-replay)`
-> `bin headless --replay <dir>` (signed-out environment) -> exit 0 -> clause `passed`.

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
model -> tools.bash(cmd) -> Executor.Start(Spec{Limits: cfg.Limits.Spec()})
      -> subprocess: owner rung chosen (job-object | control-group | process-group)
      -> tree ends -> Result{..., Owner: p.Owner(), Limits: p.Limits()} -> model text
```

### 6.6 G6 -- instruction files reach the request

```
session start -> context.instructions (preset child) -> instructions.Start(owner, opts)
  -> Discover(user chain, then workdir root .. cwd; Config.Candidates AGENTS.md, CLAUDE.md)
  -> request.Pipeline contributor: "<instructions>\n" ... -> llm route (llm.replay in CONTEXT-2)
file edited -> watch event -> Reconciler re-reads -> next request carries the new text
```

### 6.7 G7 -- STORAGE-6 seed (default option A)

```
operator -> dsh headless --replay storage6-seed/ (llm.replay: turn attaches an image, runs bash with large output)
  -> storage.attachments.SaveFile -> blobs/v1/names/...
  -> storage.spill.Create -> spill/<id>
  -> request image copy -> cache/request-images/<hash>
scenario then checks modes / ACLs of each directory and file
```

### 6.8 G8 -- ordered parallel first-250 search

```
walker (sorted, ignores) --seq,file--> [chan 2W] --> W workers (open via dir handle, grep)
                                                         |
                               reorder buffer <---(seq, matches)
                                    | release in seq order to Visitor
                                    | released == MaxMatches -> cancel walker and workers
```

### 6.9 G9 -- link swap during a write (Windows)

```
fs.ops.Write(p) -> resolve(p) ok -> CreateFile -> ERROR_SHARING_VIOLATION (swap in progress)
  -> mapErr: isSwapTransient -> resolve(p) again
       -> now escapes        -> fs/sandbox-denied
       -> component missing  -> fs/not-found
       -> same object        -> unchanged code
```

### 6.10 G10 -- dispatched S17 run (operator, later)

```
operator dispatch stage=DH-S-17 -> s17 job on self-hosted signed-in WSL runner
  -> harness-gate entry -> route preflights -> require -> preflight (count)
  -> harness-gate scenarios --stage DH-S-17 --inputs tools/harness-gate/inputs/s17.env
       -> inputs.Load + Merge -> go test -tags scenario (need() reads env)
```
In this story only the static proofs of this flow run (sec. 7, G10 rows).

---

## 7. Invariants

| Id | Invariant | Checked by |
|---|---|---|
| INV-G1 | No shipped profile or preset mounts `llm.claude-code` or `llm.replay`; a default `dsh` sends nothing off the machine | `profile.Coverage` and a test resolving every shipped profile |
| INV-G2 | `claudecode.RouteID` is the only unconfined helper kind compiled into a release item | test over the release catalogue's resolvers; policy-text gate |
| INV-G3 | `diag.crashtest` and `dsh-scenario-driver` are absent from a build without `testhook` | release catalogue golden; `go list -deps` test on `cmd/dsh` |
| INV-G4 | `--replay` never reaches a live route: the inserted layer names only `llm.replay` | `headless` unit test |
| INV-G5 | The parallel scan returns the same files, lines and order as the serial walk for every pattern and limit | differential test over the generated corpus and the existing search contract tests |
| INV-G6 | The swap classifier never turns a stable-path error into a different code | `fs/local` unit tests with an injected error and unchanged resolution |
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
later operator runs (guarded, S17, S18, lanes) that pins 1 and 2 put outside acceptance.
Where a criterion has a Windows-only or Linux-only half, the half for the other OS runs
on that OS's lane **outside the iteration**, and its acceptance is the committed lane
record of the stage's merged commit (pin 1); the in-worktree proof is the half the
gate host's OS runs plus the cross-compile gate.

| Area | Criterion | Proof strategy | Dependency and how the gate provides it |
|---|---|---|---|
| G1 | Release catalogue lists `llm.claude-code`; testhook-only items absent | `golden` (`catalog.golden`, regenerated with `-update` and reviewed) | none beyond `go test` |
| G1 | Layer inserting `llm.claude-code` registers route `claude-code`; a turn is answered through the stand-in client; only `claude-code` is unconfined | `in-process` plus `service:os-process` | stand-in `claude` built by the test from `testkit` (existing `claudecode` tests' stand-in); no signed-in client |
| G1 | No shipped profile mounts it | `in-process` | profile resolution over the embedded bundles |
| G2 | Every STORE-1, STORE-2, STORE-6 and FS-3 input the scenario tests read has a template in `guarded-dh-s-16.env`, and each template's first word is `dsh-scenario-driver` (or, for `FS3_EDITOR`, a committed editor script) | `in-process` | `guarded.Inputs` over the scenario sources plus `inputs.Load` |
| G2 | The driver's verbs work: serve/pid/create/resume/fork/images/large/delete/delete-begin/kill against a real `dsh --profile sdk` on a temp home with `llm.replay` | `service:os-process` + `service:sqlite` + `service:loopback-http` + `service:go-toolchain` | the test builds `dsh` (`-tags testhook`) and the driver (`-tags testhook,e2e`) into a temp dir |
| G2 | Templates expand and run through `sh -c` (Linux) and `cmd /C` (Windows) | `service:os-process` | the gate host's own shell; the other OS's half is lane evidence (pin 1) |
| G2 | STORE-2 legs (signed-in `claude-code`) | out of story: operator guarded run | -- |
| G3 | `llm.replay` in release catalogue; not mounted by shipped profiles | `golden` + `in-process` | catalogue golden |
| G3 | `dsh headless --replay` runs `rehearsal-replay` keyless and exits 0; a mutated request fails it; bad flags exit 64 | `service:os-process` + `service:go-toolchain` + `service:filesystem` | release `dsh` built by the test with no tags, `HOME`/client homes pointed at empty temp dirs |
| G3 | Committed `rehearsal-replay` oracles stay as committed | `golden` (the directory's own expected files) | `test/replay` runner, `replay` tag, keyless |
| G3 | `dsh-replay record` writes `session.jsonl`, renames only after comparison, prints the report line | `service:os-process` | record against the testhook stand-in route (`llm.testkit-route`), not a live model |
| G3 | `ReplayCheck` turns the TOOLCHAIN-2 clause from OPEN to passed/failed | `in-process` (seam unit test) + `service:go-toolchain` (rehearse test that already builds the six targets) | existing rehearse tests |
| G3 | Live record on a signed-in client | out of story: S17 operator run | -- |
| G4 | `diag.crashtest` compiled only with `testhook` | `golden` (release catalogue lacks it) + `in-process` (`go list -deps` check) | `service:go-toolchain` |
| G4 | `diag.Go` recovers a panic and a fault into `Fatal`: report written owner-only, named on stderr, non-zero exit | `in-process` (helper with a fake stop) + `service:os-process` (built testhook `dsh` with each `failure`) | temp home |
| G4 | Twelve load failures keep ten reports | `service:os-process` | twelve runs of the built binary on one temp home |
| G5 | Result carries `owner` and `limits`; text has `owner:` and `limits:` lines | `in-process` | executor tests with the existing fake process |
| G5 | Real owner rung and limit state per OS (job object on Windows; control group or process group on Linux) | `service:os-process` | the gate host's own OS; when the host has no delegated control group the expected state is `unavailable` / rung `process-group`, asserted, not skipped; other OS by lane evidence |
| G6 | Catalogue and standard preset include `context.instructions`; `session.views` item present | `golden` + `in-process` | catalogue golden, preset tests |
| G6 | A release `dsh` with an `AGENTS.md` in the workdir sends `<instructions>` content in the request; an edit is seen on the next request | `service:os-process` + `service:filesystem` + `service:go-toolchain` | release `dsh` with an `llm.replay` layer whose script captures the request (`requests.expected`) |
| G7 | `cache/` and `cache/request-images/` created private; spill privacy per answer | `in-process` + `service:filesystem` | temp home; Windows ACL half by lane evidence |
| G7 | Seed path stores one attachment, one spill file and one request image | `service:os-process` + `service:sqlite` | release `dsh` built by the test |
| G8 | Parallel scan output identical to serial reference over the generated corpus and the existing contract cases | `golden` (serial reference output hash per pattern, committed) + `in-process` | generated corpus in a temp dir |
| G8 | First 250 matches within 3 s on the generated 22,247-file tree | `service:filesystem` (`TestBudgetDirSourceFirstMatches`, run by the `budget` gate uninstrumented) | the gate host's filesystem; the NTFS half is the Windows lane record of the merged commit (pin 1); Linux no-regression is the same test's Linux ns/op against the committed baseline |
| G8 | Generator is deterministic | `golden` (tree hash for the committed shape and seed) | none |
| G9 | Swap-transient errors on Windows map into the allowed set; stable-path permission errors unchanged; non-Windows unchanged | `in-process` (injected errors and resolution results, all OSes via the build-tag split) | none |
| G9 | Real link-swap loop on NTFS | `service:filesystem` on Windows (existing `fs/local` swap stress test, extended to assert codes) | Windows lane record (pin 1); FS-1 scenario run itself is out of story |
| G10 | `s17` job equals `s17_job.golden`; dispatch-only; keyless; workflow parses | `golden` + `in-process` | `TestS17JobIsKeylessAndSelfHosted`, `TestWorkflowParses`, `modelKeyRefs` |
| G10 | `s17.env` holds every input `require --stage DH-S-17 --inputs` lists, no extras, no credentials; `scenarios --inputs` merges it with process env winning | `in-process` | `variants.InputsFor` over the committed index and scenario sources |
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
| R-3 | The driver reaches the store directly, bypassing the host for fork and delete | Store-level leases and `session/owned` still apply; question `store-driver-channel` offers the SDK-method alternative |
| R-4 | `diag.Go` adopted only by the crash component | Product goroutines keep crashing to `run/crash.txt`; adoption is follow-up work, recorded in the area doc |
| R-5 | S17 also needs a Copilot route in release | Not one of the ten gaps; S17's `copilot-cli` legs stay recorded per M2-DEC-4 |
| R-6 | The parallel scan raises memory on huge trees | Bounded channel depth `2W` and a per-file result cap; `TestBudget` memory-limited rerun (`corpus.MemoryLimit`) |
| R-7 | The Windows classifier hides a real permission bug | It rewrites only when re-resolution shows the path changed (INV-G6) |

### 8.2 Open questions (structured in the Iteration Summary)

| Id | Gap | Default the stage builds to if answered so |
|---|---|---|
| `toolchain2-replay-form` | G3 | A: `--replay` flag inserting an `llm.replay` layer |
| `replay-item-owner` | G3, G6, G7 | A: G3 owns the release `llm.replay`; G6 and G7 depend on G3 |
| `host4-crash-boundary` | G4 | A: `testhook` tag; HOST-4 legs run on the testhook build of the same commit |
| `exec-owner-vocabulary` | G5 | A: result uses the area-doc names (`job-object`, `cgroup`, `process-group`) |
| `exec-limits-source` | G5 | A: limits come from `bash.Config` only |
| `store-driver-channel` | G2 | A: SDK stdio plus direct store verbs |
| `context2-workdir-scope` | G6 | A: G6 includes `session.views` and the C-3 mount |
| `s18-storage6-cache-dir` | G7 | A: create `cache/` private now |
| `s18-storage6-spill-refusal` | G7 | A: per-component refusal |
| `storage6-seed-path` | G7 | A: a committed `--replay` seed scenario |
| `fs1-swap-io-codes` | G9 | A: map in the product by re-resolution |

### 8.3 Inconsistencies noticed

1. The recorded answer `s18-rehearsal-replay` (DH-S-18) says "retarget replay subtest to the
   layer-based replay route (llm.replay) with a committed fixture", while this story asks
   for a `--replay` flag. Both need `llm.replay` in release; question
   `toolchain2-replay-form` settles the flag.
2. DH-S-18 runs S18 rows on rehearsal (release) binaries, but the story requires the
   HOST-4 crash component behind a test-only boundary. Question `host4-crash-boundary`.
3. `testdata/s17_job.golden` predates the inputs file; G10 updates it by one argument.
4. `guardedrun.go:276-279` builds with `-tags testhook` for `llm.replay`; after G3 that
   reason no longer holds, but the guarded build must stay tagged for the stand-in routes
   and `diag.crashtest`. The comment is updated by G3, not the build arguments.
5. Sibling docs did not exist at the time of writing; nothing to reconcile yet.
