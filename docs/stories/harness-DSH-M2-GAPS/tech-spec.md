# harness:DSH-M2-GAPS -- Tech spec: code gaps for the guarded and acceptance runs

| Field | Value |
|---|---|
| Story | `harness:DSH-M2-GAPS`, 13 points; part C3 (code) of the owner-reviewed M2 closure plan |
| Parent milestone | `harness:DSH-M2` (impl.md stages DH-S-12 to DH-S-18), **not closed**; M1 also not closed |
| Trigger | `harness-gate entry --story harness:DSH-M3` exits 1 on `main` at `bce3801d` (2026-11-29) |
| Product module | `src/harness` (Go 1.27.4; `GOWORK=off` for release and rehearsal builds, DH-ADR-26) |
| Gate module | `tools/harness-gate` (gofmt, vet + project analyzers, test with race/shuffle, coverage 85% per package, trace, scenario-index, policy-text, budget, cross-compile for six targets; `tools/harness-gate/main.go:8-15`) |
| Records read (never written) | `docs/stories/harness-DSH-M2/evidence/DH-S-12.md`, `DH-S-16.md`, `DH-S-17.md`, `DH-S-18.md`, `runbook-s17-wsl.md`; `docs/stories/harness-DSH-M2/{tech-spec,architecture}.md`; `docs/harness/areas/*.md` |
| Sibling plan docs | [architecture.md](architecture.md) (components K1-K23, invariants INV-G1..G9, Test & Environment Contract, decisions sec. 8.2); [implementation-plan.md](implementation-plan.md) and [e2e-scenarios.md](e2e-scenarios.md) (not yet on disk when this iteration ran) |

This document states **what** the story must deliver and **under which rules**: the
problem, the scope line, non-goals, hard constraints and risks. The component design
(**how**) lives in architecture.md and is referenced by its K-ids; stage ordering and
step lists belong to implementation-plan.md; test scenarios to e2e-scenarios.md.

---

## 1. Problem statement

### 1.1 Why the story exists

`harness-gate entry --story harness:DSH-M3` refuses on `main` (`bce3801d`) because
milestone M2 is not closed. M2 stays open for three distinct kinds of reason:

| Kind | Example | Who resolves it | In this story? |
|---|---|---|---|
| Owner action | Closing M1; confirmations I2 Q4, I2 Q5, U-K2-5 | Owner | No |
| Real-system runs | Lanes (`win.ps1`, `wsl.sh`), the DH-S-16 guarded batch, the S17 real-model run, the S18 fleet run | Operators and lab team | No |
| **Missing code** | Ten pieces of product, test-support or CI code the M2 records name as absent | **This story** | **Yes** |

Even after M1 closes and every owner confirmation lands, the guarded rows of DH-S-16,
the S17 real-model run and the S18 fleet run **cannot pass**, because the code they
exercise does not exist or is not reachable from a release (untagged) `dsh`. This story
removes that third kind of blocker and nothing else, so that the later operator runs
have something to run.

### 1.2 The ten gaps, as the records state them

