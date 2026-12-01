# harness:DSH-VET-BASE -- Architecture

Story: **dsh base vet repair -- clear main's vet findings so lanes pass gate 2**.
Kind: repair. No new product behaviour. Story points: 8.

Sibling plan docs (written in parallel, referenced by name, not duplicated):
`tech-spec.md` (exact code shapes per site), `implementation-plan.md` (stage
checklists), `e2e-scenarios.md` (acceptance scenarios). This document owns the
component model, the data model of a finding and a stage, the interfaces
between the parts, the sequence flows, and the Test & Environment Contract the
other three must honour.

---

## 0. Binding frame

Two operator decision pins override everything in this story, including this
document. They are restated here so every section below can be checked
against them.

| Pin | Rule | Architectural consequence |
|---|---|---|
| P-1 | Fix the code, never the check. No change to `tools/harness-gate` (analyzers, gate, gate order, `vetTagSets`, rule text); no baseline or exemption file. `//lint:ignore` only where the analyzer's message offers it and the reason is true: an `unsafe` import naming the Windows API that needs it, or a type assertion that cannot fail by construction. Tests keep their meaning: `time.Sleep` becomes `testing/synctest` or an explicit signal; no deleted test, weakened assertion, `t.Skip`, or build-tag hiding. | `tools/harness-gate/**` is a read-only component (C3). Directives this story adds: the two `typeassert` directives on `unsafe` imports (sec. 6.4), and -- by operator amendment P-1a below -- reasoned `//lint:ignore scenarioimport` directives on the 12 R3 files only (sec. 6.5). |
| P-1a | **Operator amendment (answer to `scenario-product-imports`):** "Allow a reasoned `//lint:ignore scenarioimport` on these 12 files only (amend pin 1 and Done-when)." | The amendment is closed-world: the 12 files are listed by path in sec. 6.5; a `scenarioimport` directive on any other file fails C8. One directive per flagged import spec (the gate rejects `//lint:file-ignore`, `directive.go:30-31`), each with a true reason naming the product package and why the component test needs it. |
| P-2 | Acceptance per stage = the 18 vet runs exiting 0 for that stage's slice on current main, plus `-race` tests of the touched packages, run in the worktree. Lanes, guarded, S17 and S18 runs are not acceptance. No stage edits any `docs/stories/harness-DSH-*/evidence` record, `closure.md`, built-through or `impl.md` ticks. | C8 (Stage Acceptance Verifier) runs only in-process commands on the gate host (sec. 9). No component writes under `docs/stories/harness-DSH-*/evidence/`. |

The story's own "Done when" adds one quantitative invariant used throughout,
as amended by P-1a: **the exception total may grow only by the reasoned
`unsafe` directives and the reasoned `scenarioimport` directives on the 12 R3
files**. With
P-1 this means a by-construction `//lint:ignore typeassert` on an assertion is
*permitted by P-1 but excluded by Done-when*; this architecture therefore adds
**zero** assertion directives and converts every unchecked assertion
(sec. 6.4, invariant I-4).

---

## 1. Problem, as measured on this tree

