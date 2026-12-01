# harness:DSH-VET-BASE -- Tech Spec

Story: **dsh base vet repair -- clear main's vet findings so lanes pass gate 2**.
Kind: repair. No new product behaviour. Story points: 8.

This document owns the **problem statement, scope, non-goals, hard
constraints, risks**, and the **site-level technical decisions** that
`architecture.md` (merged in #405) delegates to it in its sec. 11 ("tech-spec
must pin ..."). It does not restate the component model (C1..C9), the data
model, the sequence flows or the Test & Environment Contract; those are
referenced by name from `architecture.md`. Stage checklists live in
`implementation-plan.md`; acceptance scenarios live in `e2e-scenarios.md`.

---

## 0. Binding frame

| Id | Source | Rule (verbatim intent) | How this spec applies it |
|---|---|---|---|
| PIN-1 | Operator decision pin 1 | Fix the code, never the check. No change to the harness-gate analyzers, the gate, its tag sets, rule text; no baseline/exemption file. `//lint:ignore` only where the analyzer message offers it and the reason is true (an `unsafe` import naming the Windows API it needs; a type assertion that cannot fail by construction). Tests keep their meaning: `time.Sleep` -> `testing/synctest` or an explicit signal; never delete a test, weaken an assertion, add `t.Skip`, or hide a file behind a build tag. | HC-1..HC-6 (sec. 5). |
| PIN-2 | Operator decision pin 2 | Acceptance per stage = the 18 vet runs exiting 0 for that stage's slice on current main + `-race` tests of the touched packages, in the worktree. Lanes, guarded, S17, S18 are not acceptance. No stage edits any `docs/stories/harness-DSH-*/evidence` record, `closure.md`, built-through or `impl.md` ticks. | HC-7, HC-8 (sec. 5); sec. 8. |
| P-1a | Operator answer to `scenario-product-imports`, as recorded in merged `architecture.md` sec. 0 | "Allow a reasoned `//lint:ignore scenarioimport` on these 12 files only (amend pin 1 and Done-when)." | HC-2b. **Conflict flagged:** PIN-1 as restated in this iteration's brief carries no amendment, and the `scenarioimport` message does not offer a directive (only its doc comment does, `tools/harness-gate/analyzers/scenarioimport.go:34-37`). This spec treats P-1a as the operator's own amendment of PIN-1 (operator authority, not sibling-doc authority) and asks for re-confirmation in open question `p1a-still-binding`. Until answered, S8 (the only stage that uses P-1a) does not start; S1..S7 are unaffected. |

Done-when (story description), as amended by P-1a: on the story's final merged
commit all 18 vet runs exit 0 for `src/go`, `src/sdk`, `src/harness`; the
`-race` tests of every touched package pass; the exception total has not grown
except by the reasoned `unsafe` directives (and, under P-1a, the reasoned
`scenarioimport` directives on the 12 listed files). The operator then retries
harness:DSH-M4 stage 2.5.

---

## 1. Problem statement

### 1.1 Why this story exists

- harness:DSH-M4 stage 2.5 (provider held-open closure and storage guarded
  batch) is **parked** by the operator answer "Pause until a base fix for the
  vet findings merges". Its Windows and WSL lanes on `e434d808` passed gofmt
  and then failed gate 2 (vet) on lines unchanged from main.
- Every later lane on every stage of every story will stop at gate 2 for the
  same reason until main is clean: the findings are on main, not on the
  stories' diffs.
- The harness CI job fails on main as well (PR #404), and main has no branch
  protection, so findings accumulated across merged PRs unnoticed.

The constraint that frames the story: **the gate is right and main is wrong**.
Gate 2 is `vetGate` in `tools/harness-gate/gates.go`; it runs the project's own
analyzers (`tools/harness-gate/analyzers`, `All = {nosleep, onespawn, cleanup,
fuzzcheck, rootcall, typeassert, scenarioimport, lintignore}`) as a `-vettool`.
The repair is to the code those analyzers flag.

### 1.2 Reproduction (re-measured for this spec)

Measured on this worktree, `03198dca` (= `8caba586` plus the architecture doc
only; no Go change), Windows host, `go` from `src/harness/go.mod`:

```
GOWORK=off go -C tools/harness-gate build -o <out>/hg.exe .
for MOD in src/go src/sdk src/harness                      # from MOD
  for TAGS in -tags=  -tags=replay,scenario,bench  -tags=e2e
    GOWORK=off go vet $TAGS ./...
    GOWORK=off HARNESS_GATE_VETTOOL=1 go vet $TAGS -vettool=<out>/hg.exe ./...
```

| Module | Standard `go vet` (3 tag sets) | `-vettool` (3 tag sets) |
|---|---|---|
| `src/go` | exit 0, 0, 0 | exit 1, 1, 1 |
| `src/sdk` | exit 0, 0, 0 | exit 0, 0, 0 |
| `src/harness` | exit 0, 0, 0 | exit 1, 1, 1 |

De-duplicated by `(file, line, col, rule)` across tag sets: **255 findings in
86 files**, matching the story description and `architecture.md` sec. 1.

| Rule id (analyzer) | Findings | Files | Story estimate |
|---|---:|---:|---|
| QG-4 (`nosleep`) | 120 | 56 | 120 |
| DH-D-UTIL-8 (`scenarioimport`) | 79 | 18 | about 80 in 18 |
| DH-ADR-TOOLCHAIN-8 (`typeassert`): 32 assertions + 2 `unsafe` | 34 | 16 | about 30 + 2 |
| QG-5 (`cleanup`): 15 goroutines + 6 listeners | 21 | 15 | 21 |
| SP-12 (`onespawn`) | 1 | 1 | 1 |
| **Total** | **255** | **86** | 255 in 86 |

Exception baseline (from `architecture.md` C2, computed with the gate's own
`analyzers.Exceptions` over the `goFiles` walk):

```
exceptions: 101 (SA1019 1, SA2001 1, U1000 1, cleanup 2, errdiscard 1, onespawn 1, scenarioimport 41, typeassert 53)
```

### 1.3 Where the findings are (at `03198dca`)

**QG-4 `nosleep` -- 120 in 56 files**, by directory:
`internal/testkit/scenarios` 20; `internal/delegate/jobs/local` 14;
`test/e2e/harness-DSH-M3` 14; `test/e2e/harness-DSH-M2` 12;
`internal/ui/shell` 12; `test/e2e/harness-DSH-M2-GAPS` 6;
`internal/host/stream` 5; `internal/ui/composer` 5; `test/e2e/harness-DSH-M4` 4;
`internal/boot/builtin` 4 (all `storage_test.go`); `internal/testkit/web` 3;
`internal/tools/endpoint` 3; `internal/ui/transcript` 3; `internal/ui/nav` 3;
`internal/ui/interaction` 2; `internal/boot` 2; one each in `internal/ui/menu`,
`internal/ui/gallery`, `internal/util/search`, `internal/world/shellexec/tools`,
`internal/session`, `internal/delegate/jobs/tools`, `internal/ui/prefs`, and
`src/go/loader/provenance_test.go:66`.

**QG-5 `cleanup` -- 21 in 15 files** (file:line, kind):

| File | Lines | Kind |
|---|---|---|
| `internal/delegate/jobs/local/journal_test.go` | 110, 185, 192 | goroutine |
| `internal/delegate/jobs/local/notice_test.go` | 157 | goroutine |
| `internal/host/stream/routes_test.go` | 210 | goroutine |
| `internal/storage/attachments/image_test.go` | 362, 372 | goroutine |
| `internal/testkit/browser/browser_test.go` | 191 | listener |
| `internal/testkit/scenarios/api_admission_scenario_test.go` | 174, 184 | listener |
| `internal/testkit/scenarios/host_signin_scenario_test.go` | 216 | listener |
| `internal/testkit/scenarios/render_hostile_scenario_test.go` | 91 | listener |
| `internal/testkit/scenarios/s19_walks_scenario_test.go` | 351 | goroutine |
| `internal/testkit/scenarios/storage_workspace_scenario_test.go` | 425 / 442 | listener / goroutine |
| `internal/tools/endpoint/endpoint_test.go` | 447, 498 | goroutine |
| `internal/ui/transcript/live_test.go` | 472 | goroutine |
| `internal/ui/transcript/nodes_test.go` | 287 | goroutine |
| `internal/util/search/differential_test.go` | 328 | goroutine |
| `test/e2e/harness-DSH-M3/dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_live_tail_streaming_test.go` | 623 | goroutine |

**DH-ADR-TOOLCHAIN-8 `typeassert` -- 34 in 16 files** (all paths under
`src/harness/`):

| File | Lines | Asserted type |
|---|---|---|
| `internal/host/conversation/conversation.go` | 255 | `*ledger` (from `sync.Map`) |
| `internal/host/dirbrowse/scan.go` | 176 | `candidate` (`heap.Interface.Push`) |
| `internal/host/routes/sessions/routes.go` | 440, 633, 729, 778, 797, 820 | `*createForm`, `*promptForm`, `*queueForm`, `*titleForm`, `*modelForm`, `*forkForm` |
| `internal/host/routes/workspaces/human.go` | 59 | `*answerForm` |
| `internal/host/routes/workspaces/routes.go` | 187, 235, 248, 264, 303, 364 | `*addForm`, `*orderForm`, `*sessionsOrderForm`, `*titleForm`, `*archiveForm`, `*createForm` |
| `internal/host/stream/stream.go` | 347 | `*hub` (from `New(...) Hub`, **not** a `sync.Map`) |
| `internal/ui/composer/routes.go` | 102 | `*draftForm` |
| `internal/ui/interaction/questionroutes.go` | 137 | `*replyForm` |
| `internal/ui/keys/route.go` | 39 | `*rebindForm` |
| `internal/ui/render/markdown.go` | 73, 85, 95, 118, 135, 217 | `*ast.Heading`, `*ast.RawHTML`, `*ast.HTMLBlock`, `*ast.Link`, `*ast.AutoLink`, `*passthrough.PassthroughInline` |
| `internal/ui/theme/theme.go` | 266 | `*form` |
| `internal/ui/transcript/service.go` | 92 | `*sync.Mutex` (from `sync.Map`) |
| `internal/ui/view.go` | 60, 67 | `*template.Template` (from `sync.Map`) |
| `internal/util/search/handlecache.go` | 52, 66, 101 | `*dirHandle` (from `container/list`) |
| `internal/util/search/source_windows.go` | 13 | `unsafe` imported |
| `test/e2e/harness-DSH-M3/s510_capture_windows_test.go` | 9 | `unsafe` imported |

The story text cites `routes.go:444` and `conversation.go:268`; on this tree
the same assertions are at `routes.go:440` and `conversation.go:255` (main
moved). Stages key on the slice predicate, not on line numbers.

**DH-D-UTIL-8 `scenarioimport` -- 79 in 18 files** (count per file):
`internal/ui/shell/stream_scenario_test.go` 14;
`internal/ui/composer/composer_scenario_test.go` 14;
`internal/ui/shell/island_scenario_test.go` 9;
`internal/testkit/web/lane_test.go` 8; `internal/ui/dock/layout_scenario_test.go` 6;
`internal/ui/menu/widgets_scenario_test.go` 6;
`internal/testkit/scenarios/uiconv_approval_scenario_test.go` 3;
`internal/testkit/scenarios/uiconv_toolcards_scenario_test.go` 3;
`internal/ui/gallery/gallery_scenario_test.go` 3;
`internal/testkit/scenarios/{uiconv_check_test, render_hostile_scenario_test, render_hostile_check_test, human_grant_rig_test}.go` 2 each;
`internal/testkit/scenarios/{ui_kit_scenario_test, s19_walks_scenario_test}.go`,
`internal/ui/assets/{release_test, testhook_test}.go`,
`internal/ui/nav/nav_scenario_test.go` 1 each.
The 12 R3 files (`architecture.md` sec. 6.5) account for 72 of the 79.

**SP-12 `onespawn` -- 1:** `internal/testkit/claudestandin/main.go:23`
imports `os/exec` (used at `main.go:123`, `exec.Command(srv.Command, srv.Args...)`).

### 1.4 Adjacent facts the repair must respect

1. **Gate 1 fails on main before gate 2 runs.** `gofmt -l` reports
   `src/harness/internal/delegate/steer/steer.go` and
   `src/harness/internal/util/egress/sysproxy_other.go` (no final newline;
   from #397). The full gate therefore cannot print its own `exceptions:`
   line on main. Operator answer `gofmt-final-newline` (recorded in
   `architecture.md` sec. 1): S1 adds the final newline to both files.
2. **The 18 runs are host-OS scoped.** `go vet` compiles only files whose
   `GOOS` matches the host. The two `unsafe` findings are `_windows` files and
   appear only on a Windows host; Linux-only findings appear only on Linux.
   The WSL lane also failed gate 2, so the advisory cross-OS census of
   `architecture.md` sec. 5.1.3 is run, but it is not acceptance (PIN-2).
3. **Scenario-file predicate** (`scenarioimport.go`): a `_test.go` is a
   scenario file if it lies under `internal/testkit/scenarios/`, has a
   `//go:build` line that names `scenario` (even negated), or imports
   `internal/testkit/scenario`. Allowed harness-internal imports are exactly
   `internal/testkit/scenario` and `internal/testkit/launcher`; sub-packages
   are not allowed.

---

## 2. In scope

| Id | Item | Anchor in story description |
|---|---|---|
| IS-1 | Remove every QG-4 `time.Sleep` reference in test files of `src/go` and `src/harness` (120 at `03198dca`, plus any new ones in a stage's slice at its start). | "QG-4 nosleep, 120 findings" |
| IS-2 | Register the release of every goroutine (15) and listener (6) a test starts, with a `t.Cleanup` that observably waits for or closes it. | "QG-5 cleanup, 21 findings" |
| IS-3 | Resolve the 79 `scenarioimport` findings: R1 through a test-kit facade in `internal/testkit/scenario`; R2 by making the file an in-package test; R3 (12 files) per P-1a. | "DH-D-UTIL-8 scenarioimport, about 80 findings in 18 files" |
| IS-4 | Convert all 32 unchecked assertions to a form with no assertion or with a comma-ok routed to an existing error path; add reasoned directives to the 2 `unsafe` imports naming the Windows API. | "DH-ADR-TOOLCHAIN-8 typeassert, about 30 findings ... and 2 unsafe imports" |
| IS-5 | Start the listing MCP server in `internal/testkit/claudestandin/main.go` through `internal/world/subprocess` instead of `os/exec`, with a preservation test. | "SP-12, 1 finding" |
| IS-6 | One typed accessor `web.FormAs[T]` in `internal/host/web` replacing the 17 `rq.Form().(*xForm)` sites. | Needed by IS-4 (the "*Form assertions in internal/host/routes/workspaces and internal/ui") |
| IS-7 | Final newline in `internal/delegate/steer/steer.go` and `internal/util/egress/sysproxy_other.go` (S1). | Operator answer `gofmt-final-newline`; lets the full gate reach gate 2 and print its own exception total |
| IS-8 | Each stage re-runs the 18 vet commands on current main at its start and again before merge, and fixes every finding its slice predicate matches, including findings that appeared after `8caba586`. | "Each stage re-runs the vet commands on current main at its start ..." |
| IS-9 | Each stage reports the gate's printed exception total before and after. | "Report the gate's printed exception total before and after in each stage" |
| IS-10 | New proof tests named exhaustively in `architecture.md` I-7 (`host/web/formas_test.go`, `host/dirbrowse/scan_internal_test.go`, `ui/render/markdown_internal_test.go`, `testkit/claudestandin/main_test.go` + 2 goldens, `testkit/scenario/{browser,wait}_test.go`). | "the tests of every touched package pass with -race" -- a touched package with no test of the changed path proves nothing |

## 3. Out of scope

| Id | Item | Why |
|---|---|---|
| OS-1 | Any change under `tools/harness-gate/**`: analyzers, `gates.go`, gate order, `vetTagSets`, rule text, `policytext.go`. | PIN-1 |
| OS-2 | Baseline, allow-list or exemption files of any kind. | PIN-1 |
| OS-3 | Other failing gates and tests on main: seed-PNG, `ui/msg` gallery keys, `archtest` checks, `sdkserver`. | Story "Out of scope" |
| OS-4 | Branch protection and CI settings (including the harness CI job's configuration). | Story "Out of scope" |
| OS-5 | Running lanes, guarded runs, S17 or S18 as acceptance. | PIN-2 |
| OS-6 | Editing `docs/stories/harness-DSH-*/evidence/*`, any milestone `closure.md`, built-through markers or `impl.md` ticks. | PIN-2 |
| OS-7 | Retrying harness:DSH-M4 stage 2.5. | Operator action after this story's final merge |
| OS-8 | `src/sdk`: clean in all 6 of its runs; touched only if a stage-start census shows a new finding there. | Measured (sec. 1.2) |
| OS-9 | Rewriting R3 scenario files to drive the built binary instead of in-process product packages. | A redesign of 12 component tests, not a repair; P-1a chose directives instead |

## 4. Non-goals

- **No product behaviour change.** Non-test edits are limited to the list in
  `architecture.md` I-7. A route still answers the same status, body and
  headers for every request it answered before; a renderer still renders the
  same HTML; a cache still holds the same values.
- **No new abstraction beyond the two the repetition count justifies:**
  `web.FormAs[T]` (17 identical sites) and the scenario facade (R1 files +
  every `nosleep` fix in a scenario file). The `sync.Map`, `container/list`
  and `container/heap` sites are fixed locally, one typed holder per site,
  not a shared generic cache package (each site has one caller).
- **No coverage chase.** Proof tests exist only where a changed path has no
  existing test (IS-10).
- **No test-speed work.** A converted wait may be faster (synctest) or equal
  (bounded poll); it is never shorter-bounded than the sleep plus the test's
  existing deadline.
- **No clean-up of exceptions that already exist.** The 101 baseline
  directives stay as they are; removing them is not this story.

---

## 5. Hard constraints

| Id | Constraint | Check |
|---|---|---|
| HC-1 | `tools/harness-gate/**` is byte-identical to the stage base at every stage merge. | `git diff --quiet <base> -- tools/harness-gate` exits 0 |
| HC-2a | New `//lint:ignore typeassert` directives: only on the 2 `unsafe` imports (plus any new `unsafe` import found in a slice at stage start), each naming the Windows API that needs it (sec. 6.3). **Zero** by-construction assertion directives, although PIN-1 permits them, because Done-when allows the total to grow only by the `unsafe` directives. | Stage Report lists every new directive; ledger `typeassert` grows by exactly that number |
| HC-2b | New `//lint:ignore scenarioimport` directives: only in S8, only in the 12 R3 paths of sec. 6.5, one per remaining flagged import spec, each with the per-file reason of sec. 6.5. Conditional on P-1a (open question `p1a-still-binding`). | Ledger `scenarioimport` = 41 + d; every new directive's file is in the list |
| HC-2c | No `//lint:file-ignore` (always a finding, `directive.go:30-31`); no directive of any other check. | Census + ledger |
| HC-3 | No `v, ok := x.(T); if !ok { panic(...) }` and no `ok` that is discarded. An assertion is removed structurally or its failure goes to an error path the caller already handles (`architecture.md` I-4). | Review of each diff hunk |
| HC-4 | Tests keep their meaning: no deleted test, no weakened or removed assertion, no new `t.Skip`/`SkipNow`/`Skipf`, no new or widened build tag, no removed build tag from a file that needs Chromium, a model, or a signed-in client (it would land in the default `test` gate). | Diff review; `git diff --stat` shows no deleted `Test*` func |
| HC-5 | A `time.Sleep` is replaced by: virtual time (`internal/testkit/clock`: `Run`, `Advance`, `Settle`, `Until`), an explicit signal (channel, `sync.WaitGroup`, existing test hook, process exit), or a bounded poll on an observable fact (`procwait.Until`/`Poll` outside scenario files, `scenario.Until`/`Poll` inside them). A negative assertion ("nothing happens for d") keeps its window d. | `architecture.md` sec. 6.1 decision tree |
| HC-6 | A scenario file never gains a harness-internal import while another rule is fixed in it (`architecture.md` I-5). | Stage census shows no new `scenarioimport` finding |
| HC-7 | Acceptance is the 18 runs + `-race` tests of touched packages, in the worktree, on the stage branch rebased on current main. | sec. 8 |
| HC-8 | No write under `docs/stories/harness-DSH-*/evidence/`, to any `closure.md`, built-through marker or `impl.md` tick. | `git diff --name-only` of the stage |
| HC-9 | At most about 20 files per stage; stages split by rule family and package group (`architecture.md` sec. 7, S1..S9). | Stage PR file count |
| HC-10 | Every `-race` run needs cgo and a C compiler; a missing compiler fails the run, never skips it. | `CGO_ENABLED=1 go test -race -count=1 <pkgs>` |

---

## 6. Pinned technical decisions

These are the shapes `architecture.md` sec. 11 asks this document to pin.
Each was chosen against the code at `03198dca`.

### 6.1 `web.FormAs[T]` (C7)

Placed in `src/harness/internal/host/web/pipeline.go` directly below
`func (rq *Request) Form() any { return rq.form }` (line 252):

```go
// FormAs is the request's decoded form as T, the pointer type its route
// declared in Route.Form. A route whose declared Form is not a T is a
// programming error; it is answered as the pipeline's internal-error Problem,
// never a panic.
func FormAs[T any](rq *Request) (T, *Problem) {
	f, ok := rq.form.(T)
	if !ok {
		var zero T
		return zero, &Problem{Status: http.StatusInternalServerError, Code: CodeInternal, RequestID: rq.requestID}
	}
	return f, nil
}
```

The `Problem` literal is the one `pipeline.go` already returns for internal
errors (lines 639, 744, 783). Every caller's handler returns `web.Response`,
which `*web.Problem` satisfies, so each site becomes:

```go
f, bad := web.FormAs[*createForm](rq)
if bad != nil {
	return bad
}
```

The caller must not `return bad` unconditionally (a nil `*Problem` in a
`web.Response` interface is non-nil). Sites: the 6 in
`host/routes/sessions/routes.go`, 6 in `host/routes/workspaces/routes.go`,
`host/routes/workspaces/human.go:59`, `ui/composer/routes.go:102`,
`ui/interaction/questionroutes.go:137`, `ui/keys/route.go:39`,
`ui/theme/theme.go:266` (17). Proof: `host/web/formas_test.go` covers the
match and the mismatch branch (status 500, `CodeInternal`, request id carried).

### 6.2 Typed holders (no assertion remains)

| Site | Today | Pinned shape |
|---|---|---|
| `host/conversation/conversation.go:251-256` | `var ledgers sync.Map`; `LoadOrStore(r, &ledger{...}).(*ledger)` | `var ledgers struct { mu sync.Mutex; m map[agent.Registry]*ledger }`; `ledgerOf` locks, returns the existing entry or stores and returns a new one. Same key, same lazy create, same sharing across `Commands` rebuilt over the same registry. `agent.Registry` is already used as a `sync.Map` key, so it is comparable. |
| `ui/view.go:58-68` | `byLang sync.Map` of `*template.Template` | a closure-local `struct { mu sync.Mutex; m map[string]*template.Template }`; lookup, on miss `set.Clone()` + `Funcs(...)`, store-if-absent under the lock. Clone errors still return `fmt.Errorf("ui: view %q: %w", ...)`. |
| `ui/transcript/service.go:90-93` | `s.locks sync.Map` of `*sync.Mutex` | `locksMu sync.Mutex; locks map[string]*sync.Mutex` on `Service`, initialised where `Service` is built; `lock(sid)` returns the existing or a new mutex. |
| `host/stream/stream.go:347` | `New(Options{...}).(*hub)` where `New(opts ...Options) Hub` returns `&hub{...}` (line 195) | Move the body of `New` to unexported `func newHub(o Options) *hub`; `New` becomes `return newHub(o)` after its option defaulting; line 347 calls `newHub(...)` directly. `architecture.md` sec. 6.4 lists this site under "sync.Map caches"; it is not one (see sec. 10). |
| `util/search/handlecache.go` (52, 66, 101) | `byKey map[string]*list.Element`, `lru list.List`, `e.Value.(*dirHandle)` | Intrusive list: add `prev, next *dirHandle` to `dirHandle`; `byKey map[string]*dirHandle`; `handleCache` keeps `head, tail *dirHandle` and `n int` with `moveToFront`, `pushFront`, `remove` methods. LRU order, `max`, eviction from the back and the `refs`/`gone` close rule are unchanged; covered by the package's existing tests under `-race` on Windows. |
| `host/dirbrowse/scan.go:176` | `largest` implements `heap.Interface`; `Push(x any)` asserts `candidate` | As `architecture.md` sec. 6.4: delete `Push`/`Pop`, add `(*largest).push(c candidate)` (append + sift-up) and `(*largest).fixTop()` (sift-down from 0) with the same `Less`/`Swap`; drop `container/heap`. Proof `scan_internal_test.go` (package `dirbrowse`). |
| `ui/render/markdown.go` (73, 85, 95, 118, 135, 217) | `n.(*ast.Heading)` etc. inside goldmark `NodeRendererFunc`s | `v, ok := n.(*ast.Heading); if !ok { return ast.WalkStop, errUnexpectedNode(n) }` with one package-level `errUnexpectedNode(n ast.Node) error` wrapping a sentinel `errNodeKind`. The error reaches `(*Renderer).html` and then `(*Renderer).Markdown`'s existing escaped-`<pre>` fallback (`render.go:78-94`). Proof `markdown_internal_test.go` at the three points `architecture.md` sec. 6.4 names. |

### 6.3 `unsafe` directives (the only `typeassert` directives added)

Read from the files; each reason names the API that needs `unsafe`:

| File | Directive (placed on its own line directly above `"unsafe"` in the import block) |
|---|---|
| `src/harness/internal/util/search/source_windows.go:13` | `//lint:ignore typeassert NtCreateFile needs unsafe.Sizeof(OBJECT_ATTRIBUTES), and GetFileInformationByHandleEx (FileAttributeTagInfo, FileIdBothDirectoryInfo) takes a raw buffer pointer whose FILE_ID_BOTH_DIR_INFO records are read with unsafe.Pointer/unsafe.Slice` |
| `src/harness/test/e2e/harness-DSH-M3/s510_capture_windows_test.go:9` | `//lint:ignore typeassert CreateToolhelp32Snapshot's PROCESSENTRY32 needs its Size set from unsafe.Sizeof, and iphlpapi GetExtendedTcpTable is called through LazyProc.Call with unsafe.Pointer buffer and size arguments` |

Form matches the existing precedents (for example
`internal/world/fs/local/ident_windows.go:10`). Ledger effect: `typeassert 53 -> 55`.

### 6.4 Scenario facade (C6) in `internal/testkit/scenario`

New files `browser.go` and `wait.go`; tests `browser_test.go`, `wait_test.go`.

```go
// browser.go
type Browser = browser.Browser

// OpenBrowser requires Chromium (browser.Require: a missing, old or hanging
// Chromium fails, never skips -- M3-C-15), opens a browser on profileDir under
// t's context, and registers its Close with t.Cleanup.
func OpenBrowser(t testing.TB, profileDir string) *Browser

// Eval is browser.Eval.
func Eval[T any](b *Browser, expr string) (T, error)

// wait.go
// Until fails t when fact does not hold within the bound; the bound is
// context.WithTimeout(t.Context(), within), delegated to procwait.Until.
func Until(t testing.TB, within time.Duration, fact func() bool)

// Poll is procwait.Poll.
func Poll(ctx context.Context, fact func() bool) error
```

`*Browser` methods (`Navigate`, `WaitVisible`, `Click`, `Text`, `NewTab`,
`Close`, ...) come through the alias, so R1 callers change only their import
and constructor. Cycle rule: `testkit/browser` imports only `util/herr`,
`world/sandbox`, `world/subprocess` and chromedp; `testkit/procwait` imports
only the standard library; neither imports `testkit/scenario`, so no cycle.

### 6.5 `scenarioimport` per file

**R2 (in-package):** `internal/ui/assets/release_test.go`,
`internal/ui/assets/testhook_test.go` become `package assets`; the
self-import and its qualifier go; build lines and assertions unchanged.

**R1 (facade):** `internal/ui/nav/nav_scenario_test.go`,
`internal/testkit/scenarios/ui_kit_scenario_test.go`,
`internal/testkit/scenarios/s19_walks_scenario_test.go`: `testkit/browser`
-> `scenario.OpenBrowser` / `scenario.Eval` / `*scenario.Browser`.

**R1\* `internal/testkit/scenarios/human_grant_rig_test.go` -- finding: its
`scenariodriver` surface is NOT kit-only.** The rig uses
`browser.Browser`, `browser.Eval` (facade-able) and
`scenariodriver.Human2Lang`, `scenariodriver.Human2Answer`,
`scenariodriver.ClassifyHuman2Answer`
(`internal/testkit/scenariodriver/human2_contract.go:139-192`).
`ClassifyHuman2Answer` matches a refusal's detail against the product's
message catalogue (`ui.Req.T` over `msg.WorkspacesHumanNotYours`, ...) and
maps it to `human.Code`, so moving it into `scenario` would make the facade
import `ui`, `ui/msg` and `human` (violates C6's boundary rule). It is not one
of the 12 P-1a paths. Per `architecture.md` sec. 6.5 this is a new operator
question, raised here as `human-grant-rig-route`. Until answered, S6 merges
the rig's `browser` switch and its `nosleep` fixes (lines 134, 239, 312) and
leaves its one `scenariodriver` finding open; the story is not done until it
is resolved.

**R3 (P-1a directives), the 12 files.** Kit imports the facade covers without
a cycle are switched first (only `testkit/browser` in files outside
`internal/ui/*`, none at `03198dca` -- the five `testkit/scenarios` R3 files
import product packages only). Every remaining flagged import gets one
directive directly above its spec:
`//lint:ignore scenarioimport <pkg>: <why> (operator-approved P-1a, DSH-VET-BASE)`.
The per-file `<why>` (true for each import in the file, read from its
header comments) is pinned:

| File | Pinned `<why>` |
|---|---|
| `testkit/scenarios/render_hostile_check_test.go` | `the hostile-markdown oracle compares the page with the product renderer's own output (render.Markdown, default config)` |
| `testkit/scenarios/render_hostile_scenario_test.go` | `the TC-11g sanitizer corpus scenario renders each case through the product renderer to bound what the browser may show` |
| `testkit/scenarios/uiconv_approval_scenario_test.go` | `the DH-E-UICONV-4 two-browser approval scenario reads approval outcomes and catalogue text the oracle checks` |
| `testkit/scenarios/uiconv_check_test.go` | `the DH-E-UICONV-4 oracle compares the reported text with the product catalogue` |
| `testkit/scenarios/uiconv_toolcards_scenario_test.go` | `the DH-E-UICONV-5 tool-card scenario checks card kinds and states against the product's toolcard and catalogue definitions` |
| `testkit/web/lane_test.go` | `TC-16s keyless browser lane seeds and reads the session store and home the built dsh web serves` |
| `ui/composer/composer_scenario_test.go` | `in-process Chromium component test of the composer assembles the host pipeline it is served by` |
| `ui/dock/layout_scenario_test.go` | `in-process Chromium layout test of the dock renders the kit regions the frame page draws` |
| `ui/gallery/gallery_scenario_test.go` | `in-process Chromium test of the served gallery composed as the product composes the kit` |
| `ui/menu/widgets_scenario_test.go` | `in-process Chromium test of the kit's partials rendered by their Go views under the real stylesheet` |
| `ui/shell/island_scenario_test.go` | `in-process Chromium test of shell islands served by the real assets and frame policy` |
| `ui/shell/stream_scenario_test.go` | `in-process Chromium test of the stream script against the real host/assets, host/stream hub and shell source (DH-E-UICORE-2 step 7)` |

The S8 implementer confirms each import is in fact used for the stated
purpose; an import whose use does not match its file's `<why>` gets a
reason written for it, never the copied one. Ledger:
`scenarioimport 41 -> 41 + d`, `d <= 72`.

### 6.6 `claudestandin` on `world/subprocess`

As `architecture.md` sec. 6.3: `subprocess.Start(ctx, subprocess.Spec{Argv,
Dir, Env, stdio pipes, Grace, Launch: sandbox.Trusted("claudestandin: the
listing MCP server the real client starts")})`, `Process.Stop`/`Wait` in
`srv.close()`. `Launch` is mandatory (the second `onespawn` predicate). Proof:
`main_test.go` with the two goldens recorded on the pre-swap commit; the same
tests pass unchanged on the post-swap commit.

### 6.7 `nosleep` and `cleanup` conversions

Per `architecture.md` sec. 6.1 and 6.2; additionally pinned:

- `clock.Run` is used only when every goroutine the wait depends on starts
  inside the bubble and none blocks on a socket, pipe, process or Chromium.
  `internal/delegate/jobs/local` (14 sleeps) uses in-process fakes and is the
  primary synctest candidate; `boot/builtin/storage_test.go`,
  `testkit/web`, `host/stream` and all `test/e2e/**` wait on real I/O and use
  a signal or a bounded poll.
- A goroutine release is `t.Cleanup(func() { cancel(); select { case <-done:
  case <-time.After(d): t.Error("goroutine not released") } })` -- the
  analyzer accepts any `t.Cleanup` on the same `t`, the design requires the
  wait.
- A listener release is `t.Cleanup` referencing the listener variable (the
  analyzer requires the reference); a replaced `defer ln.Close()` is removed,
  not duplicated.

---

## 7. Exception ledger targets

| Point | Expected `exceptions:` line |
|---|---|
| Baseline (`8caba586`/`03198dca`) | `101 (SA1019 1, SA2001 1, U1000 1, cleanup 2, errdiscard 1, onespawn 1, scenarioimport 41, typeassert 53)` |
| After S2 (both `unsafe` directives) | `103`, `typeassert 55`, all else unchanged |
| After S8 (P-1a) | `103 + d`, `scenarioimport 41 + d`, `d <= 72` |
| Story end | `103 + d` plus one per new `unsafe` import found in a slice at its start; every other bucket equal to baseline |

Any stage whose after-line differs from its expected line by anything other
than these declared directives fails acceptance. Until S1 merges, the line
comes from the `architecture.md` C2 scratch probe (never committed); from S1
on, the full gate's own line is used and must equal the probe's.

## 8. Acceptance (per stage and story end)

Per PIN-2 and `architecture.md` SF-4 / sec. 9:

1. Rebase on current main; rebuild `hg.exe`; run the 18 commands of sec. 1.2.
   Standard runs exit 0; vettool runs report zero findings whose file matches
   the stage's slice predicate (whole tree exits 0 on the last stage).
2. `CGO_ENABLED=1 GOWORK=off go test -race -count=1 <every touched package>`
   with default tags.
3. Tag-only touched files: `go test -race -tags=<tag> -run '^$' <pkg>`
   (compile and link proof; their bodies run in lanes, out of scope).
4. Exception line before/after matches sec. 7.
5. `git diff --quiet <base> -- tools/harness-gate`; no path under
   `docs/stories/harness-DSH-*/evidence/`, no `closure.md`, no `impl.md` in
   the diff.

Story end: on the final merged commit all 18 runs exit 0 for `src/go`,
`src/sdk`, `src/harness`, and the union of touched packages has passed `-race`.

---

## 9. Risks

| Id | Risk | Likelihood / impact | Mitigation |
|---|---|---|---|
| R-1 | DSH-M4 and other stories keep merging to main; new findings appear in a slice mid-stage, or a stage conflicts. | High / medium | IS-8: census at start and again after the pre-merge rebase; slices keyed by predicate; stages small (HC-9). |
| R-2 | A synctest bubble wraps real I/O and deadlocks or panics ("blocked outside bubble"). | Medium / medium | Sec. 6.7 rule; reviewers check every `clock.Run` body for sockets, pipes, processes. |
| R-3 | A converted wait is less strict than the sleep it replaces (shorter bound, or a negative assertion loses its window). | Medium / high (silent test weakening) | HC-5: bound >= sleep + existing deadline; negative windows kept; Stage Report lists each conversion with old and new bound. |
| R-4 | A `nosleep` fix in a scenario file adds `procwait`/`clock` imports and creates a new `scenarioimport` finding. | Medium / low | HC-6; use `scenario.Until`/`Poll` (S6 lands before S7). |
| R-5 | `FormAs` adds an unreachable branch to six packages and lowers their coverage. | Low / low | The branch lives once, in `host/web`, covered by `formas_test.go`. |
| R-6 | Replacing `sync.Map` with mutex + map changes concurrency behaviour (contention, ordering). | Low / low | Each holder is lock-short; `-race` of the touched packages; semantics (load-or-store once) preserved. |
| R-7 | Intrusive LRU in `util/search/handlecache.go` mis-links and leaks or double-closes a handle. | Low / high (Windows-only path) | Existing package tests run under `-race` on the Windows host (the file is Windows-scoped); `refs`/`gone` rule unchanged. |
| R-8 | Host-OS scoping hides `_linux.go`/`_darwin.go` findings; WSL lane still fails gate 2 after story end. | Medium / medium | Advisory cross-OS census (`architecture.md` 5.1.3) routes such findings to S9; not acceptance (PIN-2). |
| R-9 | P-1a is not re-confirmed (PIN-1 restated without the amendment). | Medium / high (72 findings have no other route) | Open question `p1a-still-binding`; S8 waits; S1..S7 proceed. |
| R-10 | `human_grant_rig_test.go`'s `scenariodriver` import has no sanctioned route. | Certain (measured) / low (1 finding) | Open question `human-grant-rig-route`; S6 merges everything else in the file. |
| R-11 | Gate 1 (gofmt) regresses on main again after S1 (a later PR drops a final newline). | Medium / medium | SF-4 re-checks `gofmt -l`; a new gofmt finding in a later stage's touched files is fixed in that stage; outside them it is reported, not fixed (OS-3 spirit). |
| R-12 | P-1a directive reasons become boilerplate. | Medium / medium | Per-file `<why>` pinned in sec. 6.5; per-import confirmation by the S8 implementer. |

---

## 10. Cross-document notes

- **`architecture.md` sec. 6.4** lists `host/stream/stream.go:347` (`*hub`)
  among "sync.Map caches". The site is `New(...).(*hub)` on the result of
  `func New(opts ...Options) Hub`; sec. 6.2 above pins the unexported
  `newHub` fix. The architecture row should move it to its own row.
- **`architecture.md` sec. 6.5 / S6** expects `human_grant_rig_test.go` to
  take R1 if its `scenariodriver` surface is kit-only. It is not
  (`ClassifyHuman2Answer` depends on `ui`, `ui/msg`, `human`); raised as
  `human-grant-rig-route`.
- **PIN-1 vs P-1a:** the brief's PIN-1 restates the unamended rule; the merged
  architecture records the amendment. Raised as `p1a-still-binding`.
- `implementation-plan.md` and `e2e-scenarios.md` did not exist when this
  iteration was written; they should take the stage slices of
  `architecture.md` sec. 7 and the ledger targets of sec. 7 here.