| Gap | Record (read only) | What the record says is missing | Consequence today |
|---|---|---|---|
| G1 Claude Code route in release builds | DH-S-16.md:95-99, answer `dh-s-16-claude-route` ("Pause until a stage adds the Claude Code route to the release build") | `llm/provider/claudecode` is wired only by `llm.testkit-claude-code` in `internal/boot/builtin/testhook.go` (`//go:build testhook`); `builtin.LLM()` holds only `llm.runtime` | A release `dsh` has no model route: manual checks 16.3/16.4 and all of S17 cannot be observed |
| G2 STORE scenario driver | DH-S-16.md:72, answer `store-command-templates` ("Add a follow-up workstream for a scenario driver") | No program creates, resumes, forks, deletes or attaches images to a session outside a model turn; the SDK protocol (`src/sdk/protocol/methods.go:54-63`) has no fork, delete or attachment method | `harness-gate guarded` refuses while any `DSH_SCENARIO_STORE*` / `FS3_*` input is unset, so DH-E-STORE-1, STORE-2, STORE-6 and DH-E-FS-3 cannot run |
| G3 TOOLCHAIN record and replay | DH-S-17.md:91; DH-S-18.md:134 | No record command and no committed TOOLCHAIN-1 scenario directory; no `--replay` flag on `dsh headless`; `testdata/rehearsal-replay` not committed; `rehearse.ReplayCheck` nil (prints `OPEN, not built`) | TOOLCHAIN-1's record/replay clause and TOOLCHAIN-2's replay clause have nothing to execute |
| G4 HOST-4 crash component | DH-S-18.md:172, answer "Build a test-only crash component in a follow-up workstream" | No component can fail at load, panic in a goroutine or trigger a runtime fault; goroutine panics never reach `diag.Fatal` | `DSH_SCENARIO_HOST4_LAYER` has nothing to enable; the load, panic, fault and twelve-failure legs fail on every variant |
| G5 EXEC owner and limits | DH-S-18.md:214 | `shellexec/tools.Result` (`tools.go:88`) carries no owner and no limits; `Executor.Start` builds `subprocess.Spec` without `Limits` | DH-E-EXEC-1 and DH-E-EXEC-10 cannot read `owner:` / `limits:` |
| G6 CONTEXT-2 wiring | DH-S-18.md:352-354 | `internal/context/instructions` has no non-test importer and no catalogue item; no route a layer can register for the scenario's scripted endpoint; `session.workdir`, `fs.local`, `fs.ops`, `sandbox.policy` wait in `optional.yml` on `session.views`, which no item provides | A release `dsh` never loads `AGENTS.md`; CONTEXT-2 has no route and no workdir |
| G7 STORAGE-6 seed and cache | DH-S-18.md:355-357; questions DH-S-18.md:379-381 | No dsh path writes an attachment or a spill file; `home.Layout.Dirs()` (`internal/storage/home/home.go:76`) has no `cache/`; `home.Check` (`home.go:158`) refuses the whole home on a group-writable `spill/` | `DSH_SCENARIO_STORAGE6_SEED` has nothing to run; the listing of `cache/` fails; the POSIX refusal step contradicts the boot check |
| G8 RIPGREP-1 Windows speed-up | DH-S-18.md:312, answer "Open a follow-up workstream to speed up search.DirSource on Windows; keep the 3 s budget" | `search.DirSource` (`internal/util/search/source.go`) resolves every path through `os.Root` per listing and per open; the walker lists one directory at a time; no `_windows.go` | First 250 matches of sparse patterns take 5.4-19.2 s on a 22,247-file NTFS repo (`TODO` 19.2 s, `return nil` 9.9 s); budget is 3 s; Linux ext4 is at most 0.41 s |
| G9 FS-1 refusal codes | DH-S-18.md:284-285; DH-S-12.md:216-217, question `fs1-swap-io-codes` | `world/fs/local/local.go` `mapErr` maps Windows swap-transient errors to `fs/io` (2-5 per 1,000 calls) and once to `fs/permission-denied` | FS-1 fails on Windows: allowed codes are only `fs/sandbox-denied`, `fs/not-found`, `fs/not-directory` |
| G10 s17 job and committed inputs | DH-S-17.md:187, :109, :140 | `.github/workflows/harness-scenarios.yml` has `preflight`, `scenarios`, `s18-rehearsal`, `s18` and no `s17` job, though `tools/harness-gate/testdata/s17_job.golden` and `TestS17JobIsKeylessAndSelfHosted` exist; no S17 `DSH_SCENARIO_*` input is committed | The S17 run exists only as the by-hand form in `runbook-s17-wsl.md`; inputs live in an operator's shell |

### 1.3 Problem in one sentence

Ten named code paths that later operator runs depend on are absent from the worktree;
this story builds each one, behind the build boundary the records and the area documents
require, proven by tests runnable in the worktree, without touching any M2 record.

---

## 2. Goals and success criteria

Each gap is one stage. A stage is **done** when the criterion below holds **and** its
own tests plus the existing harness-gate gates on the changed packages pass. The proof
strategy for each criterion is fixed in architecture.md "Test & Environment Contract";
this table is the contract the stages and the evaluator check against.

| Gap | Done when (from the story brief, made checkable) | Primary proof (architecture ref) |
|---|---|---|
| G1 | A build with **no tags** lists `llm.claude-code` in `dsh catalog`; a layer inserting it registers route `claude-code`; a session can select it (`--model claude-code/<model>` or `session/model/set`) and a turn is answered against a stand-in client | catalogue golden; release-binary test with `claude-standin` (K1, K2, K23) |
| G2 | `harness-gate guarded` finds a real command for every input of DH-E-STORE-1, STORE-2 (WSL only), STORE-6 and DH-E-FS-3; each template resolves to `dsh-scenario-driver` (or, for `FS3_EDITOR`, a committed editor script); the driver's verbs work against a real `dsh --profile sdk` on a temp home | `guarded.Inputs` over scenario sources + `inputs.Load` of `guarded-dh-s-16.env`; driver integration test (K3, K4) |
| G3 | TOOLCHAIN-1's record clause and replay clause, and TOOLCHAIN-2's replay clause, each have a runnable path: a record command, `dsh headless --replay <dir>`, committed scenario directories in the `test/replay` layout, and a non-nil `ReplayCheck` | release-binary `--replay` tests; `dsh-replay record` against `claude-standin`; rehearse test (K5-K9) |
| G4 | `diag.crashtest` exists only in `testhook` builds; config `failure: load`, `panic`, `fault` each produce an owner-only report named on stderr and a non-zero exit; twelve load failures leave ten reports (`diag.MaxReports = 10`) | `go list -deps` absence check; built-testhook-binary tests (K10, K11) |
| G5 | The bash (and pwsh) tool result reports `owner` and `limits` in JSON and as `owner:` / `limits:` text lines; configured resource limits reach `subprocess.Spec.Limits` | executor tests with fake process; real-process test on the gate host's OS (K12) |
| G6 | A **release** `dsh` with `AGENTS.md` in the session workdir sends its content in the model request, and an edit is seen on the next request | release-binary test over an `llm.replay` layer's `requests` directory (K13, K14; depends on G3) |
| G7 | **Deliverable now:** `home.Ensure` creates private `cache/` and `cache/request-images/`; a group-writable `spill/` is refused by the spill store only; the committed seed path (`--replay storage6-seed`) runs on a release `dsh` and stores one spill file cited by one `tool/result` event. **Completion awaiting `storage6-image-input`:** the seed's input attachment (`pixel.png`, stored as one attachment and one request image) is built only after that answer, because `dsh headless` has no attachment input today; G7 is complete only when that leg lands too | home tests; boot-with-stub-catalogue test; seed-scenario release-binary test, spill leg now, image leg after the answer (K15, K16; depends on G3, G6) |
| G8 | `search.DirSource` returns the first 250 matches within 3 s on a reproducible 22,247-file NTFS corpus, output identical to the current code path, and Linux does not regress | `TestBudgetDirSourceFirstMatches` under the `budget` gate; differential golden (K17, K18) |
| G9 | Windows link-swap refusals map into `fs/sandbox-denied`, `fs/not-found`, `fs/not-directory`; a stable path keeps its original code; non-Windows unchanged | `classifyWith` unit tests on all OSes; NTFS swap stress test (K19) |
| G10 | `harness-scenarios.yml` has an `s17` job that is `workflow_dispatch`-only on the self-hosted signed-in WSL runner, equal to `s17_job.golden`; the workflow lints; `tools/harness-gate/inputs/s17.env` is committed and every input the job's tests read is loaded from it | `TestS17JobIsKeylessAndSelfHosted`, `TestS17JobIsDispatchOnly`, `TestWorkflowsLint`, `TestS17InputsLoadBeforeFirstReader`, `TestS17InputsValueShapes` (K20, K21) |