Reproduced on `8caba586` (this worktree's base) on Windows with
`GOWORK=off go -C tools/harness-gate build -o <out>/hg.exe .` and the 18 runs of
sec. 5.1:

- Standard `go vet`: clean in all 9 (module x tag set) runs.
- `-vettool=<out>/hg.exe` with `HARNESS_GATE_VETTOOL=1`: exits 1 for `src/go`
  and `src/harness` in all three tag sets; `src/sdk` exits 0.
- **255 unique findings in 86 files** after de-duplicating the three tag sets
  (a finding in an untagged file is reported once per tag set that compiles it).

| Check (analyzer) | Rule id in message | Findings | Files | Story estimate |
|---|---|---:|---:|---|
| `nosleep` | QG-4 | 120 | 56 | 120 |
| `scenarioimport` | DH-D-UTIL-8 | 79 | 18 | ~80 in 18 files |
| `typeassert` (32 assertions + 2 `unsafe` imports) | DH-ADR-TOOLCHAIN-8 | 34 | 16 | ~30 + 2 |
| `cleanup` (15 goroutines + 6 listeners) | QG-5 | 21 | 15 | 21 |
| `onespawn` | SP-12 | 1 | 1 | 1 |
| **Total** | | **255** | **86** | 255 in 86 |

Exception baseline (computed with the gate's own `analyzers.Exceptions` over
the same file walk as `printExceptions`, see C2):

```
exceptions: 101 (SA1019 1, SA2001 1, U1000 1, cleanup 2, errdiscard 1, onespawn 1, scenarioimport 41, typeassert 53)
```

Two observations from reproduction that shape the design:

1. **The full gate never reaches gate 2 on `8caba586`.** Gate 1 (gofmt) fails
   on `src/harness/internal/delegate/steer/steer.go` and
   `src/harness/internal/util/egress/sysproxy_other.go` (both lack a final
   newline; introduced by #397). The gate's printed `exceptions:` line is
   therefore unavailable from a full gate run on current main, so C2 defines
   a probe that prints the identical line without running the gate (sec.
   5.3). **Operator answer `gofmt-final-newline`: fold the gofmt fix into
   S1.** S1 adds the missing final newline to both files (a whitespace-only
   edit, `gofmt -l` then prints nothing), so from S1's merge the full gate
   reaches gate 2 and prints its own `exceptions:` line, which C2 then
   cross-checks against the probe.
2. **The 18 runs are host-OS scoped.** `go vet` only compiles files whose
   `GOOS` constraint matches the host, so `*_windows.go` findings
   (`internal/util/search/source_windows.go:13`,
   `test/e2e/harness-DSH-M3/s510_capture_windows_test.go:9`) appear only on a
   Windows host, and `*_linux.go`/`*_darwin.go` findings only on theirs. The
   WSL lane failed gate 2 as well, so C8 adds an *advisory* (non-acceptance)
   cross-OS census (sec. 5.1.3).

---

## 2. Architectural invariants

| Id | Invariant | Enforced by |
|---|---|---|
| I-1 | `tools/harness-gate/**` is byte-identical at every stage's merge commit to its state on the stage's base. | C8 step `git diff --quiet <base> -- tools/harness-gate` |
| I-2 | Ownership is unique per **finding**: each of the 255 findings, keyed by its *(file, rule-family)* pair, belongs to exactly one stage. A file may carry findings of several rule families and so appear in more than one stage (the 7 R3 files are in S7 for `nosleep`/`cleanup` and in S8 for `scenarioimport`). Where that happens the stages are ordered by a hard dependency (S8 starts only after S7 merges), so two concurrently open stages never edit the same file. | Slice map and dependency column, sec. 7 |
| I-3 | Exception total after the story = baseline + number of `unsafe` imports reported by `typeassert` at story end (2 at `8caba586`) + number of `scenarioimport` directives S8 adds on the 12 R3 files (P-1a; at most the R3 `scenarioimport` findings open at S8 start, 72 at `8caba586`). Stages S1-S7 and S9 never grow `scenarioimport`; S8 grows it only on the 12 listed files. | C2 probe before/after every stage |
| I-4 | No unchecked assertion is replaced by `v, ok := x.(T); if !ok { panic(...) }`. A conversion either removes the assertion structurally (typed container, generic accessor, type switch) or routes the impossible case into an error path the caller already handles. | Review rule in C5; tech-spec per site |
| I-5 | A scenario file (as `ScenarioImportFindings` classifies it) never gains a new harness-internal import while another rule is being fixed in it. In particular a `nosleep` fix in a scenario file may not import `internal/testkit/procwait` or `internal/testkit/clock` directly. | C6 facade (`scenario.Until`, `scenario.Poll`); C8 census |
| I-6 | No test is deleted, skipped, weakened, or moved under a build tag; no build tag is *removed* from a file that needs a provided service (Chromium, a real model, a signed-in client), because that would move it into the default `test` gate where the service does not exist. | Review rule; P-1 |
| I-7 | No product behaviour changes. Non-test source edits are limited to exactly: (a) assertion conversions in the 15 non-test `typeassert` files; (b) one generic accessor in `internal/host/web` (C7); (c) the `os/exec` -> `internal/world/subprocess` swap in `internal/testkit/claudestandin/main.go` (a test-kit command); (d) the C6 facade's new test-kit source files in `internal/testkit/scenario` (`browser.go`, `wait.go`: thin wrappers over `testkit/browser` and `testkit/procwait`, no product import); (e) the final-newline-only fix in `internal/delegate/steer/steer.go` and `internal/util/egress/sysproxy_other.go` (operator answer, S1). New test files are allowed only as proofs this document names, exhaustively: `internal/host/web/formas_test.go` (C7, S1); `internal/host/dirbrowse/scan_internal_test.go` in **package `dirbrowse`** (the typed-heap proof needs the unexported `largest`, which the existing external `scan_test.go`, package `dirbrowse_test`, cannot reach; S1); `internal/ui/render/markdown_internal_test.go` in package `render` (renderer-func error, `html` propagation, `Markdown` fallback; S2); `internal/testkit/claudestandin/main_test.go` plus `internal/testkit/claudestandin/testdata/stream.golden.jsonl` and `testdata/start_failure.golden.txt` (sec. 6.3; S2); C6 facade tests `internal/testkit/scenario/{browser,wait}_test.go` (S6). | Stage scope, sec. 7 |
| I-8 | Each stage re-runs the census on current main at its start and fixes every finding its slice predicate matches, including findings that appeared after `8caba586`. | SF-1 |

---

## 3. Components

```
              +-----------------------------+
              | C1 Finding Census           |  18 vet runs (+ advisory cross-OS)
              | (go vet, hg.exe vettool)    |------------------+
              +-------------+---------------+                  |
                            | Finding[]                        |
                            v                                  |
+------------------+   +----+-------------------+   +----------+---------+
| C3 Analyzer Suite|-->| C4 Slice Router        |   | C2 Exception Ledger|
| (read-only)      |   | (stage slice predicate)|   | (analyzers.        |
+------------------+   +----+-------------------+   |  Exceptions probe) |
                            | Finding[] of slice    +----------+---------+
                            v                                  |
              +-------------+---------------+                  |
              | C5 Remediation Catalog      |                  |
              | (per-rule fix patterns)     |                  |
              +---+-----------+---------+---+                  |
                  |           |         |                      |
                  v           v         v                      |
     +------------+--+  +-----+------+  +---------------------+ |
     | C6 Scenario   |  | C7 Form     |  | Existing kit:       | |
     | Kit Facade    |  | Accessor    |  | testkit/clock,      | |
     | (testkit/     |  | (host/web)  |  | testkit/procwait,   | |
     |  scenario)    |  +-------------+  | world/subprocess    | |
     +---------------+                   +---------------------+ |
                            |                                    |
                            v                                    v
              +-------------+------------------------------------+---+
              | C8 Stage Acceptance Verifier                         |
              | 18 runs exit 0 for slice, -race of touched pkgs,     |
              | exceptions before/after, I-1 diff check              |
              +-------------+----------------------------------------+
                            |
                            v
              +-------------+---------------+
              | C9 Stage PR / Story Closeout|  (no evidence-record edits)
              +-----------------------------+
```

### C1 Finding Census
- **Responsibility.** Produce the authoritative list of findings for a commit.
  Builds the gate binary once (`GOWORK=off go -C tools/harness-gate build -o
  <out>/hg.exe .`) and runs, from each of `src/go`, `src/sdk`, `src/harness`,
  for each tag set of `vetTagSets` (`-tags=`, `-tags=replay,scenario,bench`,
  `-tags=e2e`), both `GOWORK=off go vet <tags> ./...` and `GOWORK=off
  HARNESS_GATE_VETTOOL=1 go vet <tags> -vettool=<out>/hg.exe ./...`. This is
  exactly `vetGate` in `tools/harness-gate/gates.go`, minus `printExceptions`.
- **Owns.** The parsing of `file:line:col: message` lines into `Finding`
  (sec. 4.1) and their de-duplication across tag sets.
- **Does not own.** Any decision about what is a finding (C3 owns that).

### C2 Exception Ledger
- **Responsibility.** Print the same `exceptions: N (check n, ...)` line the vet
  gate prints, before and after each stage.
- **Mechanism.** `analyzers.Exceptions(paths)` over the files `goFiles` would
  walk (every `.go` file of the three modules, skipping `testdata`, `vendor`,
  dot- and underscore-directories and nested modules). Because gate 1 fails on
  main (sec. 1), the ledger is produced by a **scratch probe** outside the
  repository: a throw-away module with `replace
  github.com/smartpcr/agent-plugin/tools/harness-gate => <repo>/tools/harness-gate`
  whose `main` mirrors `goFiles` and calls `analyzers.Exceptions`. It is never
  committed (P-1: no new tooling in the gate; I-1). When gate 1 passes, the full
  gate's own line is used instead and must equal the probe's.
- **Baseline.** `101 (SA1019 1, SA2001 1, U1000 1, cleanup 2, errdiscard 1,
  onespawn 1, scenarioimport 41, typeassert 53)`.

### C3 Analyzer Suite (read-only)
`tools/harness-gate/analyzers`, `All = {nosleep, onespawn, cleanup, fuzzcheck,
rootcall, typeassert, scenarioimport, lintignore}`. Frozen by P-1. The
architecture depends on these exact predicate behaviours, read from source:

| Analyzer | Predicate facts this design relies on |
|---|---|
| `nosleep` (`nosleep.go`) | Any reference to `time.Sleep` in a `_test.go` file, called or not. Non-test files are not checked. A ticker, timer, `time.After`, `context.WithTimeout` or `synctest` are not findings. |
| `cleanup` (`cleanup.go`) | Per test function (any func/func-lit with a `*testing.T/B/F` or `testing.TB` param; nested test funcs judged alone): a `go` statement is released by **any** `t.Cleanup` on the same `t`; a `net.Listen*` / `httptest.New*Server` / `os.StartProcess` / `(*exec.Cmd).Start` is released only by a `t.Cleanup` whose argument references the variable (or selector root) that received it. A discarded result can never be released. |
| `typeassert` (`typeassert.go`) | Non-test files: every `x.(T)` not the sole RHS of a two-value assign/`var`; type switches are fine. Every file incl. tests: every `import "unsafe"`. Message offers `//lint:ignore typeassert <reason>`. |
| `scenarioimport` (`scenarioimport.go`) | A *scenario file* is a `_test.go` that (a) lies under `internal/testkit/scenarios/`, or (b) has a `//go:build` line that **names** `scenario` (even negated, e.g. `!scenario`), or (c) imports `internal/testkit/scenario`. In a scenario file every import of a `.../src/harness/internal/...` path other than exactly `internal/testkit/scenario` or `internal/testkit/launcher` is a finding. Sub-packages of those two are **not** allowed. Message offers no `//lint:ignore`. An in-package test file does not import its own package, so it produces no finding for it. |
| `onespawn` (`onespawn.go`) | Non-test file importing `os/exec` outside `internal/world/subprocess`; a `subprocess.Spec` literal without `Launch`. |
| `lintignore` (`directive.go`) | Every `//lint:ignore` names a known check and has a reason; `//lint:file-ignore` is always a finding. |

### C4 Slice Router
- **Responsibility.** Map every finding to the stage that owns it, by a *slice
  predicate* = (path set, rule family). The predicate, not the finding list,
  is the contract, so findings that appear after `8caba586` route
  deterministically (I-8).
- **Fallback.** A finding no predicate matches (a new package) belongs to the
  open stage with the same rule family whose package group is the nearest
  ancestor directory; if none is open, to the conditional sweep stage S9
  (sec. 7).

### C5 Remediation Catalog
The fix patterns per rule, sec. 6. Owns the decision trees and the review
rules (I-4, I-5, I-6). Tech-spec instantiates them per site.

### C6 Scenario Kit Facade (`internal/testkit/scenario`)
- **Responsibility.** Expose, through one of the two packages a scenario file
  may import, the *test-kit infrastructure* scenario files currently reach
  through other `internal/testkit/*` packages: the Chromium driver
  (`internal/testkit/browser`), the bounded poll (`internal/testkit/procwait`)
  and, if its surface allows (sec. 6.5), the driver used by
  `human_grant_rig_test.go` (`internal/testkit/scenariodriver`).
- **Placement.** `internal/testkit/scenario` (new files, e.g. `browser.go`,
  `wait.go`), not `launcher`: `launcher` is the process starter and stays
  free of Chromium. `scenario` already imports `launcher`, `dshbin`,
  `temphome` and `world/subprocess`; adding `testkit/browser` and
  `testkit/procwait` adds no product package (browser imports only
  `util/herr`, `world/sandbox`, `world/subprocess`, chromedp).
- **Boundary rule.** The facade re-exports **test-kit** capabilities only. It
  never re-exports a product package (`internal/ui/...`, `internal/host/...`,
  `internal/session/...`, `internal/agent`, `internal/llm/...`,
  `internal/storage/...`, `internal/human/...`). A product dependency of a
  scenario is R3 (sec. 6.5), resolved by the operator's P-1a answer (reasoned directives on the 12 listed files only).
- **Cycle rule.** Every package the facade adds to `scenario`'s import set
  must not be (or depend on) a package whose in-package scenario tests import
  `scenario`. Verified by compiling `-tags=replay,scenario,bench` (C1 does this).

### C7 Form Accessor (`internal/host/web`)
- **Responsibility.** Replace the 17 `rq.Form().(*xForm)` assertions (the
  same 17 sites listed in sec. 6.4: `host/routes/sessions/routes.go` 6,
  `host/routes/workspaces/routes.go` 6, `host/routes/workspaces/human.go` 1,
  `ui/composer/routes.go` 1, `ui/interaction/questionroutes.go` 1,
  `ui/keys/route.go` 1, `ui/theme/theme.go:266` 1 -- theme's `*form` is also
  read through `rq.Form()`) with one tested, typed accessor next to
  `(*Request).Form() any` (`internal/host/web/pipeline.go:252`).
- **Why a component.** 17 hand-written comma-ok branches would add 17
  unreachable error branches across six packages (coverage-gate drag) and
  invite the panic sham I-4 forbids. One generic accessor holds the single
  comma-ok, its mismatch path returns the pipeline's existing internal-error
  `*Problem`, and one unit test in `host/web` covers both branches.

### C8 Stage Acceptance Verifier
Runs SF-4: the 18 runs (C1) on the stage branch rebased on current main, the
slice-scoped zero check, `-race` tests of every touched package, the C2
before/after line, the I-1 diff check. Detailed in sec. 9.

### C9 Stage PR / Story Closeout
- PR body carries the Stage Report (sec. 4.5). It does not edit any
  `docs/stories/harness-DSH-*/evidence/*`, `closure.md`, built-through or
  `impl.md` tick (P-2).
- Story closeout: on the final merged commit the full census is 0 and the
  ledger equals I-3's target; the operator then retries harness:DSH-M4
  stage 2.5 (outside this story).

---

## 4. Data model

### 4.1 Finding
| Field | Type | Source / meaning |
|---|---|---|
| `check` | enum `nosleep\|cleanup\|scenarioimport\|typeassert\|onespawn\|lintignore\|...` | Derived from the rule id in the message: QG-4, QG-5, DH-D-UTIL-8, DH-ADR-TOOLCHAIN-8, SP-12 |
| `kind` | enum | Sub-kind: `goroutine\|listener\|child` (cleanup), `assert\|unsafe` (typeassert), the imported rel path (scenarioimport) |
| `module` | `src/go\|src/sdk\|src/harness` | Run directory |
| `file` | repo-relative path, `/` separators | From the diagnostic |
| `line`, `col` | int | From the diagnostic |
| `message` | string | Verbatim analyzer message |
| `tagSets` | set of `none\|layers\|e2e` | Every tag set that reported it |
| `goos` | `windows\|linux\|darwin` | Host OS of the census |
| `key` | `(file, line, col, check)` | De-dup key across tag sets |
| `stage` | stage id | Assigned by C4 |

### 4.2 Scenario file classification (for `scenarioimport` only)
| Field | Values |
|---|---|
| `trigger` | `dir` (under `internal/testkit/scenarios/`), `tag` (build line names `scenario`), `helper` (imports `internal/testkit/scenario`) |
| `testPackage` | `in-package` / `external (_test)` |
| `imports` | list of harness-internal rel paths, each tagged `kit` (`internal/testkit/*`) or `product` |
| `route` | `R1` (kit only -> facade), `R2` (not a scenario in substance / self-import only -> reshape so the analyzer has nothing to report), `R3` (product imports -> P-1a reasoned directive; closed list of 12 files) |

### 4.3 Slice (stage)
| Field | Meaning |
|---|---|
| `id` | S1..S9 |
| `predicate` | path globs + rule families (sec. 7) |
| `files@8caba586` | the files the predicate matched at the base (<= ~20) |
| `dependsOn` | stage ids / operator answers |
| `touchedPackages` | packages whose files change (feeds `-race`) |

### 4.4 ExceptionTotals
Exactly `analyzers.ExceptionTotals{Total int; ByCheck map[string]int}` and its
`String()` form. Two snapshots per stage: `before` (stage base) and `after`
(stage head). Allowed delta per stage: `+k` on `typeassert` where `k` is the
number of `unsafe` imports the stage gives a reasoned directive; in S8 only,
`+d` on `scenarioimport` where `d` is the number of P-1a directives S8
adds, every one in one of the 12 R3 paths of sec. 6.5 (`d <= 72` at
`8caba586`). Every other check, and `scenarioimport` in every stage other than
S8 or on any path outside the 12, must have delta 0; C8 fails the stage
otherwise.

### 4.5 Stage Report (PR body, not a repo file)
| Field | Content |
|---|---|
| `base` | current-main SHA the stage was rebased on |
| `censusBefore` | count of slice findings at base, by check (including new-since-8caba586) |
| `censusAfter` | must be 0 for the slice; full-tree count for information |
| `exceptionsBefore/After` | the two C2 lines |
| `directivesAdded` | each new `//lint:ignore` with check, file:line and reason. Allowed: `typeassert` on an `unsafe` import naming the Windows API (any stage that owns one); `scenarioimport` per P-1a, S8 only, file in the 12-path closed list of sec. 6.5. Any other new directive fails C8 |
| `raceRuns` | `go test -race` command and result per touched package |
| `tagCompile` | for tag-only files: the `go vet`/`go test -run '^$'` compile proof per tag set |
| `gateDiff` | output of `git diff --stat <base> -- tools/harness-gate` (must be empty) |

---

## 5. Interfaces

### 5.1 C1 -> toolchain (command interface)
#### 5.1.1 Build
```
GOWORK=off go -C tools/harness-gate build -o <out>/hg.exe .
```
#### 5.1.2 The 18 acceptance runs (from each module directory)
```
for MOD in src/go src/sdk src/harness
  for TAGS in "-tags=" "-tags=replay,scenario,bench" "-tags=e2e"
    GOWORK=off go vet $TAGS ./...
    GOWORK=off HARNESS_GATE_VETTOOL=1 go vet $TAGS -vettool=<out>/hg.exe ./...
```
Exit codes are the contract: 0 = clean. Diagnostics go to stderr as
`<abs file>:<line>:<col>: <message>`.
#### 5.1.3 Advisory cross-OS census (not acceptance, P-2)
The same vettool runs with `GOOS=linux` and `GOOS=darwin` from the Windows
worktree (or the reverse from Linux) to surface findings in OS-constrained
files the host does not compile. A finding found only this way is in scope
(the WSL lane fails on it) and is routed by C4 like any other; but a stage is
not failed for not running it. If a package does not type-check for a foreign
`GOOS` from this host, the census records "not analysable here" rather than
guessing.

### 5.2 C3 -> C1 (diagnostic interface)
The analyzer messages are the only interface; they are quoted, never
re-worded, in stage reports:
- `time.Sleep in a test file: wait on virtual time (testing/synctest) or an explicit signal (QG-4)`
- `goroutine|listener|child process started in a test without registering its release with t.Cleanup (QG-5)`
- `scenario file imports <rel>: a scenario imports only internal/testkit/scenario and internal/testkit/launcher, the standard library and src/sdk/... (DH-D-UTIL-8)`
- `unchecked type assertion to <T>: use v, ok := x.(T) or a type switch, or write //lint:ignore typeassert <reason> (DH-ADR-TOOLCHAIN-8)`
- `unsafe imported: write //lint:ignore typeassert <reason> naming the API that needs it (DH-ADR-TOOLCHAIN-8)`
- `os/exec imported outside internal/world/subprocess: start programs through internal/world/subprocess (SP-12)`

### 5.3 C2 probe interface
Input: the three module roots. Output: one line, byte-identical in format to
`vetGate`'s `fmt.Fprintf(w, "exceptions: %s\n", totals)`. The probe lives in
the operator's temp directory, never in the repository.

### 5.4 C6 Scenario Kit Facade API (proposed; tech-spec pins exact signatures)
In package `internal/testkit/scenario`:

| Symbol | Shape | Delegates to | Used by |
|---|---|---|---|
| `Browser` | `type Browser = browser.Browser` (alias, so callers name the type without importing `testkit/browser`) | `internal/testkit/browser` | R1 files, later R3 files if their route allows |
| `OpenBrowser` | `func OpenBrowser(t testing.TB, profileDir string) *Browser` -- `browser.Require(t)`, `browser.New(ctx, dir)`, close registered with `t.Cleanup` | `browser.Require`, `browser.New` | R1 files |
| `Eval` | `func Eval[T any](b *Browser, expr string) (T, error)` | `browser.Eval[T]` | R1 files |
| `Until` | `func Until(t testing.TB, within time.Duration, fact func() bool)` -- fails `t` only if `fact` never holds before the bound | `procwait.Until` with a `context.WithTimeout` | `nosleep` fixes in scenario files (I-5) |
| `Poll` | `func Poll(ctx context.Context, fact func() bool) error` | `procwait.Poll` | idem, when a context is already in hand |

Contract: every value the facade opens is released through `t.Cleanup`, so a
caller gains no `cleanup` finding. Browser semantics are unchanged: a missing,
old or hanging Chromium still fails (never skips) per M3-C-15.

### 5.5 C7 Form Accessor API (proposed; tech-spec pins exact signature)
In package `internal/host/web`, beside `func (rq *Request) Form() any`:

```
// FormAs returns the request's decoded form as T, the pointer type the route
// declared. A route registered with another Form type is a programming error
// answered as the pipeline's internal-error Problem, never a panic.
func FormAs[T any](rq *Request) (T, *Problem)
```

Callers change from `f := rq.Form().(*createForm)` to
`f, bad := web.FormAs[*createForm](rq); if bad != nil { return bad }` -- the
`bad != nil` return already exists in each handler (e.g.
`internal/host/routes/sessions/routes.go:436-438` returns `bad` from admission).
If a handler's return type cannot carry a `*Problem`, tech-spec chooses the
equivalent existing error return for that handler.

### 5.6 C9 -> operator
Open questions in this document's Iteration Summary (both raised so far are
answered: `gofmt-final-newline` -> S1, `scenario-product-imports` -> P-1a);
Stage Reports in PR bodies. Nothing is written to evidence records.

---

## 6. Remediation design per rule (C5)

### 6.1 `nosleep` (QG-4) -- 120 findings, 56 files
Decision tree per `time.Sleep` site:

```
What is the sleep waiting for?
|
+-- an in-process timer/ticker/deadline the code under test arms
|     (backoff, debounce, idle timeout, reconnect scale, TTL)
|       -> run the test in a synctest bubble: internal/testkit/clock
|          clock.Run(t, func(t *testing.T){ ... }), then clock.Advance(d)
|          and/or clock.Settle() instead of the sleep. (Only when every
|          goroutine involved is started inside the bubble and no real
|          I/O -- sockets, pipes, processes, Chromium -- blocks it.)
|
+-- another goroutine / handler reaching a state the test can observe
|       -> explicit signal: a channel the code under test or a test double
|          closes/sends; sync.WaitGroup; a hook already exposed for tests.
|
+-- an external process, socket, file or browser reaching a state
|     (e2e, scenario, subprocess, listener tests)
|       -> bounded poll on the observable fact:
|          non-scenario file : procwait.Until(ctx, t, fact)
|          scenario file     : scenario.Until(t, within, fact)   (I-5)
|          or process exit   : Process.Wait / launcher.Host.Await(within)
|
+-- "make sure nothing happens for d" (negative assertion)
        -> synctest if the code is in-process (advance d, Settle, assert
           still nothing); otherwise a select on the event channel against
           a time.After(d)/timer -- the same bound, now an explicit wait on
           the signal that must NOT arrive. Assertion strength unchanged.
```

Rules: the bound of a poll is never shorter than the sleep it replaces plus
the test's existing deadline; a negative assertion keeps its window. A file
that is both `-race` and synctest-converted must not start goroutines outside
the bubble that the bubble waits on (synctest deadlock).

Heaviest groups at `8caba586`: `internal/delegate/jobs/local` (14),
`test/e2e/harness-DSH-M2` (12) and `-M3` (14), `internal/ui/shell` (12 incl.
scenario files), `internal/testkit/scenarios` (20), `internal/ui/composer` (5),
`internal/boot/builtin/storage_test.go` (4), `internal/testkit/web` (3),
`src/go/loader/provenance_test.go:66` (1).

### 6.2 `cleanup` (QG-5) -- 21 findings, 15 files
- **Goroutine.** Give the goroutine an explicit end (a `done` channel it
  closes on return, plus a context it watches) and register a `t.Cleanup`
  that cancels and then waits on `done` with a deadline, reporting
  `t.Error("goroutine not released")` on timeout (A-5). The analyzer accepts
  any `t.Cleanup`; the design requires the cleanup to observably *wait* for
  the goroutine, so the fix is real, not a token call.
- **Listener / server.** Assign the result to a named variable and register
  `t.Cleanup(ln.Close)` / `t.Cleanup(srv.Close)` on the same `t` that started
  it. Where the start is in a helper taking `t testing.TB`, the cleanup goes
  in that helper (nested test functions are judged on their own). Where the
  existing code already `defer`s the close, the `defer` is replaced, not
  duplicated (a double `Close` on `httptest.Server` is safe, on `net.Listener`
  returns an error some tests check).
- Files: `internal/delegate/jobs/local` (4), `internal/testkit/browser/browser_test.go`,
  `internal/tools/endpoint` (2), `internal/storage/attachments/image_test.go` (2),
  `internal/host/stream/routes_test.go`, `internal/ui/transcript` (2),
  `internal/util/search/differential_test.go`, five `internal/testkit/scenarios`
  files (7), one `test/e2e/harness-DSH-M3` live-tail file.

### 6.3 `onespawn` (SP-12) -- 1 finding
`internal/testkit/claudestandin/main.go:23` uses `exec.Command(srv.Command,
srv.Args...)` (line 123) to start the listing MCP server named in
`--mcp-config`. Replace with `subprocess.Start(ctx, subprocess.Spec{Argv,
Dir, Env, Stdin/Stdout pipes, Grace, Launch: sandbox.Trusted("claudestandin:
the listing MCP server the real client starts")})` and `Process.Wait` /
`Stop` in `srv.close()`. `Launch` is mandatory (DH-D-EXEC-4, the second
`onespawn` predicate). The stand-in's observable behaviour (stdout stream,
exit code, the listing child started and stopped) must be unchanged.

**Preservation proof (in scope, S2).** `internal/testkit/claudestandin` has
no test files today, so compilation proves nothing about behaviour, and its
e2e/scenario consumers run only in lanes (P-2, not acceptance). `run`
(`main.go:43`) has three observable phases, and the test must supply an
ephemeral peer for each: (1) with `--mcp-config` it starts the listing child,
calls `initialize` + `tools/list`, and closes it (`main.go:52-66`, `186-188`);
(2) it **always** POSTs `Run{Args, Stdin, Tools}` as JSON to the URL in
`CLAUDESTANDIN_URL` (`URLEnv`, `main.go:29`, POST at `main.go:73`), returning
1 if the POST fails; (3) it copies the response body line by line to stdout,
substituting `{{tools}}`, `{{mcp_servers}}`, `{{cwd}}`, `{{session_id}}`,
`{{version}}`, and returns 0 at EOF. S2 adds `main_test.go` in package `main`
(no tag, no `testkit/scenario` import, so not a scenario file), following
`claudestandin/standin/standin_test.go`, whose `TestMain` re-executes the
test binary as a stub:

- **`TestMain` roles** (env `CLAUDESTANDIN_TEST_ROLE`):
  `standin` -> `os.Exit(run(os.Args[1:]))`, so the code under test runs as a
  real process with real stdin/stdout/exit code; `mcp` -> a stub MCP server
  on stdin/stdout answering `initialize` and `tools/list` with the fixed tool
  set `["alpha","beta"]`, appending `started` and, on stdin EOF, `exited` to
  a record file named by env under `t.TempDir()`; unset -> `m.Run()`.