Story-level success: all ten stages merged, each green on `harness-gate` (default gates)
for its own commit; no file under `docs/stories/harness-DSH-M2/evidence/` and no
`closure.md` changed by any stage (INV-G8).

---

## 3. In scope

Per gap, exactly what the stage is allowed to add or change. Paths are the ones the
architecture names; a stage that needs a path not listed here must justify it in its
stage notes.

### 3.1 G1 -- Claude Code route in the release catalogue

- **Precondition check (story brief):** read M2 tech-spec.md and architecture.md for why
  the route is testhook-only. Finding (architecture.md sec. 2.1, G1 row):
  `testhook.go:74-81` says "No release build mounts the route **yet**"; areas/llm.md
  DH-D-LLM-12 is P0 and says the route is "registered by a configuration layer";
  `policy.Config.UnconfinedHelpers` (`world/sandbox/policy/policy.go:71-74`) exists so a
  compiled-in component can carry the exemption. The testhook-only wiring was a
  sequencing artefact, not a product decision, so no question is raised; the tradeoff
  (an unconfined helper in release code) is risk TS-R-1.
- New release item `llm.claude-code` in `internal/boot/builtin/routes.go`, added to
  `builtin.LLM()`; maps layer config onto `claudecode.Config` (no provider change).
- The one compiled-in unconfined-helper exemption, for `claudecode.RouteID` only.
- Catalogue golden row (`internal/boot/catalog/testdata/catalog.golden`) and one
  `optional.yml` row (no shipped profile mounts it).
- `internal/testkit/claudestandin` library and `internal/testkit/claudestandin/cmd/claude-standin` (`e2e` tag),
  extracted from `llm/provider/claudecode/standin_test.go`; the `claudecode` tests move
  onto the library with no behaviour change.
- Doc update: areas/llm.md implementation notes for the release item (no scenario text).

### 3.2 G2 -- STORE scenario driver

- **Precondition check (story brief):** establish whether a driver exists under another
  name. Finding (architecture.md sec. 2.2): searched `src/`, `tools/`, `test/`; the
  candidates (`src/sdk/sdk`, `host/conversation.Commands`, `testkit/launcher`,
  `testkit/scenario`, `harness-gate guarded`) do not create/fork/delete sessions or
  attach images outside a turn. **No driver exists**, so the stage builds one.
- `internal/testkit/scenariodriver` (library) and `internal/testkit/scenariodriver/cmd/dsh-scenario-driver` (build tags
  `testhook,e2e`): a `serve` verb owning a `dsh --profile sdk` child over stdio, short
  verbs over loopback, and store-level verbs (fork, images, large, delete, delete-begin,
  requests) on the home's SQLite store (settled `store-driver-channel` A).
- `tools/harness-gate/inputs` package (`inputs.Load`, the single inputs encoding) and the
  committed `tools/harness-gate/inputs/guarded-dh-s-16.env` with every
  `DSH_SCENARIO_STORE1_*`, `STORE2_*`, `STORE6_*`, `FS3_*` template.
- `tools/harness-gate/guardedrun.go`: build the driver beside `DSH_BIN` and put its
  directory first on `PATH`.
- Docs: a README for the driver's verbs and the inputs-file grammar.

### 3.3 G3 -- TOOLCHAIN record and replay

- Move `llm.replay` from `testhook.go` into the release `builtin.LLM()` (settled
  `replay-item-owner` A); unmounted by every shipped profile.
- `replay.Scenario` / `replay.ReadScenario` in `internal/llm/replay` (manifest type moved
  from `testkit/fixture`, which keeps a type alias).
- `dsh headless --replay <dir>` (`internal/cli/headless/args.go`, `run.go`) inserting an
  in-memory `llm.replay` layer; usage errors exit 64 (`cli/usage`).
- `test/replay/cmd/dsh-replay` (`replay` tag) with `record`, `replay`, `refresh`; record
  writes `session.jsonl` into a copy and renames only after comparison.