- **Response-stream server (`service:loopback-net`).** Each test starts
  `srv := httptest.NewServer(h)` on `127.0.0.1:0` and registers
  `t.Cleanup(srv.Close)`. `h` decodes the POSTed `Run`, stores it for
  assertion, and writes a fixed canned stream-JSON body (three lines: an
  `init` line carrying the `"{{tools}}"`, `"{{mcp_servers}}"`, `"{{cwd}}"`,
  `{{session_id}}`, `{{version}}` placeholders, one assistant line, one
  `result` line). The child gets `CLAUDESTANDIN_URL=srv.URL`.
- **`TestListingChildAndStream`.** Writes an `--mcp-config` in `t.TempDir()`
  naming `os.Args[0]` with role `mcp`; launches the test binary with role
  `standin`, args `--mcp-config <cfg> --session-id s-1 -p`, stdin `"hello"`,
  through `launcher.Run` (precedent `boot/release_instructions_test.go:36-43`).
  Asserts: exit code 0; the handler saw `Run{Args: <those args>, Stdin:
  "hello", Tools: ["mcp__dsh__alpha","mcp__dsh__beta"]}`; stdout equals the
  committed golden `testdata/stream.golden.jsonl` after normalising the one
  host-dependent value (`{{cwd}}` is the launch dir, replaced by `<CWD>`);
  the record file reads `started`, `exited` (proves `srv.close()` stops and
  reaps the child through `Process.Stop`/`Wait` after the swap).
- **`TestStartFailure`.** `--mcp-config` names a nonexistent command; asserts
  exit code 1, empty stdout, stderr prefix `claudestandin: listing server:`
  per `testdata/start_failure.golden.txt`, and that the handler was **not**
  called (phase 2 never reached).
- **`TestPostFailure`.** `CLAUDESTANDIN_URL` points at a loopback address
  whose listener was opened and closed in the test (nothing listens); asserts
  exit code 1 and stderr prefix `claudestandin:`.

Order inside the S2 PR: commit 1 adds the tests and records both goldens on
the pre-swap (`os/exec`) code; commit 2 swaps to `world/subprocess`; the
tests pass unchanged on both commits. That pair is the preservation proof
(A-7).

### 6.4 `typeassert` (DH-ADR-TOOLCHAIN-8) -- 32 assertions + 2 `unsafe`
| Site group | Count | Design |
|---|---:|---|
| `*Form` assertions: `host/routes/sessions/routes.go` (6), `host/routes/workspaces/routes.go` (6), `.../human.go` (1), `ui/composer/routes.go`, `ui/interaction/questionroutes.go`, `ui/keys/route.go`, `ui/theme/theme.go` (`*form`) | 17 | C7 `web.FormAs[T]` |
| `sync.Map` caches: `host/conversation/conversation.go:255` (`*ledger`), `ui/view.go:60,67` (`*template.Template`), `host/stream/stream.go:347` (`*hub`), `ui/transcript/service.go:92` (`*sync.Mutex`) | 5 | Replace the untyped `sync.Map` with a typed holder (a small generic `map[K]V` + mutex, or a package-local typed wrapper) so no assertion exists. Behaviour (lazy create, concurrency) preserved. |
| `container/list` LRU: `util/search/handlecache.go:52,66,101` (`*dirHandle`) | 3 | Store `*dirHandle` in a typed structure (generic list element or index-linked slice), removing `e.Value.(*dirHandle)`. Windows-only package path; vetted on the Windows host. |
| goldmark renderers: `ui/render/markdown.go:73,85,95,118,135,217` | 6 | Each renderer func has goldmark's `renderer.NodeRendererFunc` signature `(w, source, n ast.Node, entering) (ast.WalkStatus, error)`. Use `v, ok := n.(*ast.Heading)` with `if !ok { return ast.WalkStop, errUnexpectedNode(n) }`. Goldmark's `Renderer().Render` returns that error to the unexported `(*Renderer).html` (`render.go:129`: `if err := r.md.Renderer().Render(...); err != nil { return nil, false, err }`), and `(*Renderer).Markdown` (`render.go:78-94`) already maps any `html` error to escaped `<pre>` text before the sanitizer. The public `Markdown(req, src) ui.SafeHTML` signature and its "never fails, shows escaped text" contract are unchanged; the mismatch is unreachable because goldmark dispatches by the registered `ast.Kind*`. One shared error constructor. Proof, in `markdown_internal_test.go` (package `render`), at the three observation points the code actually has: (1) call a renderer func directly (e.g. `(*nodes).heading`) with a wrong node kind and assert it returns `ast.WalkStop` and an error wrapping `errUnexpectedNode`; (2) build a `*Renderer` whose goldmark instance registers that same func for a kind it will mis-dispatch (a test-only `renderer.NodeRenderer` mapping `ast.KindParagraph` to `(*nodes).heading`) and assert `(*Renderer).html(src)` returns `out == nil` and that error -- `html` propagates, it does not fall back; (3) call `(*Renderer).Markdown(req, src)` on that renderer and assert the result equals `ui.FromSanitizer(policy().SanitizeBytes([]byte("<pre>" + html.EscapeString(src) + "</pre>\n")))`, the escaped fallback implemented at `render.go:83-94`, with no truncation notice. |
| `host/dirbrowse/scan.go:176` (`candidate`) | 1 | Structural removal: `Push(x any)` is a `heap.Interface` method and cannot return an error, so no error route exists. The scan only uses `heap.Push(h, c)` (line 80) and `heap.Fix(h, 0)` (line 83), never `heap.Pop`; replace `container/heap` for `largest` with two typed methods on `*largest`, `push(c candidate)` (append + sift-up) and `fixTop()` (sift-down from 0), using the same `Less` (`before(h[j], h[i])`) and `Swap`. `Push(any)`/`Pop() any` are deleted, so no assertion remains and no candidate can be dropped. Contents and ordering are preserved because the kept window is the same max-heap invariant and `scan.go:100` already sorts `kept` with `slices.SortFunc` before use; proof: existing `scan_test.go` (package `dirbrowse_test`, external, exercises the scan end to end) under `-race`, plus the new in-package `scan_internal_test.go` (package `dirbrowse`, permitted by I-7 because only it can reach the unexported `largest`) pushing more than `keep` candidates in shuffled order through `push`/`fixTop` exactly as the scan loop does and asserting the kept set equals the sorted first-`keep` slice. |
| `unsafe`: `util/search/source_windows.go:13`, `test/e2e/harness-DSH-M3/s510_capture_windows_test.go:9` | 2 | Keep the import; add `//lint:ignore typeassert <reason naming the Windows API>` at the import, matching the 30+ existing precedents (e.g. `world/fs/local/ident_windows.go:10`). Tech-spec reads each file to name the exact API (no invented reason). Ledger `typeassert 53 -> 55`. These are the only `typeassert` directives the story adds; the only other new directives are S8's P-1a `scenarioimport` directives (sec. 6.5). |

### 6.5 `scenarioimport` (DH-D-UTIL-8) -- 79 findings, 18 files
Classification of the 18 files at `8caba586` (trigger / test package / imports):

| Route | File | Trigger | Flagged imports | Design |
|---|---|---|---|---|
| R2 | `internal/ui/assets/release_test.go` | tag (`!testhook && !scenario && !e2e` names `scenario`) | `internal/ui/assets` (self) | Convert to in-package test (`package assets`); the self-import disappears, build lines and assertions unchanged. |
| R2 | `internal/ui/assets/testhook_test.go` | tag | `internal/ui/assets` (self) | Same. |
| R1 | `internal/ui/nav/nav_scenario_test.go` | tag | `testkit/browser` | C6 `scenario.OpenBrowser/Eval`. |
| R1 | `internal/testkit/scenarios/ui_kit_scenario_test.go` | dir | `testkit/browser` | C6. |
| R1 | `internal/testkit/scenarios/s19_walks_scenario_test.go` | dir | `testkit/browser` | C6. |
| R1* | `internal/testkit/scenarios/human_grant_rig_test.go` | dir | `testkit/browser`, `testkit/scenariodriver` | C6 for browser. `scenariodriver` imports product packages (`agent`, `boot/profile`, `human`, `human/approval`, `session/event`, `ui`, `ui/msg`); re-exporting it from `scenario` would make the facade import product code (violates C6 boundary rule). If the surface `human_grant_rig` uses is kit-only (types/functions of `scenariodriver` itself, not product types), it moves into `scenario`. It is **not** one of the 12 P-1a paths: if the surface is not kit-only, S9 raises a new operator question; it never gets a directive. Tech-spec decides from the call sites. |
| R3 | `internal/testkit/scenarios/render_hostile_check_test.go` | dir | `ui`, `ui/render` | P-1a directive per flagged import |
| R3 | `internal/testkit/scenarios/render_hostile_scenario_test.go` | dir | `ui`, `ui/render` | P-1a directive per flagged import |
| R3 | `internal/testkit/scenarios/uiconv_approval_scenario_test.go` | dir | `human/approval`, `ui`, `ui/msg` | P-1a directive per flagged import |
| R3 | `internal/testkit/scenarios/uiconv_check_test.go` | dir | `ui`, `ui/msg` | P-1a directive per flagged import |
| R3 | `internal/testkit/scenarios/uiconv_toolcards_scenario_test.go` | dir | `ui`, `ui/msg`, `ui/toolcard` | P-1a directive per flagged import |
| R3 | `internal/testkit/web/lane_test.go` (in-package `web`) | tag | `agent`, `llm/vocab`, `session`, `session/store/sqlite`, `storage/home` + kit `browser`, `dshbin`, `temphome` | P-1a directive per flagged import (kit imports via C6 only where cycle-free, sec. 6.5) |
| R3 | `internal/ui/composer/composer_scenario_test.go` | tag | 14 (host/access, host/assets, host/listen, host/web, session, session/query, session/store/sqlite, testkit, testkit/browser, ui, ui/composer, ui/keys, ui/prefs, ui/shell) | P-1a directive per flagged import |
| R3 | `internal/ui/dock/layout_scenario_test.go` | tag | 6 (testkit/browser, ui, ui/assets, ui/dock, ui/kit, ui/menu) | P-1a directive per flagged import |
| R3 | `internal/ui/gallery/gallery_scenario_test.go` | tag | 3 (testkit/browser, ui/assets, ui/gallery) | P-1a directive per flagged import |
| R3 | `internal/ui/menu/widgets_scenario_test.go` | tag | 6 (testkit/browser, ui, ui/assets, ui/frame, ui/kit, ui/menu) | P-1a directive per flagged import |
| R3 | `internal/ui/shell/island_scenario_test.go` | tag | 9 | P-1a directive per flagged import |
| R3 | `internal/ui/shell/stream_scenario_test.go` | tag | 14 | P-1a directive per flagged import |