- Committed directories in the `test/replay/doc.go` layout:
  `src/harness/internal/testkit/scenarios/testdata/rehearsal-replay/` (full oracle set)
  and `src/harness/test/replay/testdata/toolchain-1/` (manifest and workspace seed).
- `tools/harness-gate/rehearse.go` `ReplayCheck` set in `runRehearse` (signature
  unchanged), executing only the host-matching rehearsed binary, keyless and signed out.
- Comment update in `guardedrun.go:276-279` (the build stays `-tags testhook`).

### 3.4 G4 -- HOST-4 crash component

- `internal/host/diag/recover.go`: `diag.Go`, a goroutine starter whose panic (including
  a `runtime.Error` from a fault) is recovered into `(*Path).Fatal` and then the
  launch's existing fatal stop.
- `internal/host/diag/crashtest` (`//go:build testhook`) and its item in
  `internal/boot/builtin/testhook.go`, with config `failure: load | panic | fault`.
- Product goroutines are **not** migrated to `diag.Go` in this story (TS-R-4).

### 3.5 G5 -- EXEC owner and limits

- `shellexec/tools.Result` gains `owner` and `limits` JSON objects and `owner:` /
  `limits:` text lines, copied from `subprocess.Process.Owner()` and `Process.Limits()`.
- `bash.Config` and `pwsh.Config` gain `Resources` (`json:"resources,omitempty"`);
  `shellexec.Limits` carries it; `Executor.Start` sets `subprocess.Spec.Limits`. No
  tool-input field (settled `exec-limits-source` A).
- Owner kind strings are the area-doc names `job-object`, `cgroup`, `process-group`
  (settled `exec-owner-vocabulary` A); the internal `subprocess.ControlGroup` constant
  is mapped, not renamed.
- The `survivors` field of DH-E-EXEC-10 is **not** in scope (sec. 4).

### 3.6 G6 -- CONTEXT-2 wiring

- **Precondition check (story brief):** the S18 CONTEXT-2 questions. DH-S-18.md:379
  (`s18-context2-storage6-unbuilt`) was answered for M2 ("They wait: no wiring moves
  into M2"); that answer scoped M2's own stages and is not contradicted here: this
  story is the closure plan's code part that builds the wiring, and the M2 record is
  not edited. The story-level decisions are recorded in architecture.md sec. 8.2
  (`context2-workdir-scope` settled A; `context2-route-item` open).
- Release item `context.instructions` (new `Context()` set in `internal/boot/builtin`)
  wrapping `instructions.Start`; added as a child of `agentpreset/presets/standard.yml`.
- Release item `session.views` providing `session/views.Key` in `builtin.Session()`;
  move `session.workdir`, `fs.local`, `fs.ops`, `sandbox.policy` and, by
  `title-boot-wiring`, `session.title` from `optional.yml` into `core.yml` and
  `base.yml` (architecture.md K14). `builtin.go` already notes that `session.title`'s
  bundle entries land with `session.views`, so the title wiring is part of this stage,
  not a separate one.
- Conditional K22 `llm.deepseek` endpoint route item, **only if** `context2-route-item`
  is answered A. The rest of G6 does not wait on it.
- Catalogue golden update; docs for the new items in areas/context-compaction-skill.md implementation notes (the area that owns DH-D-CONTEXT-2).

### 3.7 G7 -- STORAGE-6 seed and cache directory

- `home.Layout` gains `Cache()` and `CacheRequestImages()`, created private by
  `home.Ensure` (settled `s18-storage6-cache-dir` A).
- `home.Check` stops refusing the whole home for `spill/`; `spill/local.New` refuses
  with `spill/not-private` and only `storage.spill` and items needing it fail (settled
  `s18-storage6-spill-refusal` A).
- Release items `storage.attachments`, `storage.spill`, `storage.spill.policy`
  (`optional.yml` rows) and `fs.tools` moved from `testhook.go` (covered as the
  standard preset's declared child); optional `spill.Key` lookup in `world/fs/tools`.
- Committed seed scenario `src/harness/test/replay/testdata/storage6-seed/` with its
  `layer.yml`, run as `dsh --layer storage6-seed/layer.yml headless --replay
  storage6-seed` (settled `storage6-seed-path` A). Built now: the scripted `read big.txt`
  turn that stores one spill file. Waits on open question `storage6-image-input`: the
  input attachment (`pixel.png`) that stores one attachment and one request image, since
  `dsh headless` has no attachment input today (the recommended answer adds `--attach
  FILE`). G7 is not complete until that leg lands.

### 3.8 G8 -- RIPGREP-1 Windows speed-up

- `internal/util/search/source_windows.go` (directory-handle source with a bounded LRU
  handle cache) and `source_other.go` (current `source.go` body); `walk.go` directory
  read-ahead bounded at `R=8`. The scan scheduler in `grep.go:85-177` is unchanged.
- `internal/testkit/corpus/tree.go` deterministic generator from the committed shape
  `internal/testkit/corpus/testdata/deepseek-harness.shape.json` (22,247 files).
- `internal/util/search/budget_test.go` `TestBudgetDirSourceFirstMatches` (3 s, run by
  the existing `budget` gate) and a differential equivalence test against the `os.Root`
  reference path.

### 3.9 G9 -- FS-1 refusal codes

- **Precondition check (story brief):** `fs1-swap-io-codes` was unanswered in DH-S-12;
  it is answered A for this story (architecture.md sec. 8.2): the product re-resolves the
  path and classifies; the FS-1 allowed set is unchanged.
- `internal/world/fs/local`: `ident_windows.go` / `ident_other.go` (per-attempt
  identity capture), `swap_windows.go` / `swap_other.go` (classifier), `mutate.go`
  attempt records on `writeAt`, `deleteAt`, `moveAt`; `mapErr` keeps signature and body.

### 3.10 G10 -- s17 job and committed inputs

- `s17` job in `.github/workflows/harness-scenarios.yml`: `if: github.event_name ==
  'workflow_dispatch' && inputs.stage == 'DH-S-17'`, `runs-on: [self-hosted, linux,
  dsh-e1, dsh-signed-in-claude, dsh-signed-in-copilot]`; `s17_job.golden` gains one step
  (load committed inputs, after `Entry`).
- `tools/harness-gate/inputs/s17.env` (and committed layer files under
  `tools/harness-gate/inputs/s17/`), `harness-gate inputs --github-env`, and
  `workflow_lint_test.go` (actionlint library plus an embedded-shell parse).
- Reuses G2's `inputs` package (stated dependency).

---

## 4. Out of scope

From the story brief, verbatim in intent:

- Closing M1, or closing any M2 stage (DH-S-12 .. DH-S-18).
- Owner confirmations I2 Q4, I2 Q5, U-K2-5.
- Manual checks (including DH-S-16 checks 16.3 and 16.4, which G1 only makes observable).
- DH-S-15 step SHAs.
- Lab provisioning: the `dsh-m2-s18` environment, VMs, two-account machines, the SMB
  share, the signed-in self-hosted runner.
- The inherited lane test failures of DH-S-14.
- Any M3 work.
- Real-system runs: lanes (`win.ps1`, `wsl.sh`), `harness-gate guarded`, S17, S18,
  the `s17` job's dispatch, a live record against a signed-in client.

Further exclusions this spec draws from the records so stages do not drift:

- The `survivors` field of DH-E-EXEC-10 (G5 is owner and limits only, as briefed).
- A Copilot route in release builds (S17's `copilot-cli` legs stay recorded per
  M2-DEC-4; TS-R-5).
- Making the testhook-only shell tools (`shellexec.tools`) release-capable, which would
  un-break the shipped `standard` preset in release builds (TS-R-10).
- Migrating product goroutines onto `diag.Go`.
- Any edit to area-document **scenario text** (DH-E-* Given/When/Then), to
  `test/harness/acceptance-index.yaml` entries' `requires`, or to the FS-1 allowed set.
- The P1 request cache behaviour of DH-D-STORAGE-4 beyond creating `cache/` and
  `cache/request-images/`.

---

## 5. Non-goals

| Id | Non-goal | Why it is excluded |
|---|---|---|
| NG-1 | Producing evidence for any M2 scenario | M2-DEC-1 (pin 2): M1 is open; any run would be an M2 scenario run as evidence |
| NG-2 | Making a default `dsh` contact a model | INV-G1 / M2 INV-12: every new route item is unmounted by all shipped profiles; only an explicit layer inserts it |
| NG-3 | Relaxing any scenario's assertion to fit the code | The FS-1 allowed set, the RIPGREP-1 3 s budget and the STORAGE-6 layout stand as authored; the code moves, not the bar |
| NG-4 | A general driver or record framework | G2's driver serves exactly STORE-1, STORE-2, STORE-6 and FS-3; G3's front serves the `test/replay` layout. No new abstraction before the third repetition |
| NG-5 | A new search engine or scheduler | G8 changes the source and the walker's directory reads only; `grep.go`'s ordered parallel scan stays |
| NG-6 | Shipping test-only components | `diag.crashtest` (testhook), `dsh-scenario-driver` (`testhook,e2e`), `claude-standin` (`e2e`) never enter an untagged build (INV-G3) |
| NG-7 | Running the `s17` job or any lane from an agent | The job is dispatch-only on the signed-in runner; an agent never dispatches it |
| NG-8 | Fixing pre-existing release-build gaps not on the list | e.g. the `Broken` shipped `standard` preset in release (TS-R-10), Copilot release route (TS-R-5) |

---

## 6. Hard constraints

Every constraint is binding on every stage. A stage that cannot meet one stops and
raises an operator question; it does not reinterpret the constraint.

### 6.1 Operator pins and story rules

| Id | Constraint | Source |
|---|---|---|
| HC-1 | **M2-DEC-1 holds.** No stage runs an M2 scenario as evidence; edits any `docs/stories/harness-DSH-M2/evidence/DH-S-1..DH-S-18.md` record (status line, rows, manual checks, owner defaults); edits either `closure.md`; or changes built-through or impl.md ticks | Pin 2; story scope rules |
| HC-2 | **Acceptance is own tests plus the existing gates.** Each stage is accepted on its tests runnable in this worktree and the default `harness-gate` gates on the changed packages. Real-system runs (lanes, guarded, S17, S18) are not acceptance and must not defer or fail a stage | Pin 2; story scope rules |
| HC-3 | **Lane evidence is a record, not a live run.** Where any later stage scenario says "gate green on both lanes", it is verified against the committed harness-gate lane evidence records for the merged commit (intact clean-tree record per OS, every gate passes, exit 0, evidence doc records it with the SHA). No test in this story invokes `win.ps1` or `wsl.sh` | Pin 1 |
| HC-4 | **One gap per stage, no batching.** Each of G1..G10 is its own stage and commit (or squash) that a plain `git revert` undoes | Story scope rules |
| HC-5 | **Dependencies only where stated.** The stated dependencies are exactly: G3 on G1 (`claude-standin` and `llm.claude-code` are the record route), G6 on G3 (`llm.replay` in release), G7 on G3 and G6 (seed via `--replay`; bootable workdir topology), G10 on G2 (`inputs` package). No other ordering is assumed; G4, G5, G8, G9 are independent | Story scope rules; architecture.md sec. 3.3, 8.3 item 6 |
| HC-6 | **Unrecorded product decisions are questions.** A stage does not build the part that waits on an open question (sec. 7.2); the rest of the stage proceeds | Story scope rules |
| HC-7 | **Docs only for the new code.** Area-doc implementation notes and package READMEs may change; DH-E-* scenario text, the acceptance index's `requires`, and M2 records may not | Story scope rules; architecture.md sec. 1.2 |

### 6.2 Build and gate constraints

| Id | Constraint | Consequence |
|---|---|---|
| HC-8 | Go 1.27.4, `GOWORK=off` for release and rehearsal builds (DH-ADR-26) | Tests that build `cmd/dsh` use `GOWORK=off` and the gate's toolchain |
| HC-9 | Coverage gate: 85% per package, merged across processes | New packages (`scenariodriver`, `claudestandin`, `diag/crashtest`, `harness-gate/inputs`) ship tests sized to it; test programs' `main` packages follow the existing coverage policy for commands |
| HC-10 | Catalogue golden (`catalog.golden`, DH-T-BOOT-3, `TestCatalogListsComponentsByName`) and `profile.Coverage` over `optional.yml` | Every new release item lands with its golden row and either a layer entry or an `optional.yml` row in the same commit; the golden is regenerated with `-update` and reviewed |
| HC-11 | Cross-compile gate: `cmd/dsh` for six targets; `vet` per-OS build | `_windows.go` / `_other.go` splits (G8, G9) compile on every target; Windows halves run on this Windows worktree host, POSIX halves are compiled here and run later on lanes, non-blocking |
| HC-12 | Gate host has no docker and no pre-provisioned services | Only `service:filesystem`, `service:os-process`, `service:go-toolchain`, `service:sqlite`, `service:loopback-http` (architecture.md "Test & Environment Contract"); no signed-in client, no network model, no lab |
| HC-13 | Budget gate runs `^TestBudget` alone, uninstrumented (`gates.go:29-33, 718-725`) | G8's proof is a `TestBudget*` test, measured with `testkit/corpus` `Timer` and `MinSamples = 20` |
| HC-14 | Policy-text gate (M2-C-6): no shipped sandbox policy text without a passed DH-E-SANDBOX-7 run | G1 adds no policy text; the unconfined exemption is compiled-in Go, not policy text |

### 6.3 Product and safety constraints

| Id | Constraint | Gap | Check |
|---|---|---|---|
| HC-15 | No shipped profile or preset mounts `llm.claude-code`, `llm.replay`, `llm.deepseek` (if built), `storage.attachments`, `storage.spill`, `storage.spill.policy` | G1, G3, G6, G7 | INV-G1, `profile.Coverage` |
| HC-16 | `claudecode.RouteID` is the only unconfined helper kind compiled into any release item | G1 | INV-G2 |
| HC-17 | Test-only components are absent from an untagged build | G2, G4 | INV-G3, `go list -deps` on `cmd/dsh` |
| HC-18 | `--replay` reaches only `llm.replay`; never a live route | G3 | INV-G4 |
| HC-19 | No committed inputs file contains a credential or model-key name; every value single-quoted and decoding identically under `inputs.Load`, `sh` and the `win.ps1` parser | G2, G10 | INV-G7, INV-G9, `modelKeyRefs` |
| HC-20 | Search output (files, lines, order) identical to the current `os.Root` path for every pattern and limit; the 3 s budget is not changed | G8 | INV-G5, differential golden |
| HC-21 | The swap classifier never rewrites an error for a stable path (same canonical path, parent ID, target state under the captured write root) or when no identity was recorded; non-Windows behaviour unchanged | G9 | INV-G6 |
| HC-22 | The `s17` job is `workflow_dispatch`-only, keyless, on `[self-hosted, linux, ...signed-in labels]`; no push or PR trigger changes | G10 | `TestS17JobIsDispatchOnly`, golden |
| HC-23 | Additive result fields only: `owner` / `limits` are new JSON objects; existing fields unchanged; absent `resources` means no limits, as today | G5 | executor tests |
| HC-24 | The scoped spill refusal refuses less than today, never more; an older binary on a newer home ignores `cache/` | G7 | home tests |

---

## 7. Decisions

### 7.1 Settled for this story

Recorded in architecture.md sec. 8.2 as operator answers given to this story. Stages
build to these and offer no alternative branch.

| Id | Gap | Contract |
|---|---|---|
| `toolchain2-replay-form` | G3 | `dsh headless --replay <dir>` inserts an `llm.replay` layer; `ReplayCheck` runs it |
| `replay-item-owner` | G3, G6, G7 | G3 moves `llm.replay` to release; G6 and G7 depend on G3 |
| `host4-crash-boundary` | G4 | `diag.crashtest` behind `testhook`; HOST-4 legs run on the testhook build of the same commit |
| `exec-owner-vocabulary` | G5 | `owner.kind` in `job-object`, `cgroup`, `process-group` |
| `exec-limits-source` | G5 | limits come from `bash.Config` / `pwsh.Config` only |
| `store-driver-channel` | G2 | SDK stdio for turns plus direct store operations in the driver |
| `context2-workdir-scope` | G6 | G6 boots `session.views` and mounts `session.workdir`, `fs.local`, `fs.ops`, `sandbox.policy` |
| `s18-storage6-cache-dir` | G7 | `home.Ensure` creates `cache/` and `cache/request-images/` private now |
| `s18-storage6-spill-refusal` | G7 | a group-writable `spill/` fails only the spill store and items needing it; `home.Check` changes |
| `storage6-seed-path` | G7 | committed `dsh headless --replay` seed under `test/replay/testdata/storage6-seed/` |
| `fs1-swap-io-codes` | G9 | the product maps Windows swap errors by re-resolving the path |

Pre-answered in the story brief (no question needed): G4 "Build a test-only crash
component in a follow-up workstream"; G8 "speed up search.DirSource on Windows; keep the
3 s budget"; G2 "Add a follow-up workstream for a scenario driver"; G1 "Pause until a
stage adds the Claude Code route to the release build".

**Reconciliation with M2-era record answers.** DH-S-18.md:379-381 records M2-era answers
to the same STORAGE-6 / CONTEXT-2 questions: `s18-context2-storage6-unbuilt` "They wait:
no wiring moves into M2"; `s18-storage6-cache-dir` "the row waits for the request
cache"; `s18-storage6-spill-refusal` "The boot refusal stands (no code change)". Those
answers bound M2's own stages. The owner-reviewed closure plan makes this story the
place where the wiring is built, and the story-level answers above re-decide
`s18-storage6-cache-dir` and `s18-storage6-spill-refusal` for the code. Per HC-1 the M2
record keeps its text; updating the record to the new answer is an owner action outside
this story. This divergence is tracked as TS-R-11.

### 7.2 Open (owned by architecture.md sec. 8.2)

| Id | Gap | What waits | What does not wait |
|---|---|---|---|
| `context2-route-item` | G6 | K22 `llm.deepseek` endpoint route item (the CONTEXT-2 scenario's scripted route) | Instruction loading, `session.views`, workdir mounts, keyless proof via `llm.replay` |
| `workflow-lint-tool` | G10 | Embedded-shell half of `TestWorkflowsLint` (tool-module dependency choice) | Job, golden, inputs file, Actions-schema lint |
| `storage6-image-input` | G7 | The seed's input attachment: its input form on `dsh headless`, the stored attachment and the request image (G7 completion) | `cache/` layout, scoped spill refusal, the seed scenario's spill leg |

This document raises no further question: every other gap either had its answer in the
brief or in sec. 7.1.

---

## 8. Risks

Likelihood (L) and impact (I) are High / Medium / Low.

| Id | Risk | L | I | Mitigation | Owner gap |
|---|---|---|---|---|---|
| TS-R-1 | G1 puts an unconfined-helper exemption into release code; a future item could copy the pattern | M | H | Exemption compiled for `claudecode.RouteID` only (HC-16); route unmounted by default (HC-15); a test enumerates release resolvers | G1 |
| TS-R-2 | Moving `llm.replay` (G3) and adding storage items (G7) widens the release surface | M | M | Each item unmounted by default; `llm.replay` reads only an operator-named directory and contacts nothing (R-2, R-9 of architecture) | G3, G7 |
| TS-R-3 | Dependency chain G1 -> G3 -> G6 -> G7 serialises four of ten stages; a slip in G1 or G3 blocks G6/G7 | H | M | Start G1 and G3 first; G4, G5, G8, G9 run in parallel; G6's non-replay parts (items, golden, preset child) can be built before G3 merges but not accepted | G1, G3, G6, G7 |
| TS-R-4 | `diag.Go` is adopted only by the crash component; product goroutine panics still bypass `diag.Fatal` | H | L | Documented in areas/host-telemetry.md implementation notes as follow-up; HOST-4 legs exercise the helper, not every goroutine | G4 |
| TS-R-5 | S17 also needs a Copilot route in release; G1 alone does not make all of S17 observable | M | M | Out of scope; S17 `copilot-cli` legs stay recorded per M2-DEC-4 | -- |
| TS-R-6 | G8 may not reach 3 s on NTFS with source and walker changes alone (19.2 s worst case is about 6x over) | M | H | Measure each change against `TestBudgetDirSourceFirstMatches` on this Windows host before stacking the next; if the budget is not met with output equivalence intact, stop and raise a question (the budget is not changed, HC-20) | G8 |
| TS-R-7 | G8 read-ahead and handle cache raise memory and handle use on huge trees | L | M | Read-ahead bounded at `R=8`, LRU handle cache fixed size, released on cancel; memory-limited budget rerun | G8 |
| TS-R-8 | G9's classifier hides a real permission bug as `fs/not-found` | L | H | Rewrites only when re-resolution fails or finds a different identity (HC-21); errno 5 transient only with a recorded reparse side; stable-path tests keep the original code | G9 |
| TS-R-9 | Catalogue golden churn: G1, G3, G6, G7 each change `catalog.golden` and `optional.yml`, producing merge conflicts between stages | H | L | Land in dependency order; each stage regenerates the golden on its rebase; review the diff row by row | G1, G3, G6, G7 |
| TS-R-10 | The shipped `standard` preset is `Broken` in a release build (its `shellexec.tools` child is testhook-only), so G6's `context.instructions` and G7's `fs.tools` do not mount in a default release session | H | M | Pre-existing, not one of the ten gaps; G6/G7 proofs use a test- or seed-local null merge and assert the revision is usable; `TestReleaseStandardPresetChildren` pins today's single issue; follow-up for the owner | G6, G7 |
| TS-R-11 | G7's code follows this story's answers while DH-S-18.md:380-381 still records the opposite M2-era answers; a later operator run reading the record may expect the boot refusal | M | M | Sec. 7.1 reconciliation; the owner updates the record outside this story (HC-1); the e2e and implementation plans cite this story's answer ids | G7 |
| TS-R-12 | New tool-module dependencies (actionlint, `mvdan.cc/sh`) for the workflow lint | M | L | Pinned in `tools/harness-gate/go.mod` under the tools module's policy; embedded-shell half waits on `workflow-lint-tool` | G10 |
| TS-R-13 | The driver bypasses the host for fork and delete, so a scenario can pass while the host-side path is untested | M | M | Store-level leases and `session/owned` still apply; the driver is test-only; the gap the scenario tests is the store, not a host verb that does not exist | G2 |
| TS-R-14 | A stage edits an M2 record or ticks impl.md by habit when its code lands | L | H | INV-G8 review item on every stage; the trace gate is unchanged; evaluator checks the diff path list | all |
| TS-R-15 | Tests that build `dsh` and helper programs are slow and flaky under race/shuffle on the gate host | M | M | Build once per package with `TestMain` into a temp dir; no fixed ports (`127.0.0.1:0`); no sleeps for sequencing | G1, G2, G3, G4, G6, G7 |

Rollback: every stage is one revertible commit with no data migration; per-gap rollback
is in architecture.md sec. 8.4. Revert order respects HC-5 (G7 before G6, G6 before G3,
G3 before G1).

---

## 9. Traceability

| Gap | Record line | Area doc / decision | Scenario IDs enabled (run later, not here) |
|---|---|---|---|
| G1 | DH-S-16.md:95-99 | areas/llm.md DH-D-LLM-12, DH-ADR-LLM-10 | DH-S-16 checks 16.3, 16.4; S17 `claude-code` legs |
| G2 | DH-S-16.md:72 | areas/storage.md; DH-S-16 `store-command-templates`, `requires-executing-stage` | DH-E-STORE-1, STORE-2 (WSL), STORE-6, DH-E-FS-3 |
| G3 | DH-S-17.md:91; DH-S-18.md:134 | areas/util-test-support.md (modes `replay`, `record`, `refresh`) | DH-E-TOOLCHAIN-1, DH-E-TOOLCHAIN-2 replay clause |
| G4 | DH-S-18.md:172 | impl.md DH-E-HOST-4 ("a test-only component, enabled by configuration ...") | DH-E-HOST-4 load, panic, fault, twelve-failure legs |
| G5 | DH-S-18.md:214 | areas/execution.md DH-E-EXEC-1, DH-E-EXEC-10 | DH-E-EXEC-1, DH-E-EXEC-10 (owner, limits) |
| G6 | DH-S-18.md:352-354, :379 | DH-D-CONTEXT-2 | DH-E-CONTEXT-2 |
| G7 | DH-S-18.md:355-357, :379-381 | areas/storage.md DH-E-STORAGE-6, DH-D-STORAGE-4 | DH-E-STORAGE-6 |
| G8 | DH-S-18.md:312 | DH-ADR-RIPGREP-1 | DH-E-RIPGREP-1 (Windows) |
| G9 | DH-S-18.md:284-285; DH-S-12.md:216-217 | `fs1-swap-io-codes` | DH-E-FS-1 (Windows) |
| G10 | DH-S-17.md:109, :140, :187 | `runbook-s17-wsl.md` | S17 job dispatch |

---

## 10. Consistency notes for sibling documents

1. architecture.md is the source for component ids (K1-K23), invariants (INV-G1..G9) and
   the Test & Environment Contract; this spec references them and adds no component.
2. HC-5 lists the same five dependencies as architecture.md sec. 8.3 item 6; the
   implementation plan's stage order must honour them and keep G4, G5, G8, G9 free.
3. Sec. 7.1 adds a reconciliation the architecture does not state: DH-S-18.md:380-381
   records opposite M2-era answers for G7. The architecture should cite this (TS-R-11).
4. architecture.md sec. 2.1 (G5 row) names the code constant `control-group`, while the
   settled vocabulary is `cgroup`; this spec treats the result string as `cgroup`
   (mapped, constant not renamed). The e2e scenarios must assert `cgroup`.
5. e2e-scenarios.md must not plan any row as a live lane, guarded, S17 or S18 run (HC-2,
   HC-3).