Why R3 has no sanctioned route (the story's own test for raising a question):
- **Facade route does not fit.** The six `internal/ui/*` files are in-process
  component tests that assemble the product's host pipeline and drive the
  component under test in Chromium. Their product surface is 13 to 62
  distinct exported symbols per file (e.g. `composer_scenario_test.go` uses 62
  across 14 packages). A facade would have to re-export the package under
  test itself, which defeats DH-D-UTIL-8 (a scenario drives the built binary,
  never the internals) while satisfying the analyzer -- fixing the check in
  substance, which P-1 forbids.
- **"Ordinary test" route does not fit.** Removing the `scenario` tag puts them
  in the default `test` gate, where `browser.Require` fails because Chromium
  is a provided service the gate host lacks (`testkit/browser` package doc:
  "Chromium is a provided service, never a gate dependency"; M3-C-15 forbids
  skipping). Moving them under another tag is build-tag hiding (P-1, I-6).
- **Directive route was closed by unamended P-1.** The analyzer's doc comment
  describes a reasoned `//lint:ignore scenarioimport` for scenarios written
  before the helper (41 such directives exist), but the *message* does not
  offer it, and Done-when capped the exception total. Hence the operator
  question `scenario-product-imports`.

**Operator answer (P-1a): reasoned `//lint:ignore scenarioimport` on these 12
files only.** S8 applies it as follows:
- **Closed list.** Exactly the 12 R3 paths in the table above. `human_grant_rig_test.go`
  (R1*) is **not** on the list: it must take R1 (its kit-only `scenariodriver`
  surface moves into `scenario`); if tech-spec finds it needs product types,
  that is a new operator question routed through S9, never a 13th directive.
- **Kit imports first.** In each R3 file, a flagged `internal/testkit/*` import
  that the C6 facade covers without an import cycle is switched to the facade,
  removing the finding instead of suppressing it. At `8caba586` the five
  `internal/testkit/scenarios` R3 files flag product packages only, and the
  kit imports sit in the in-package `internal/ui/*` files and
  `internal/testkit/web/lane_test.go` (`browser`, `dshbin`, `temphome`,
  `testkit`), where the facade would create a cycle or does not wrap the
  package (C6 cycle and boundary rules); tech-spec confirms per import, and
  every kit import the facade cannot take is directed too.
- **One directive per remaining flagged import spec**, placed on its own line
  directly above the spec inside the import block (the comment-map rule of
  `directive.go:23-25`; `//lint:file-ignore` is rejected, `directive.go:30-31`).
  Form: `//lint:ignore scenarioimport <pkg>: <why>`, where `<why>` is true for
  that file, e.g. `ui/composer: in-process browser component test drives the
  composer handler it tests (operator-approved, DSH-VET-BASE R3)`. Reason text
  is pinned per file by tech-spec.
- **Ledger.** `scenarioimport 41 -> 41 + d`, where `d` = directives added =
  R3 `scenarioimport` findings open at S8 start minus those removed by the
  facade; `d <= 72` at `8caba586` (`scenarioimport <= 113`, total `<= 175`).
  S8's Stage Report states `d` and lists each directive's file:line.
- **No other change in these files in S8**: S7 has already removed their
  `nosleep`/`cleanup` findings, so S8 is import lines and directive comments
  only.

---

## 7. Stage decomposition (slices)

Each stage is one PR, <= ~20 files, disjoint from every other open stage
(I-2). Predicates are path globs relative to the module root. "Files" is
the count matched at `8caba586`; new findings matched by the predicate
join the stage (I-8).

| Stage | Rule family | Predicate (slice) | Files @8caba586 | Findings | Depends on |
|---|---|---|---:|---:|---|
| S1 | typeassert (host) + C7 + gofmt newline (operator answer) | `src/harness/internal/host/**` non-test, `internal/host/web/pipeline.go` (+ its test), `internal/delegate/steer/steer.go`, `internal/util/egress/sysproxy_other.go` | 6 (+1 helper, +2 gofmt-only; proof tests `host/web/formas_test.go`, `host/dirbrowse/scan_internal_test.go`) | 16 | -- |
| S2 | typeassert (ui, util), unsafe, onespawn | `internal/ui/**` non-test, `internal/util/search/*.go` non-test, `internal/testkit/claudestandin/**`, `test/e2e/**/s510_capture_windows_test.go` | 11 (proof tests `ui/render/markdown_internal_test.go`; `claudestandin/main_test.go` + 2 goldens) | 19 | S1 (uses `web.FormAs`) |
| S3 | nosleep + cleanup, back-end packages | `src/go/**/_test.go`, `internal/{boot,delegate,tools,session,storage,world,util}/**/_test.go` | 14 | 37 | -- |
| S4 | nosleep + cleanup, host/ui non-scenario tests | `internal/{host,ui}/**/_test.go` and `internal/testkit/browser/*_test.go`, excluding scenario files | 12 | 20 | -- |
| S5 | nosleep + cleanup, e2e | `test/e2e/**/_test.go` except `s510_capture_windows_test.go` | 20 | 37 | -- |
| S6 | C6 facade + R1/R2 + their nosleep/cleanup | `internal/testkit/scenario/**` (facade), scenario files in `internal/testkit/scenarios/**` that are not R3, `internal/ui/assets/*_test.go`, `internal/ui/nav/nav_scenario_test.go` | 11 (+2 facade) | 34 | -- |
| S7 | nosleep + cleanup in R3 files | the 7 R3 files with such findings | 7 | 20 | S6 (`scenario.Until`) |
| S8 | scenarioimport R3 (P-1a directives) | the 12 R3 files | 12 (5 new + 7 already in S7; per I-2 S7 owns their `nosleep`/`cleanup` findings, S8 their `scenarioimport` findings, and S8 opens only after S7 merges) | 72 | S6, S7 (operator answer received: P-1a) |
| S9 | sweep (conditional) | anything C4 could not route (including `human_grant_rig_test.go` imports if not kit-only: new operator question, no directive), plus any finding the advisory cross-OS census found | 0 expected | -- | last of S1..S8 |

File assignment at `8caba586` (paths under `src/harness/` unless prefixed):

- **S1:** `internal/host/conversation/conversation.go`, `internal/host/dirbrowse/scan.go`,
  `internal/host/routes/sessions/routes.go`, `internal/host/routes/workspaces/human.go`,
  `internal/host/routes/workspaces/routes.go`, `internal/host/stream/stream.go`;
  helper `internal/host/web/pipeline.go` (+ test); gofmt-only final newline in
  `internal/delegate/steer/steer.go` and `internal/util/egress/sysproxy_other.go`
  (not vet findings; not in the 86).
- **S2:** `internal/ui/composer/routes.go`, `internal/ui/interaction/questionroutes.go`,
  `internal/ui/keys/route.go`, `internal/ui/render/markdown.go`, `internal/ui/theme/theme.go`,
  `internal/ui/transcript/service.go`, `internal/ui/view.go`,
  `internal/util/search/handlecache.go`, `internal/util/search/source_windows.go`,
  `test/e2e/harness-DSH-M3/s510_capture_windows_test.go`, `internal/testkit/claudestandin/main.go`.
- **S3:** `src/go/loader/provenance_test.go`; `internal/boot/builtin/storage_test.go`,
  `internal/boot/release_instructions_test.go`, `internal/boot/release_standing_test.go`;
  `internal/delegate/jobs/local/{journal,local,notice}_test.go`,
  `internal/delegate/jobs/tools/tools_test.go`; `internal/tools/endpoint/endpoint_test.go`;
  `internal/session/logonly_test.go`; `internal/storage/attachments/image_test.go`;
  `internal/world/shellexec/tools/tools_test.go`;
  `internal/util/search/{readahead,differential}_test.go`.
- **S4:** `internal/host/stream/{conn,peer,routes}_test.go`;
  `internal/testkit/browser/browser_test.go`;
  `internal/ui/interaction/{interaction,question_host}_test.go`; `internal/ui/nav/nav_test.go`;
  `internal/ui/prefs/stream_test.go`; `internal/ui/shell/{contribution,source}_test.go`;
  `internal/ui/transcript/{live,nodes}_test.go`.
- **S5:** `test/e2e/harness-DSH-M2/` (6 files), `test/e2e/harness-DSH-M2-GAPS/` (4),
  `test/e2e/harness-DSH-M3/` (7, all `e2e`-tagged, incl. the live-tail `cleanup` finding),
  `test/e2e/harness-DSH-M4/` (3). At exactly 20 files; if new findings push it past ~20,
  split M2+M2-GAPS (S5a) from M3+M4 (S5b).
- **S6:** facade files in `internal/testkit/scenario/`; `internal/testkit/scenarios/`
  `{host_browser_test, human_grant_rig_test, s19_walks_scenario_test,
  storage_workspace_scenario_test, ui_kit_scenario_test, uicore_scenario_test,
  api_admission_scenario_test, host_signin_scenario_test}.go`;
  `internal/ui/assets/{release,testhook}_test.go`; `internal/ui/nav/nav_scenario_test.go`.
  `human_grant_rig_test.go` stays wholly in S6 (R1, sec. 6.5): it is not one of the
  12 P-1a paths, so its import findings never move to S8. If tech-spec finds its
  `scenariodriver` surface is not kit-only, S6 merges without that file's import
  fix and S9 raises a new operator question for it (no directive, no guess);
  its `nosleep` findings stay in S6 either way.
- **S7:** `internal/testkit/scenarios/render_hostile_scenario_test.go` (cleanup),
  `internal/testkit/web/lane_test.go`, `internal/ui/composer/composer_scenario_test.go`,
  `internal/ui/gallery/gallery_scenario_test.go`, `internal/ui/menu/widgets_scenario_test.go`,
  `internal/ui/shell/{island,stream}_scenario_test.go`.
- **S8:** the 12 R3 files of sec. 6.5.

Finding check: 16 + 19 + 37 + 20 + 37 + 34 + 20 + 72 = **255**. File check: 6 + 11 + 14 + 12 + 20 + 11 + 7 + 5 (R3 files not in S7) = **86**.

Ordering: S1, S3, S4, S5, S6 are mutually independent and can be open
concurrently (disjoint files). S2 follows S1. S7 follows S6. S8 follows S6,
S7. S1 merging first is preferred (gofmt), not required. Because DSH-M4 keeps changing main, each stage
rebases and re-runs SF-1 immediately before merge, not only at start.

---

## 8. Sequence flows

### SF-1 Stage start: census on current main
```
Implementer          git            C1 Census          C4 Router        C2 Ledger
    |  fetch main      |                 |                  |                |
    |----------------->|                 |                  |                |
    |  branch from     |                 |                  |                |
    |  origin/main     |                 |                  |                |
    |----------------->|                 |                  |                |
    |  build hg.exe; run 18 runs         |                  |                |
    |----------------------------------->|                  |                |
    |                  |   Finding[] (dedup by key)         |                |
    |                  |                 |----------------->|                |
    |                  |                 |  slice findings  |                |
    |<------------------------------------------------------|                |
    |  run probe -> "exceptions: N (...)" (before)                           |
    |----------------------------------------------------------------------->|
    |<-----------------------------------------------------------------------|
    |  record censusBefore + exceptionsBefore in Stage Report                |
```

### SF-2 Fix loop for one finding
```
finding -> C5 decision tree (sec. 6.x)
   |
   +-- nosleep   : synctest bubble | signal | bounded poll (scenario.Until in scenario files)
   +-- cleanup   : end-able goroutine + t.Cleanup waiting on it | t.Cleanup(x.Close)
   +-- typeassert: FormAs | typed container | comma-ok -> existing error path | unsafe directive
   +-- onespawn  : subprocess.Start with Launch
   +-- scenarioimport: R1 facade | R2 in-package
   |
   v
re-run only the affected module x tag set vettool run -> finding gone, no new finding in file
   |
   v
go test -race (touched package, default tags) and tag compile proof if the file is tagged
```

### SF-3 scenarioimport classification
```
file flagged
  |
  +-- every flagged import is the file's own package?  -- yes --> R2: in-package test
  |
  +-- every flagged import is internal/testkit/* (kit)?
  |       |-- yes, and the kit package imports no product code --> R1: C6 facade
  |       |-- yes, but kit package imports product code (scenariodriver) --> R1* check surface
  |
  +-- any product import --> R3 (closed list of 12): S8 applies P-1a directives
```

### SF-4 Stage acceptance (C8)
```
1. git rebase origin/main; repeat SF-1 census (new findings in slice? fix them, loop)
2. 18 runs: standard go vet exit 0 for all 9; vettool runs report 0 findings
   whose file matches this stage's predicate (exit 0 for the whole run once the
   last stage lands; earlier stages compare slice-scoped zero)
3. go test -race -count=1 <every touched package>   (CGO_ENABLED=1, default tags)
4. for each touched file behind a tag (scenario, e2e, replay, bench):
     go vet -tags=<that tag set> <pkg>  (already in step 2)  and
     go test -race -tags=<tag> -run '^$' <pkg>          (compile + link proof)
5. probe -> exceptions after; check delta == +k unsafe directives (I-3), or in
   S8 only, + d scenarioimport directives all on the 12 P-1a files
   (from S1's merge on, also gofmt -l prints nothing and the full gate's own
   exceptions: line equals the probe's)
6. git diff --quiet <base> -- tools/harness-gate   (I-1)
7. Stage Report into PR body; merge
```

### SF-5 R3 resolution (S8), operator answer P-1a
```
S7 merged --> S8 implementer, per R3 file (closed list of 12):
                facade-able kit import? --> switch to C6 facade (finding gone)
                else --> //lint:ignore scenarioimport <pkg>: <true reason> above the spec
            --> probe: scenarioimport == 41 + d, every new directive in the 12 files
            --> SF-4 with the 18 runs now fully exit 0 on the tree
```

### SF-6 Story done
```
final merged commit on main
  -> 18 runs all exit 0 (src/go, src/sdk, src/harness)
  -> -race passed for every package any stage touched (union of Stage Reports)
  -> gofmt clean (S1), so the full gate reaches gate 2 and prints exceptions:
  -> exceptions == 101 + 2 unsafe directives (+ any new unsafe import found
     at a stage start) + d P-1a scenarioimport directives (d <= 72), i.e.
     typeassert 55, scenarioimport 41 + d, every other bucket unchanged
  -> operator retries harness:DSH-M4 stage 2.5 (outside this story)
```

---

## 9. Test & Environment Contract

The gate host has no Docker and no pre-provisioned services. Every acceptance
area below is provable there. Downstream docs (`implementation-plan.md`,
`e2e-scenarios.md`) must use these strategies and must not promote a lane,
guarded, S17 or S18 run to acceptance (P-2).

The contract separates two kinds of proof. `in-process` is reserved for
proofs with **zero external I/O** (no files, sockets, child processes or
built binaries). Every proof that touches such a resource is classed
`service:<name>` and names an **ephemeral, test-provisioned** resource that
the gate host creates and destroys inside the test run itself. None needs
Docker, a DSN, network beyond loopback, credentials, or a lane.

### 9.1 Ephemeral local resources (provisioning register)

| Resource name | What it is | How the gate host provides it | Released by |
|---|---|---|---|
| `service:go-toolchain` | `go` `1.27.4` plus the `hg.exe` vettool built from the tree | `GOWORK=off go -C tools/harness-gate build -o <tmp>/hg.exe .`; warm module cache, no network | process exit |
| `service:cgo-race` | C compiler for `-race` | same `cCompilerPreflight` the `test` gate uses; missing compiler fails, never skips | n/a |
| `service:tempdir` | per-test scratch files (profiles, configs, journals, goldens read) | `t.TempDir()` | testing package removes it |
| `service:loopback-net` | TCP listeners / HTTP servers on `127.0.0.1:0` | `net.Listen("tcp","127.0.0.1:0")`, `httptest.NewServer` | `t.Cleanup(ln.Close)` / `t.Cleanup(srv.Close)` |
| `service:stub-browser` | `internal/testkit/browser/testdata/stubbrowser`, a Go stub of Chromium's CLI | built per run by `dshbin.Program(t, "./internal/testkit/browser/testdata/stubbrowser")` (`browser_test.go:172`) and launched through `world/subprocess`; driven by `DSH_STUBBROWSER_*` env | process exit, awaited in `t.Cleanup` |
| `service:self-reexec` | the test binary re-executed as a stub child (stub MCP server for claudestandin) | `os.Args[0]` + env switch in `TestMain`, precedent `claudestandin/standin/standin_test.go` | stdin close -> child exit, awaited |
| `service:dsh-build` | the `dsh` binary (and other main packages) **built from this checkout** by a test: `dshbin.Path(t, tags...)` / `dshbin.Program(t, pkg, tags...)` (`internal/testkit/dshbin/dshbin.go:108,117`), run via `launcher.Run` (e.g. `boot/release_instructions_test.go:36-43`, `headlessRun`) | `launcher.Build` with the local toolchain into `os.MkdirTemp("", "dshbin-")/build-*`, once per test binary and tag set; `dshbin.Verify` checks GOOS/GOARCH, cgo, `-race` and tags in the embedded build info. Precondition: the package `TestMain` runs through `dshbin.Main` (a package without it fails, never skips). No prebuilt or released `dsh`, no network | `dshbin.Main` removes the build directory after `m.Run`; each launched process is awaited by `launcher` |
| `service:sqlite-embedded` | the session store opened by tests, e.g. `sqlite.Open(t.Context(), filepath.Join(l.Root(), "sessions.db"))` at `boot/builtin/storage_test.go:189` (package `internal/session/store/sqlite`) | `modernc.org/sqlite v1.62.0` from `src/harness/go.mod`: pure-Go SQLite compiled into the test binary (DH-ADR-SQLITE-1), no cgo, no server, no DSN, no loadable extension; the schema uses no non-bundled extension, so embedded is honest | database file lives under `t.TempDir()`/the test home root (removed by `testing`); handle closed by `t.Cleanup(func() { st.Close(...) })` as at `storage_test.go:192` |

Not in this register, because no acceptance proof needs them: real
Chromium, a real model, a signed-in client, and a released/prebuilt `dsh`.
They are needed only to run the bodies of tag-only files (scenario, e2e),
which are lanes and out of scope (P-2). A `dsh` built from the checkout by a
default-tag test is `service:dsh-build` above and **is** an A-2 dependency.

### 9.1.1 A-2 dependency map (touched packages -> resources)

Derived by scanning the `_test.go` files of each stage's touched package
groups at `8caba586` for `dshbin.Path/Program`, `store/sqlite` /
`sqlite.Open`, `net.Listen` / `httptest.`, `launcher.` / `subprocess.` /
`exec.Command`, and `TempDir(`. Every stage also needs `service:go-toolchain`
and `service:cgo-race`. Each stage re-derives this map for the packages it
actually touches and lists it in its Stage Report (I-8).

| Stage | Touched package groups (default-tag `-race` run) | Ephemeral resources their tests use |
|---|---|---|
| S1 | `internal/host/**`, `internal/delegate/steer`, `internal/util/egress` | `dsh-build`, `sqlite-embedded`, `loopback-net`, `tempdir`, child processes via `launcher` |
| S2 | `internal/ui/**` (non-test edits), `internal/util/search`, `internal/testkit/claudestandin` | `ui/render`: none (`in-process`); `util/search`: `tempdir`, child process; `ui/*`: `sqlite-embedded`, `loopback-net`, `tempdir`; `claudestandin`: `self-reexec`, `loopback-net`, `tempdir` |
| S3 | `src/go/loader`, `internal/{boot,delegate,tools,session,storage,world,util}/...` | `dsh-build` (boot, world), `sqlite-embedded` (boot, tools, storage, session, world), `loopback-net` (boot, world, tools/endpoint), `tempdir`, child processes; `delegate/jobs/local`: none beyond `in-process` fakes |
| S4 | `internal/{host,ui}/**` non-scenario tests, `internal/testkit/browser` | `sqlite-embedded`, `loopback-net`, `tempdir`; `testkit/browser`: `dsh-build` (stub program), `stub-browser`, `loopback-net` |
| S5 | `test/e2e/**` | default tags: compile only (`-run '^$'`) for `e2e`-tagged files; untagged helpers: `dsh-build`, `sqlite-embedded`, `loopback-net`, `tempdir`, child processes |
| S6 | `internal/testkit/scenario`, `internal/testkit/scenarios`, `internal/ui/assets`, `internal/ui/nav` | `tempdir`, `loopback-net`, child processes; scenario-tagged bodies compile-only (A-3) |
| S7, S8 | the 12 R3 files' packages (`internal/testkit/scenarios`, `internal/testkit/web`, `internal/ui/{composer,dock,gallery,menu,shell}`) | default-tag tests of those packages: `dsh-build` (`testkit/web`), `sqlite-embedded`, `loopback-net`, `tempdir`; the R3 files themselves are tag-only and compile-only (A-3) |

### 9.2 Acceptance areas

| # | Acceptance area | Proof strategy | Dependency | How the gate host provides it / observable check |
|---|---|---|---|---|
| A-1 | 18 vet runs exit 0 for the stage slice (final stage: whole tree) | `service:go-toolchain` | toolchain, `hg.exe` built from the tree | SF-4 runs the 18 commands; each exit code is recorded in the stage report |
| A-2 | `-race` tests of every touched package pass | per package, as pinned in sec. 9.1.1: `in-process` only where the map shows no resource (e.g. `ui/render`), otherwise `service:dsh-build`, `service:sqlite-embedded`, `service:loopback-net`, `service:tempdir`, `service:stub-browser`, `service:self-reexec` as listed | `service:go-toolchain` + `service:cgo-race` + the stage's row of 9.1.1 | `go test -race -count=1 <touched pkgs>` on the gate host; each resource is provisioned and released inside the test binary as in 9.1 |
| A-3 | Tag-only files (scenario, e2e, replay, bench) still compile and link | `service:go-toolchain` | toolchain only | `go vet -tags=...` (A-1) plus `go test -race -tags=<tag> -run '^$' <pkg>`; bodies are lanes, out of scope (P-2) |
| A-4a | `nosleep` conversions in pure-logic tests keep meaning (same assertions, same windows) | `in-process` | `testing/synctest` via `internal/testkit/clock` (`Run`, `Advance`, `Settle`) | Virtual time only; no file, socket or process inside the bubble (risk table) |
| A-4b | `nosleep` conversions in tests that wait on files, sockets or processes (e.g. `delegate/jobs/local`, `boot/builtin/storage_test.go`, `testkit/browser`, `ui/transcript`, `util/search`) keep meaning | `service:tempdir`, `service:loopback-net`, `service:stub-browser`, `service:sqlite-embedded` (`boot/builtin/storage_test.go`), `service:dsh-build` (`boot`) as the test already uses them (sec. 9.1.1) | `internal/testkit/procwait` (`Poll`/`Until` with a deadline), channels, process exit | The sleep is replaced by waiting on the observable fact the sleep stood in for, bounded by the same deadline; assertions unchanged (I-6) |
| A-5 | `cleanup` conversions actually release the goroutine / listener | `service:loopback-net` (listeners), `in-process` (goroutines with no I/O) | none beyond 9.1 | **Observable release, not the race detector:** (1) goroutine: it closes a `done` channel on return; `t.Cleanup` cancels its context and then waits on `done` with a deadline (`select { case <-done: case <-time.After(d): t.Error("goroutine not released") }`), so a leak fails the test; (2) listener: the cleanup references the listener (`t.Cleanup(func() { ln.Close(); ... })`, which the analyzer accepts), closes it, and then waits with a deadline for the serving goroutine's `Accept` to return an error satisfying `errors.Is(err, net.ErrClosed)`, so a listener that was never closed fails the test; `httptest.Server` uses `t.Cleanup(func() { srv.Close(); ... })`: `Close` blocks until outstanding requests finish, and the same cleanup then asserts a `net.Dial` to `srv.Listener.Addr()` fails (precedent: `browser_test.go:191-198` asserts a dial where nothing listens fails). `-race -count=1` (A-2) runs alongside and only proves absence of data races. |
| A-6 | `typeassert` conversions preserve behaviour; C7 `FormAs`, markdown wrong-node path, dirbrowse typed heap covered | `in-process` | none | New unit tests (I-7 list): `host/web/formas_test.go` (both `FormAs` branches); `ui/render/markdown_internal_test.go` asserting at three points -- renderer func returns the error, `(*Renderer).html` returns `nil` + that error (propagation, no fallback there), `(*Renderer).Markdown` returns the escaped `<pre>` fallback of `render.go:83-94`; `host/dirbrowse/scan_internal_test.go` (typed heap order). Existing route tests cover the happy path |
| A-7 | `claudestandin` on `world/subprocess` behaves as before | `golden` + `service:self-reexec` + `service:loopback-net` + `service:tempdir` | `testdata/stream.golden.jsonl` and `testdata/start_failure.golden.txt` recorded on the pre-swap code; an `httptest.NewServer` on `127.0.0.1:0` (`t.Cleanup(srv.Close)`) as `CLAUDESTANDIN_URL`, answering the always-made POST (`main.go:73`) with the canned stream | New `main_test.go` (sec. 6.3): POSTed `Run` as expected, stdout equals the golden, exit codes equal, stub MCP child recorded started and exited, POST-failure exit 1; passes on both commits of the S2 PR (before and after the swap) |
| A-8 | Exception total grows only by the `unsafe` directives and, in S8 only, the P-1a `scenarioimport` directives on the 12 listed files | `golden` | the baseline line `exceptions: 101 (SA1019 1, SA2001 1, U1000 1, cleanup 2, errdiscard 1, onespawn 1, scenarioimport 41, typeassert 53)` recorded in this document | C2 probe (or the gate's own line once gate 1 passes) compared against the golden plus the stage's declared `+k` (`typeassert`) and, in S8, `+d` (`scenarioimport`, every directive in a listed file) |
| A-9 | Analyzers, gate, tag sets, rule text unchanged | `golden` | the stage base commit's `tools/harness-gate/` tree | `git diff --quiet <base> -- tools/harness-gate` |
| A-10 | Advisory cross-OS census | `service:go-toolchain` (advisory only) | toolchain with `GOOS=linux/darwin` | Not acceptance; failures route to S9 |

No acceptance area is `lab` and none needs a non-ephemeral service.
`service:chromium` and a released/prebuilt `dsh` are named only to state that the
bodies of tag-only files are exercised outside this story.

---

## 10. Risks and mitigations

| Risk | Effect | Mitigation |
|---|---|---|
| DSH-M4 and other stories keep merging to main | New findings appear in a slice mid-stage; merge conflicts | I-8 + SF-4 step 1 (re-census at rebase); stages small; slices keyed by predicate, not list |
| synctest bubble wraps code that does real I/O | Deadlock / "blocked outside bubble" panic | Decision tree sends I/O-bound waits to signal/poll; reviewers check every `clock.Run` body for sockets, pipes, processes |
| C6 facade creates an import cycle for an in-package scenario test | Tag-set compile fails | C6 cycle rule; A-1 `-tags=replay,scenario,bench` compile catches it at the stage |
| C7 accessor's mismatch branch lowers coverage in six packages | `coverage` gate (85%/package) regresses (not acceptance, but must not worsen) | One branch, in `host/web`, covered by its own test; callers' `bad != nil` path already exists |
| Gate 1 (gofmt) fails on main | Lanes stop at gate 1, not 2, even after this story | Operator answer: fixed in S1 (final newline in `steer.go`, `sysproxy_other.go`); SF-4 step 5 re-checks `gofmt -l` at every later stage |
| Host-OS scoping hides `_linux.go` / `_darwin.go` findings | WSL lane still fails gate 2 | Advisory cross-OS census (5.1.3) and S9 |
| P-1a directives spread beyond the 12 files, or carry boilerplate reasons | Exception ledger grows dishonestly | Closed list in sec. 6.5; C8 checks every new `scenarioimport` directive's file against the list; tech-spec pins per-file reason text |

---

## 11. Cross-document notes

- `tech-spec.md` must pin: `web.FormAs` exact signature and the handler return
  shapes; the typed-holder shape for each `sync.Map`/`container/list` site;
  the reason text for both `unsafe` directives (read from the files, naming
  the Windows API); the exact C6 facade signatures; the `human_grant_rig`
  R1 surface; the per-file reason text of every P-1a `scenarioimport`
  directive in the 12 R3 files.
- `implementation-plan.md` must follow the S1..S9 slices and dependencies of
  sec. 7 and the per-stage SF-4 checklist; it must not include lane or
  evidence-record steps.
- `e2e-scenarios.md` must express acceptance as the A-1..A-9 strategies of
  sec. 9 (`in-process`, `golden`, and the ephemeral `service:*` resources of
  sec. 9.1 only; no Docker, DSN or lane).
