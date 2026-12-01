---
title: "dsh base vet repair -- clear main's vet findings so lanes pass gate 2"
storyId: "harness:DSH-VET-BASE"
doc: e2e-scenarios
---

## About this document

This file lists the Gherkin acceptance scenarios QA runs for
harness:DSH-VET-BASE. It is a repair story with no new product behaviour.
The phases and stages match `implementation-plan.md` (Phase 1 to Phase 4,
Stages 1.1 to 4.1). They map to the slices S1 to S9 in `architecture.md`
sec. 7. Proof strategies use only the Test & Environment Contract in
`architecture.md` sec. 9: `in-process`, `golden`, and the ephemeral
`service:*` resources in sec. 9.1. No scenario needs Docker, a DSN, a
credential, a lab or a lane.

### Binding frame (operator pins, restated for QA)

| Pin | What QA checks |
|---|---|
| Pin 1 -- fix the code, never the check | Each stage leaves `tools/harness-gate/**` byte-identical to its base and adds no baseline or exemption file. A new `//lint:ignore` is allowed only above an `unsafe` import, and its reason must name the Windows API that needs it. No stage adds a `typeassert` directive on an assertion, a `scenarioimport` directive, a `//lint:file-ignore`, a `t.Skip` or a new or changed `//go:build` line. No stage deletes a `Test*` function or removes an assertion. |
| Pin 2 -- acceptance is 18 vet runs + `-race` | A stage is accepted when two things hold on current main, in the worktree. First, the 18 vet runs exit 0 for the stage's slice. Second, `go test -race` passes for the packages it touched. Lanes, guarded runs, S17 and S18 are not acceptance. No scenario may require them, and an evaluator must not defer or fail a stage for skipping them. No stage edits `docs/stories/harness-DSH-*/evidence/**`, a `closure.md`, a built-through marker or `impl.md` ticks. |

Pin 1 overrides the P-1a text in `architecture.md` sec. 0, sec. 6.5 and
sec. 7 (S8), and in `tech-spec.md` HC-2b and sec. 6.5. Those sections
allow reasoned `//lint:ignore scenarioimport` directives on the 12 R3
files. This document follows `implementation-plan.md` Stage 3.4 instead.
The R3 product-import findings must be fixed in code, and that stage stays
blocked until the operator answers `r3-product-imports-under-pin`. So
every ledger scenario below expects `scenarioimport 41` at every stage
and at story end.

### Shared definitions used by every scenario

**The census (C1).** Run this from the worktree root on current
`origin/main` plus the stage branch, exactly as `vetGate` in
`tools/harness-gate/gates.go` does with `vetTagSets`:

The census never stops early, and it never lets one run's result hide
another's. Every run writes its own output file and its own exit-code
file. The census runs all 18 runs, even when some exit non-zero. Before
the last stage, vettool runs are *expected* to exit 1 because of findings
in other stages' slices. QA judges the result only afterwards, from the
recorded files.

```bash
set +e                       # never abort on a failing run; every result is recorded below
set -u -o pipefail
OUT=$(mktemp -d); CENSUS="$OUT/census"; mkdir -p "$CENSUS"
GOWORK=off go -C tools/harness-gate build -o "$OUT/hg.exe" . \
  || { echo "census: gate build failed" >&2; exit 2; }        # no runs are possible without hg.exe
for MOD in src/go src/sdk src/harness; do
  m=${MOD//\//_}
  for TAGS in -tags= -tags=replay,scenario,bench -tags=e2e; do
    t=${TAGS#-tags=}; t=${t:-none}; t=${t//,/+}
    (cd "$MOD" && GOWORK=off go vet $TAGS ./...) \
      >"$CENSUS/$m.$t.std.out" 2>&1
    echo $? >"$CENSUS/$m.$t.std.rc"
    (cd "$MOD" && GOWORK=off HARNESS_GATE_VETTOOL=1 go vet $TAGS -vettool="$OUT/hg.exe" ./...) \
      >"$CENSUS/$m.$t.vettool.out" 2>&1
    echo $? >"$CENSUS/$m.$t.vettool.rc"
  done
done
ls "$CENSUS"/*.rc | wc -l    # must print 18; fewer means a run was not recorded
```

The census produces 18 `<module>.<tags>.<kind>.rc` files and 18 matching
`.out` files. That is 3 modules x 3 tag sets x 2 kinds. `$OUT` is a
temporary directory outside the tree. The Stage Report copies the 18 exit
codes as a table, one row per (module, tag set) and one column per kind.

A *finding* is one line of a `*.vettool.out` file that matches `$FIND`
below. Every own analyzer in `tools/harness-gate/analyzers` builds its
message so that it ends in its rule ID in parentheses, for example
`... an explicit signal (QG-4)` in `nosleep.go`, `... (SP-12)` in
`onespawn.go`, and `... (DH-D-UTIL-8)` in `scenarioimport.go`. Findings
are de-duplicated by `(file, line, col, rule)` across the three tag
sets, because a file without tags is reported once per tag set that
compiles it.

A *run error* is any failure of the build, type-check or tool rather
than an analyzer finding. It is detected line by line, so it is found
**even when the same run also prints findings**. A run is a run error
when any of these holds:
- its `.out` has a line that is not a finding (`$FIND`) and not benign
  (`$BENIGN`: a `# <package>` header that go vet prints before a
  package's diagnostics, or a `go: downloading` line). A type-check
  error such as `x.go:3:2: undefined: y`, a `vet:` line, a
  `cannot find package` line, or a panic trace from `hg.exe` all fail
  this test, because none ends in a rule ID;
- it is a standard run whose `.rc` is not `0`;
- it is a vettool run whose `.rc` is not `0` or `1`;
- it is a vettool run whose `.rc` is `1` but whose `.out` has no
  finding, so nothing explains the failure;
- it is a vettool run whose `.rc` is `0` but whose `.out` has a finding.

A run error fails the census for every stage, whatever the stage's
slice. The classifier runs after the census, over all 18 results:

```bash
FIND='^[^ ]+\.go:[0-9]+:[0-9]+: .* \((QG|SP|DH)-[A-Z0-9-]+\)$'
BENIGN='^(# [^ ]+( \[[^]]+\])?|go: downloading [^ ]+ [^ ]+)$'
RUNERR=0
for rc in "$CENSUS"/*.rc; do
  out=${rc%.rc}.out; code=$(cat "$rc")
  other=$(grep -Ev "$FIND|$BENIGN" "$out" | grep -c .)   # lines that are neither
  finds=$(grep -Ec "$FIND" "$out")
  bad=0
  [ "$other" -ne 0 ] && bad=1                        # build/type-check/tool output, even beside findings
  case "$rc" in
    *.std.rc)     [ "$code" -ne 0 ] && bad=1 ;;
    *.vettool.rc) case "$code" in
                    0) [ "$finds" -ne 0 ] && bad=1 ;;
                    1) [ "$finds" -eq 0 ] && bad=1 ;;
                    *) bad=1 ;;
                  esac ;;
  esac
  [ "$bad" -eq 1 ] && { echo "RUN-ERROR $out (rc=$code, findings=$finds, other=$other)"; RUNERR=1; }
done
echo "run errors: $RUNERR"     # must print 0 for any stage to pass
```

The Stage Report quotes the `run errors:` line and every `RUN-ERROR`
line, if there is one.

**Slice-scoped zero.** QA evaluates this after all 18 runs are recorded.
Before the last stage lands, a stage is vet-clean when all three hold:
1. all 9 `*.std.rc` files contain `0`;
2. the classifier prints `run errors: 0`, so no run, standard or
   vettool, has a run error;
3. after de-duplication, no finding in any `*.vettool.out` names a file
   that matches the stage's predicate (`architecture.md` sec. 7).

A vettool `.rc` of `1` caused only by out-of-slice findings does not fail
the stage. After the last stage, all 18 `.rc` files must contain `0`.

**Exception line (C2).** Before Stage 1.1 merges, gate 1 (gofmt) fails on
`internal/delegate/steer/steer.go` and `internal/util/egress/sysproxy_other.go`,
so the full gate never prints its own line. In that window the line comes
from the scratch probe in `architecture.md` sec. 5.3. This probe is never
committed. After Stage 1.1 merges, the line comes from the gate itself:

```
GOWORK=off go -C tools/harness-gate run . --root ../.. --through vet
```

The baseline at `8caba586` is:

```
exceptions: 101 (SA1019 1, SA2001 1, U1000 1, cleanup 2, errdiscard 1, onespawn 1, scenarioimport 41, typeassert 53)
```

**Stage Report.** The PR body of each stage records these items
(`architecture.md` sec. 4.5): `censusBefore`, `censusAfter`,
`exceptionsBefore`, `exceptionsAfter`, the `-race` package list with exit
codes, the old and new bound for each converted sleep, and the base commit.
QA reads the "before" values from the Stage Report.

**Guard checks.** Each stage runs these against its base commit `<base>`:

```
git diff --quiet <base> -- tools/harness-gate                       # exit 0
git diff --name-only <base> | grep -E 'docs/stories/harness-DSH-[^/]+/(evidence/|closure\.md|impl\.md)'   # no output
git diff -U0 <base> -- '*.go' | grep -E '^\+.*(//lint:file-ignore|//lint:ignore|t\.Skip\(|//go:build)'   # no output
```

The last check must print nothing, with one exception. In Stage 1.2 it
prints only the `//lint:ignore typeassert` lines placed directly above an
`"unsafe"` import, and each of those lines is listed in the Stage Report.

**Environment variables used.** Tests refer only to these variable names:
`GOWORK`, `HARNESS_GATE_VETTOOL`, `CGO_ENABLED`, `GOOS` (advisory census
only), `CLAUDESTANDIN_URL`, `CLAUDESTANDIN_TEST_ROLE` and
`DSH_STUBBROWSER_*`. None of them holds a connection string or a secret.
Every address a test uses is a loopback listener on `127.0.0.1:0`, opened
inside the test.

---

# Phase 1: Non-test source repair

Stages 1.1 (slice S1) and 1.2 (slice S2). Phase 1 covers the
DH-ADR-TOOLCHAIN-8 `typeassert` findings in non-test code, the two
`unsafe` imports, the single SP-12 `onespawn` finding in
`internal/testkit/claudestandin/main.go:23`, and the gofmt final-newline
fix the operator folded into S1.

### Setup
- **Type**: inline
- **Local**: Use a Windows workstation with the Go toolchain pinned by
  `src/harness/go.mod` (go 1.27.4) and a C compiler for `-race` (MSYS2
  gcc, as the `harness` job in `.github/workflows/ci.yml` provisions it).
  From the worktree root:
  1. Build `hg.exe` and run the census (Shared definitions).
  2. From `src/harness`, run
     `CGO_ENABLED=1 GOWORK=off go test -race -count=1 ./internal/host/... ./internal/delegate/steer/... ./internal/util/egress/...` for Stage 1.1.
  3. From `src/harness`, run
     `CGO_ENABLED=1 GOWORK=off go test -race -count=1 ./internal/ui ./internal/ui/composer ./internal/ui/interaction ./internal/ui/keys ./internal/ui/render ./internal/ui/theme ./internal/ui/transcript ./internal/util/search ./internal/testkit/claudestandin/...` for Stage 1.2.
  4. Run the e2e compile proof
     `CGO_ENABLED=1 GOWORK=off go test -race -tags=e2e -run '^$' ./test/e2e/harness-DSH-M3/`.

  Stage 1.2 must run on Windows. `source_windows.go` and
  `s510_capture_windows_test.go` compile only there.
- **CI runner**: GitHub-hosted `windows-latest` and `ubuntu-latest`, the
  same matrix as the `gofmt-vet` and `harness` jobs in
  `.github/workflows/ci.yml`. Both use bash and `actions/setup-go@v5` with
  `go-version-file: src/harness/go.mod`. CI is a mirror only. Acceptance
  is the worktree run (pin 2).
- **Secrets**: none.
- **Pre-test bootstrap**: `GOWORK=off go -C tools/harness-gate build -o "$OUT/hg.exe" .`
  Then `go mod download` in each module, which warms the module cache.
  After that the runs need no network.
- **Gate provisioning**: This phase has no connection env-var and no
  external service. Each dependency is created inside the test binary and
  released by the test:
  - Session stores use `modernc.org/sqlite` compiled into the binary, with
    files under `t.TempDir()` (`service:sqlite-embedded`).
  - HTTP servers use `httptest.NewServer` or `net.Listen("tcp","127.0.0.1:0")`
    and close in `t.Cleanup` (`service:loopback-net`).
  - The test builds `dsh` from the checkout with `dshbin.Path` or
    `dshbin.Program` through `dshbin.Main` (`service:dsh-build`).
  - The stub MCP child for `claudestandin` is the test binary itself,
    re-executed through `os.Args[0]` with `CLAUDESTANDIN_TEST_ROLE=mcp`
    (`service:self-reexec`).

  No required scenario skips. A missing C compiler fails through
  `cCompilerPreflight`; it never skips.

### Scenarios

**Feature:** Non-test code is free of unchecked type assertions, unreasoned
`unsafe` imports and direct `os/exec` use. Product behaviour does not
change.

#### Stage 1.1: Host typeassert and FormAs accessor

- **Scenario:** Stage start records the S1 census on current main
  - **Given** a stage branch created from current `origin/main`, which may
    be newer than `8caba586`
  - **And** `hg.exe` built from that tree
  - **When** the 18 census runs execute
  - **Then** the Stage Report lists `censusBefore`: every DH-ADR-TOOLCHAIN-8
    finding in a non-test file under `src/harness/internal/host/`. At
    `8caba586` that is 16 findings in 6 files, including
    `internal/host/routes/sessions/routes.go:444` and
    `internal/host/conversation/conversation.go:268`.
  - **And** the list includes any S1-predicate finding added to main after
    `8caba586`
  - **And** `exceptionsBefore` equals the baseline line, or the line on
    current main if another story has changed it
  - *Proof*: `service:go-toolchain`

- **Scenario:** S1 slice is vet-clean after the fix
  - **Given** the stage head rebased on current `origin/main`
  - **When** the 18 census runs execute
  - **Then** all 9 standard runs exit 0
  - **And** no vettool run reports a DH-ADR-TOOLCHAIN-8 finding in a
    non-test file under `src/harness/internal/host/`
  - **And** every finding listed in `censusBefore` is absent from
    `censusAfter`
  - *Proof*: `service:go-toolchain`

- **Scenario:** Edge -- the census records all 18 runs even when early runs fail
  - **Given** a tree where `src/go` vettool runs exit 1 because of findings
    outside the S1 slice, such as the QG-4 finding at
    `src/go/loader/provenance_test.go:66`
  - **When** the census script runs under `set +e`
  - **Then** `ls "$CENSUS"/*.rc | wc -l` prints `18`
  - **And** the `src/sdk` and `src/harness` results after the failing
    `src/go` run are recorded with their own exit codes, not masked by it
  - **And** the S1 verdict is computed afterwards from the recorded files:
    the 9 `*.std.rc` files are `0`, there is no run error, and there is no
    S1-predicate finding. A vettool `.rc` of `1` caused only by
    out-of-slice findings does not fail S1.
  - *Proof*: `service:go-toolchain`

- **Scenario Outline:** Edge -- a run error fails the census regardless of slice
  - **Given** a recorded census result of `<kind>` with `.rc` `<rc>` and
    `.out` content `<out>`
  - **When** the run-error classifier from Shared definitions runs
  - **Then** it prints a `RUN-ERROR` line for that file and
    `run errors: 1`
  - **And** the stage fails, even though no in-slice finding exists
  - **Examples:**

    | kind | rc | out |
    |---|---|---|
    | vettool, `-tags=e2e` | `1` | only `# <pkg>` and `x_e2e_test.go:3:2: undefined: y` (type-check error, no finding) |
    | vettool | `2` | empty (tool crash or bad `-vettool` path) |
    | standard | `1` | `x.go:9:2: unreachable code` (a standard vet report) |
  - *Proof*: `service:go-toolchain` (the classifier runs on the recorded
    files; the rows can be fixed `.out`/`.rc` pairs in a scratch
    `$CENSUS`)

- **Scenario:** Edge -- mixed output: an out-of-slice finding beside a build error is still a run error
  - **Given** a vettool run under `-tags=e2e` in `src/harness` whose `.rc`
    is `1`
  - **And** its `.out` holds an out-of-slice finding,
    `src/go/loader/provenance_test.go:66:5: time.Sleep in a test file: wait on virtual time (testing/synctest) or an explicit signal (QG-4)`
    (or any other non-slice finding)
  - **And** the same `.out` also holds a type-check error from another
    package, such as
    `internal/ui/shell/shell_e2e_test.go:12:5: undefined: shellHarness`,
    or a `vet: ` line from `hg.exe`
  - **When** the classifier runs
  - **Then** `finds` is at least 1 and `other` is at least 1 for that file
  - **And** the classifier prints `RUN-ERROR` for it and
    `run errors: 1`, because the line test runs whatever the finding
    count is
  - **And** the stage fails, even though its own slice has no finding and
    a `.rc` of `1` alone would have looked like "out-of-slice findings
    only"
  - *Proof*: `service:go-toolchain`

- **Scenario:** A finding that lands on main mid-stage joins the slice
  - **Given** `censusBefore` was taken at stage start
  - **And** a DSH-M4 merge then added an unchecked `rq.Form().(*xForm)` under
    `internal/host/routes/`
  - **When** the implementer rebases and repeats the census before merge
    (SF-4 step 1)
  - **Then** the new finding appears in the S1 slice and is converted with
    `web.FormAs` in the same PR
  - **And** the stage is not accepted while that finding remains
  - *Proof*: `service:go-toolchain`

- **Scenario:** gofmt is clean, so the full gate reaches gate 2
  - **Given** the final-newline edits to `internal/delegate/steer/steer.go`
    and `internal/util/egress/sysproxy_other.go`, whose diff adds only a
    trailing `\n`
  - **When** `gofmt -l src/go src/sdk src/harness` runs
  - **Then** it prints nothing
  - **And** `harness-gate --through vet` gets past gate 1 and prints its own
    `exceptions:` line
  - *Proof*: `service:go-toolchain`

- **Scenario:** FormAs returns the decoded form when the type matches
  - **Given** a `*web.Request` whose decoded form is a `*createForm`
  - **When** `web.FormAs[*createForm](rq)` is called
  - **Then** it returns the same pointer and a nil `*Problem`
  - *Proof*: `in-process` (`internal/host/web/formas_test.go`)

- **Scenario:** FormAs turns a type mismatch into the pipeline's internal error
  - **Given** a `*web.Request` whose decoded form is a different type
  - **When** `web.FormAs[*createForm](rq)` is called
  - **Then** it returns the zero value and a `*Problem` with status 500,
    code `CodeInternal` and the request's `RequestID`
  - **And** nothing panics
  - *Proof*: `in-process` (`internal/host/web/formas_test.go`)

- **Scenario Outline:** Each route form site uses FormAs and keeps its response
  - **Given** the converted handler `<file>` with form type `<form>`
  - **When** the package's existing route tests post a valid request
  - **Then** the response status and body equal those on the base commit
  - **And** the handler body contains `f, bad := web.FormAs[<form>](rq); if bad != nil { return bad }`
    with no unconditional `return bad`
  - **Examples:**

    | file | form |
    |---|---|
    | `internal/host/routes/sessions/routes.go` | `*createForm`, `*promptForm`, `*queueForm`, `*titleForm`, `*modelForm`, `*forkForm` |
    | `internal/host/routes/workspaces/routes.go` | `*addForm`, `*orderForm`, `*sessionsOrderForm`, `*titleForm`, `*archiveForm`, `*createForm` |
    | `internal/host/routes/workspaces/human.go` | `*answerForm` |
  - *Proof*: `service:dsh-build` and `service:sqlite-embedded`, through the
    packages' existing route tests

- **Scenario:** The conversation ledger cache keeps sharing semantics without sync.Map
  - **Given** `internal/host/conversation/conversation.go` with the typed holder
    `struct { mu sync.Mutex; m map[agent.Registry]*ledger }`
  - **When** two `Commands` values are built over the same `agent.Registry`
    and the package tests run under `-race`
  - **Then** both values see the same `*ledger`
  - **And** no data race is reported
  - **And** the file has no `.(*ledger)` assertion left
  - *Proof*: `service:sqlite-embedded` (`go test -race ./internal/host/conversation/...`)

- **Scenario:** newHub keeps New's defaults
  - **Given** `internal/host/stream/stream.go`, where `New` delegates to
    `newHub(o Options) *hub`
  - **When** the test reads `newHub(Options{})` through the `export_test.go`
    alias
  - **Then** `Now`, `Log` and `Access` are all non-nil
  - **And** line 347 no longer contains `New(...).(*hub)`
  - *Proof*: `in-process` (`internal/host/stream/stream_test.go`)

- **Scenario:** The dirbrowse typed heap keeps the same window
  - **Given** more than `keep` candidates in shuffled order
  - **When** they go through `(*largest).push` and `(*largest).fixTop` in
    the order the scan loop uses
  - **Then** the kept set equals the first `keep` entries of the sorted
    slice
  - **And** `internal/host/dirbrowse/scan.go` no longer imports
    `container/heap`
  - *Proof*: `in-process` (`internal/host/dirbrowse/scan_internal_test.go`, package `dirbrowse`)

- **Scenario:** Edge -- an assertion is not "fixed" by panicking on !ok
  - **Given** the stage diff
  - **When** the reviewer searches the added lines for `if !ok {` followed
    by `panic(`
  - **Then** there is no match (invariant I-4)
  - **And** no `//lint:ignore typeassert` was added on an assertion
  - *Proof*: `golden` (base commit via local git)

- **Scenario:** Touched host packages pass under race
  - **Given** the stage head
  - **When** `CGO_ENABLED=1 GOWORK=off go test -race -count=1 ./internal/host/... ./internal/delegate/steer/... ./internal/util/egress/...`
    runs from `src/harness`
  - **Then** it exits 0 and reports no `WARNING: DATA RACE`
  - *Proof*: `service:dsh-build`, `service:sqlite-embedded`,
    `service:loopback-net`, `service:tempdir`, `service:cgo-race`

- **Scenario:** The exception line is unchanged after Stage 1.1
  - **Given** `exceptionsBefore` equal to the baseline (101)
  - **When** the full gate prints `exceptions:` on the stage head
  - **Then** the line equals `exceptionsBefore` byte for byte
  - **And** it equals the C2 probe's line on the same tree
  - *Proof*: `golden`

- **Scenario:** Guard checks pass for Stage 1.1
  - **When** the three guard checks run against the stage base
  - **Then** `git diff --quiet <base> -- tools/harness-gate` exits 0
  - **And** no evidence path, `closure.md` path or `impl.md` path is in the
    diff
  - **And** no suppression, skip or build-line change was added
  - *Proof*: `golden`

#### Stage 1.2: UI and search typeassert with claudestandin spawn

- **Scenario:** S2 slice is vet-clean on a Windows host
  - **Given** the stage head rebased on current `origin/main`, on Windows
  - **When** the 18 census runs execute
  - **Then** all 9 standard runs exit 0
  - **And** no vettool run reports a DH-ADR-TOOLCHAIN-8 or SP-12 finding
    in the S2 predicate: non-test `internal/ui/**`, non-test
    `internal/util/search/*.go`, `internal/testkit/claudestandin/**`, and
    `test/e2e/**/s510_capture_windows_test.go`
  - **And** this holds in particular for
    `internal/util/search/source_windows.go:13`,
    `internal/util/search/handlecache.go:52` and
    `internal/testkit/claudestandin/main.go:23`
  - *Proof*: `service:go-toolchain`

- **Scenario:** Edge -- the census on a non-Windows host cannot accept Stage 1.2
  - **Given** the S2 census run on Linux
  - **When** QA compares it with the Windows census
  - **Then** the Linux run does not report `source_windows.go` or
    `s510_capture_windows_test.go`, because those files are not compiled
    there
  - **And** the Stage Report states that the Windows census is the
    acceptance run for these two files
  - *Proof*: `service:go-toolchain`

- **Scenario Outline:** Each unsafe import carries a reasoned directive naming its Windows API
  - **Given** `<file>` at the line of its `"unsafe"` import
  - **When** the reviewer reads the line directly above the import
  - **Then** it is `//lint:ignore typeassert <reason>`, where `<reason>`
    names `<api>`, the API that needs `unsafe`
  - **And** the vettool run reports no finding for that import
  - **Examples:**

    | file | api |
    |---|---|
    | `src/harness/internal/util/search/source_windows.go` | `NtCreateFile` / `GetFileInformationByHandleEx` |
    | `src/harness/test/e2e/harness-DSH-M3/s510_capture_windows_test.go` | `CreateToolhelp32Snapshot` / `GetExtendedTcpTable` |
  - *Proof*: `service:go-toolchain` plus `golden` (diff review)

- **Scenario:** Edge -- an unsafe import found mid-stage gets its own reasoned directive
  - **Given** the pre-merge census reports a new `unsafe` import in the S2
    predicate
  - **When** the implementer adds a directive
  - **Then** the reason names the Windows API used in that file, taken from
    the file itself
  - **And** the Stage Report lists it with `file:line` and reason
  - **And** the exception allowance grows by exactly one for it
  - *Proof*: `golden`

- **Scenario:** UI form sites use FormAs
  - **Given** `internal/ui/composer/routes.go` (`*draftForm`),
    `internal/ui/interaction/questionroutes.go` (`*replyForm`),
    `internal/ui/keys/route.go` (`*rebindForm`) and
    `internal/ui/theme/theme.go:266` (`*form`)
  - **When** each package's existing tests run under `-race`
  - **Then** they pass with unchanged responses
  - **And** none of the four files has a `rq.Form().(` assertion left
  - *Proof*: `service:sqlite-embedded`, `service:loopback-net`

- **Scenario:** The view template cache and the transcript lock map behave as before
  - **Given** `internal/ui/view.go`, which uses a closure-local mutex map of
    `*template.Template`
  - **And** `internal/ui/transcript/service.go`, which uses
    `locksMu sync.Mutex; locks map[string]*sync.Mutex`
  - **When** the package tests run under `-race -count=1`
  - **Then** they pass with no data race
  - **And** a template lookup miss still clones the set and adds `Funcs`
  - **And** a template lookup error still has the form `ui: view "<name>": ...`
  - *Proof*: `service:sqlite-embedded`, `service:tempdir`

- **Scenario:** A renderer func rejects the wrong node kind
  - **Given** `(*nodes).heading` in `internal/ui/render/markdown.go` called
    directly with a non-heading node
  - **When** it runs
  - **Then** it returns `ast.WalkStop` and an error that wraps `errNodeKind`
  - *Proof*: `in-process` (`internal/ui/render/markdown_internal_test.go`)

- **Scenario:** html propagates the renderer error without falling back
  - **Given** a `*Renderer` whose goldmark instance maps
    `ast.KindParagraph` to `(*nodes).heading`
  - **When** `(*Renderer).html(src)` runs
  - **Then** it returns `nil` output and that error
  - *Proof*: `in-process`

- **Scenario:** Markdown falls back to escaped text
  - **Given** the same mis-dispatching renderer
  - **When** `(*Renderer).Markdown(req, src)` runs
  - **Then** the result is the sanitized `<pre>` + `html.EscapeString(src)` + `</pre>`
    fallback
  - **And** it has no truncation notice
  - *Proof*: `in-process`

- **Scenario:** The intrusive LRU keeps eviction order and close rules (Windows)
  - **Given** `internal/util/search/handlecache.go`, which uses the intrusive
    list (`prev`, `next`, `byKey`, `head`, `tail`, `n`)
  - **When** the existing handle-cache tests run under `-race` on Windows
  - **Then** least-recently-used eviction from the back, the `max` bound
    and the `refs` / `gone` close rule match the base behaviour
  - **And** `container/list` is no longer imported
  - *Proof*: `service:tempdir` and child process (Windows only)

- **Scenario:** claudestandin stream is unchanged across the subprocess swap
  - **Given** the stub MCP child (the test binary run as
    `CLAUDESTANDIN_TEST_ROLE=mcp`)
  - **And** an `httptest.NewServer` response server whose address is in
    `CLAUDESTANDIN_URL`, closed with `t.Cleanup(srv.Close)`
  - **When** the test binary runs as `standin` with
    `--mcp-config <cfg> --session-id s-1 -p` and stdin `hello`, once on
    commit 1 (`os/exec`) and once on commit 2 (`subprocess.Start`)
  - **Then** on both commits the exit code is 0
  - **And** the server received `Run{Args, Stdin: "hello", Tools: ["mcp__dsh__alpha","mcp__dsh__beta"]}`
  - **And** stdout, with `{{cwd}}` replaced by `<CWD>`, equals
    `testdata/stream.golden.jsonl`
  - **And** the record file reads `started`, then `exited`
  - *Proof*: `golden` + `service:self-reexec` + `service:loopback-net` + `service:tempdir`

- **Scenario:** claudestandin start failure is unchanged
  - **Given** an `--mcp-config` that names a command that does not exist
  - **When** `standin` runs
  - **Then** the exit code is 1 and stdout is empty
  - **And** stderr matches `testdata/start_failure.golden.txt`, which starts
    with `claudestandin: listing server:`
  - **And** the response server was never called
  - *Proof*: `golden` + `service:self-reexec` + `service:loopback-net` + `service:tempdir`

- **Scenario:** claudestandin reports a POST failure
  - **Given** `CLAUDESTANDIN_URL` set to a loopback address whose listener
    the test opened and then closed
  - **When** `standin` runs
  - **Then** the exit code is 1 and stderr starts with `claudestandin:`
  - *Proof*: `service:loopback-net`

- **Scenario:** Edge -- claudestandin no longer imports os/exec
  - **Given** the stage head
  - **When** the SP-12 vettool check analyses `internal/testkit/claudestandin`
  - **Then** it reports no `onespawn` finding
  - **And** `main.go` starts the listing server only through
    `subprocess.Start` with `Launch: sandbox.Trusted(...)`
  - *Proof*: `service:go-toolchain`

- **Scenario:** Touched UI, search and claudestandin packages pass under race
  - **Given** the stage head on Windows
  - **When** the Stage 1.2 `go test -race -count=1` package list runs
  - **And** the e2e compile proof
    `go test -race -tags=e2e -run '^$' ./test/e2e/harness-DSH-M3/` runs
  - **Then** both exit 0
  - *Proof*: `service:sqlite-embedded`, `service:loopback-net`,
    `service:self-reexec`, `service:tempdir`, `service:cgo-race`

- **Scenario:** The exception line grows by exactly the unsafe directives
  - **Given** `exceptionsBefore` of 101 with `typeassert 53`
  - **When** the full gate prints `exceptions:` on the stage head
  - **Then** it reads `103` with `typeassert 55`, plus one for each extra
    `unsafe` directive listed in the Stage Report
  - **And** every other bucket equals `exceptionsBefore`, including
    `onespawn 1` and `scenarioimport 41`
  - *Proof*: `golden`

- **Scenario:** Guard checks pass for Stage 1.2
  - **When** the three guard checks run against the stage base
  - **Then** the gate diff is empty
  - **And** no evidence path, `closure.md` path or `impl.md` path is in the
    diff
  - **And** the only added `//lint:ignore` lines are the `unsafe`
    directives above
  - *Proof*: `golden`

---

# Phase 2: Test wait and release repair

Stages 2.1 (S3, back-end), 2.2 (S4, host/UI non-scenario) and 2.3 (S5,
e2e). This phase fixes the QG-4 `nosleep` and QG-5 `cleanup` findings in
test files that are not scenario files. These are most of the 120 sleeps
and 21 unreleased starts at `8caba586`.

The conversion rule comes from `architecture.md` sec. 6.1/6.2 and
`tech-spec.md` sec. 6.7:
- **In-process wait.** If the wait depends only on in-process timers or
  goroutine state, use `testing/synctest` through `internal/testkit/clock`
  (`clock.Run`, `clock.Advance`, `clock.Settle`).
- **External wait.** If the wait depends on a file, socket, process or
  store, use an explicit signal (channel, process exit) or a bounded poll
  with `internal/testkit/procwait` (`Until`, `Poll`).
- **Negative window.** For a check that something does *not* happen,
  keep the same window `d`.
- **Unreleased goroutine.** Make the goroutine closeable and register a
  waiting `t.Cleanup`.
- **Unreleased listener.** Register a `t.Cleanup` that references the
  listener.

### Setup
- **Type**: inline
- **Local**: Any workstation with the toolchain pinned by
  `src/harness/go.mod` and a C compiler. From the worktree root, run the
  census. Then run, by stage:
  - **Stage 2.1**
    - From `src/go`:
      `CGO_ENABLED=1 GOWORK=off go test -race -count=1 ./loader/...`
    - From `src/harness`:
      `CGO_ENABLED=1 GOWORK=off go test -race -count=1 ./internal/delegate/jobs/... ./internal/boot/... ./internal/tools/endpoint/... ./internal/session/... ./internal/storage/attachments/... ./internal/world/shellexec/... ./internal/util/search/...`
    - Flake check:
      `go test -race -count=3 ./internal/delegate/jobs/local/`
  - **Stage 2.2**, from `src/harness`:
    `CGO_ENABLED=1 GOWORK=off go test -race -count=1 ./internal/host/stream/... ./internal/testkit/browser/... ./internal/ui/interaction/... ./internal/ui/nav/... ./internal/ui/prefs/... ./internal/ui/shell/... ./internal/ui/transcript/...`
  - **Stage 2.3**, from `src/harness`:
    - Compile proof:
      `CGO_ENABLED=1 GOWORK=off go test -race -count=1 -tags=e2e -run '^$' ./test/e2e/...`
    - Untagged helpers:
      `CGO_ENABLED=1 GOWORK=off go test -race -count=1 ./test/e2e/...`
- **CI runner**: GitHub-hosted `ubuntu-latest` and `windows-latest`, the
  `gofmt-vet` and `harness` jobs of `.github/workflows/ci.yml`. CI is a
  mirror only. Acceptance is the worktree run (pin 2).
- **Secrets**: none.
- **Pre-test bootstrap**: `GOWORK=off go -C tools/harness-gate build -o "$OUT/hg.exe" .`
  Then `go mod download` in `src/go` and `src/harness`.
- **Gate provisioning**: This phase has no connection env-var. Each
  dependency is provisioned in-process:
  - **Virtual time.** `testing/synctest` bubbles through
    `internal/testkit/clock`, with no real I/O inside a bubble.
  - **Scratch trees.** Per-test directories from `t.TempDir()`
    (`service:tempdir`).
  - **Session store.** `modernc.org/sqlite` compiled into the binary, with
    the database under the test home (`service:sqlite-embedded`,
    `boot/builtin/storage_test.go`).
  - **Listeners.** `127.0.0.1:0` listeners with `t.Cleanup` close
    (`service:loopback-net`).
  - **`dsh` binary.** Built from the checkout through `dshbin.Main`
    (`service:dsh-build`, boot and world packages).
  - **Stub Chromium.** Built per run by `dshbin.Program` from
    `internal/testkit/browser/testdata/stubbrowser` and driven by
    `DSH_STUBBROWSER_*` env (`service:stub-browser`).

  The bodies of e2e-tagged files need a real model or OS lane. Those runs
  are not acceptance: this stage proves them by compile and link only. No
  required scenario skips.

### Scenarios

**Feature:** Tests wait on the fact a sleep stood in for, and release every
goroutine and listener they start. Every assertion and every negative
window is kept.

#### Stage 2.1: Back-end test sleeps and releases

- **Scenario:** Stage start classifies every sleep before editing
  - **Given** the census on current `origin/main`
  - **When** the S3 predicate is applied: `_test.go` files under `src/go/`
    and under `src/harness/internal/{boot,delegate,tools,session,storage,world,util}/`
  - **Then** the Stage Report lists each QG-4 and QG-5 finding (37 at
    `8caba586`, in 14 files), including `src/go/loader/provenance_test.go:66`
  - **And** each sleep is labelled with the fact it stands in for: in-process
    timer, goroutine state, external I/O, or negative window
  - *Proof*: `service:go-toolchain`

- **Scenario:** S3 slice is vet-clean
  - **Given** the stage head rebased on current main
  - **When** the 18 census runs execute
  - **Then** all 9 standard runs exit 0
  - **And** no vettool run reports QG-4 or QG-5 in the S3 predicate, for
    both modules `src/go` and `src/harness`
  - *Proof*: `service:go-toolchain`

- **Scenario:** jobs/local tests run on virtual time and are stable
  - **Given** the tests in
    `internal/delegate/jobs/local/{journal,local,notice}_test.go` with 14
    sleeps, converted to `clock.Run` + `clock.Advance(d)` / `clock.Settle()`
  - **When** `go test -race -count=3 ./internal/delegate/jobs/local/` runs
  - **Then** every test passes on all three runs, with the same assertions
    as on the base commit
  - **And** no `clock.Run` body opens a socket, pipe or process
  - *Proof*: `in-process`

- **Scenario:** Edge -- a bubble that would block on real I/O is not converted to synctest
  - **Given** a sleep whose waited fact is a file write or a child-process
    exit, for example in `internal/boot/builtin/storage_test.go`
  - **When** the implementer applies the decision tree
  - **Then** the sleep becomes `procwait.Until(ctx, t, fact)` or a
    process-exit wait, not a synctest bubble
  - **And** the test does not panic with "blocked outside bubble" under `-race`
  - *Proof*: `service:sqlite-embedded`, `service:dsh-build`

- **Scenario:** In-process goroutines in jobs/local are observably released
  - **Given** the converted goroutine sites at `journal_test.go` 110, 185
    and 192 and `notice_test.go` 157
  - **And** each goroutine closes a `done` channel on return
  - **When** the tests finish
  - **Then** each `t.Cleanup` cancels the goroutine's context and receives
    from `done` before its deadline
  - **And** no test reports `goroutine not released`
  - *Proof*: `in-process`

- **Scenario:** I/O-backed goroutines are observably released
  - **Given** the converted goroutine sites in
    `internal/tools/endpoint/endpoint_test.go` (447, 498),
    `internal/storage/attachments/image_test.go` (362, 372) and
    `internal/util/search/differential_test.go` (328)
  - **When** `go test -race -count=1 ./internal/tools/endpoint/ ./internal/storage/attachments/ ./internal/util/search/` runs
  - **Then** each cleanup sees `done` closed before its deadline
  - **And** no test reports `goroutine not released`
  - *Proof*: `service:tempdir`, `service:loopback-net`

- **Scenario:** Edge -- a leaked goroutine makes the test fail
  - **Given** one of the converted goroutines, temporarily patched in a
    local scratch copy so it ignores its context
  - **When** that test runs
  - **Then** the cleanup's deadline expires and the test fails with
    `goroutine not released`. This shows the release is observable and not
    just decorative.
  - **And** the scratch patch is discarded and never committed
  - *Proof*: `in-process` (manual QA mutation check)

- **Scenario:** Storage and boot waits keep their meaning
  - **Given** the sleeps in `internal/boot/builtin/storage_test.go` (4)
    and `internal/boot/{release_instructions,release_standing}_test.go`
    (2), converted to bounded polls on the row, file or process fact
  - **When** `go test -race -count=1 ./internal/boot/...` runs
  - **Then** every assertion present on the base commit runs and passes
  - **And** each new bound is at least the old sleep plus the test's
    existing deadline
  - *Proof*: `service:sqlite-embedded`, `service:dsh-build`, `service:tempdir`

- **Scenario:** Negative windows are kept
  - **Given** a converted assertion of the form "nothing happens for `d`"
  - **When** its test runs
  - **Then** it either advances exactly `d` and calls `Settle` in a bubble,
    or `select`s on the event channel against a timer of `d`
  - **And** the Stage Report lists the old and new window, which are equal
  - *Proof*: `in-process` or `service:tempdir`, as the test already uses

- **Scenario:** No test or assertion is weakened
  - **Given** the base commit and the stage head
  - **When** QA diffs the S3 files
  - **Then** no `Test*` function and no `t.Error*`, `t.Fatal*` or
    `require`/`assert` call has been removed
  - **And** no `t.Skip(` and no `//go:build` line has been added
  - *Proof*: `golden`

- **Scenario:** The exception line is unchanged after Stage 2.1
  - **When** the gate prints `exceptions:` on the stage head
  - **Then** it equals `exceptionsBefore`, including the `cleanup 2` bucket
  - *Proof*: `golden`

#### Stage 2.2: Host and UI test sleeps and releases

- **Scenario:** S4 slice is vet-clean
  - **Given** the stage head rebased on current main
  - **When** the 18 census runs execute
  - **Then** all 9 standard runs exit 0
  - **And** no vettool run reports QG-4 or QG-5 in a non-scenario
    `_test.go` file under `internal/host/`, `internal/ui/` or
    `internal/testkit/browser/`
  - **And** `internal/ui/shell/{island,stream}_scenario_test.go` is not
    touched (Stage 3.2 owns it)
  - *Proof*: `service:go-toolchain`

- **Scenario:** The browser test listener is released
  - **Given** `internal/testkit/browser/browser_test.go:191`, where the
    listener is assigned to a named variable and a `t.Cleanup` references it
  - **When** the test ends
  - **Then** the cleanup closes the listener
  - **And** the serving goroutine's `Accept` returns an error satisfying
    `errors.Is(err, net.ErrClosed)` before the deadline
  - **And** a later `net.Dial` to the listener's address fails
  - **And** the file has no remaining `defer ln.Close()` for the same
    listener
  - *Proof*: `service:loopback-net`, `service:stub-browser`, `service:dsh-build`

- **Scenario:** Stream and transcript goroutines are released
  - **Given** the goroutines at `internal/host/stream/routes_test.go:210`,
    `internal/ui/transcript/live_test.go:472` and
    `internal/ui/transcript/nodes_test.go:287`
  - **When** their tests run with `-race -count=1`
  - **Then** each cleanup sees `done` before its deadline
  - **And** no test reports `goroutine not released`
  - *Proof*: `service:loopback-net`, `service:sqlite-embedded`

- **Scenario:** Stream and peer waits use delivered events instead of time
  - **Given** the 5 converted sleeps in `internal/host/stream/{conn,peer,routes}_test.go`
  - **When** the package tests run 3 times
    (`go test -race -count=3 ./internal/host/stream/`)
  - **Then** they pass on every run
  - **And** each wait is a receive on the delivered event or a
    `procwait.Until` on the connection state
  - *Proof*: `service:loopback-net`

- **Scenario:** Touched host and UI packages pass under race
  - **When** the Stage 2.2 `go test -race -count=1` package list runs
  - **Then** it exits 0
  - *Proof*: `service:sqlite-embedded`, `service:loopback-net`,
    `service:tempdir`, `service:stub-browser`, `service:cgo-race`

- **Scenario:** No test, assertion or window is weakened, and the exception line is unchanged
  - **Given** the base commit and the stage head
  - **When** QA diffs the S4 files and reads the gate's `exceptions:` line
  - **Then** no `Test*` function or assertion has been removed
  - **And** no `t.Skip` or build line has been added
  - **And** every new bound is at least the replaced sleep plus the
    existing deadline
  - **And** the exception line equals `exceptionsBefore`
  - *Proof*: `golden`

#### Stage 2.3: End-to-end test sleeps and releases

- **Scenario:** S5 slice is vet-clean under the e2e tag set
  - **Given** the stage head rebased on current main
  - **When** the 18 census runs execute. The `-tags=e2e` runs compile
    `test/e2e/harness-DSH-M2`, `-M2-GAPS`, `-M3` and `-M4`.
  - **Then** all 9 standard runs exit 0
  - **And** no vettool run reports QG-4 or QG-5 under
    `src/harness/test/e2e/`, except in `s510_capture_windows_test.go`
    (Stage 1.2)
  - *Proof*: `service:go-toolchain`

- **Scenario:** Edge -- the slice grows past about 20 files and is split
  - **Given** the stage-start census finds more than about 20 S5 files
  - **When** the implementer plans the PRs
  - **Then** the work ships as two PRs: `harness-DSH-M2` + `harness-DSH-M2-GAPS`
    first, then `harness-DSH-M3` + `harness-DSH-M4`
  - **And** each PR has its own Stage Report and passes these scenarios for
    its own sub-slice
  - *Proof*: `golden` (PR file count)

- **Scenario:** e2e files still compile and link under race
  - **Given** the converted e2e files
  - **When** `go test -race -count=1 -tags=e2e -run '^$' ./test/e2e/...` runs
  - **Then** every package builds and links, and the run exits 0
  - **And** no real model, real Chromium or lane is needed
  - *Proof*: `service:go-toolchain`, `service:cgo-race`

- **Scenario:** Untagged e2e helpers pass under race
  - **When** `go test -race -count=1 ./test/e2e/...` runs with default tags
  - **Then** it exits 0
  - *Proof*: `service:dsh-build`, `service:sqlite-embedded`, `service:loopback-net`, `service:tempdir`

- **Scenario:** The live-tail goroutine has a waiting cleanup
  - **Given** the goroutine at
    `test/e2e/harness-DSH-M3/dh_s_21_*_live_tail_streaming_test.go:623`
  - **When** the vettool run with `-tags=e2e` analyses the file
  - **Then** it reports no QG-5 finding
  - **And** the registered `t.Cleanup` cancels the goroutine's context and
    waits on its `done` channel with a deadline
  - *Proof*: `service:go-toolchain` plus `golden` (diff review)

- **Scenario:** Edge -- a sleep the analyzer does not report is left alone
  - **Given** a string fixture or comment in an e2e file that contains the
    text `time.Sleep`
  - **When** the census runs
  - **Then** the census does not report it, and the stage does not change it
  - *Proof*: `service:go-toolchain`

- **Scenario:** No test, assertion, window or build line is weakened, and the exception line is unchanged
  - **Given** the base commit and the stage head
  - **When** QA diffs the S5 files
  - **Then** no `Test*` function or assertion has been removed
  - **And** no `t.Skip` has been added
  - **And** no `//go:build e2e` line has changed
  - **And** every new bound is at least the replaced sleep plus the
    existing deadline
  - **And** the gate's `exceptions:` line equals `exceptionsBefore`
  - *Proof*: `golden`

---
# Phase 3: Scenario file repair

Stages 3.1 (S6), 3.2 (S7), 3.3 (S8a) and 3.4 (S8b). This phase fixes all
79 DH-D-UTIL-8 `scenarioimport` findings in 18 files at `8caba586`, plus
the QG-4 and QG-5 findings inside scenario files.

A scenario may import only these packages:
- `internal/testkit/scenario`
- `internal/testkit/launcher`
- the standard library
- `src/sdk/...`

The fixes use these routes:
- **R1.** Use the facade C6 in `internal/testkit/scenario`.
- **R2.** Make the file an in-package test.
- **R1\*.** Use the built `dsh-scenario-driver` through `launcher`.
- **Kit-import repair** (Stage 3.3). Route the R3 files' test-kit imports
  through the facade.
- **Product-import repair** (Stage 3.4). This route is blocked by
  `r3-product-imports-under-pin`.

No stage adds a `//lint:ignore scenarioimport` (pin 1).

### Setup
- **Type**: inline
- **Local**: Any workstation with the pinned toolchain and a C compiler.
  From the worktree root, run the census. Then, from `src/harness`:
  - **Stage 3.1**
    - `CGO_ENABLED=1 GOWORK=off go test -race -count=1 ./internal/testkit/scenario/... ./internal/testkit/scenarios/... ./internal/ui/assets/... ./internal/ui/nav/...`
    - `go test -race -tags=replay,scenario,bench -run '^$' ./internal/testkit/scenarios/... ./internal/ui/nav/... ./internal/ui/assets/...`
    - `go test -race -tags=testhook -run '^$' ./internal/ui/assets/...`
    - `go test -race -count=1 -tags=testhook,e2e -run Human2Classify ./internal/testkit/scenariodriver/`
  - **Stages 3.2 to 3.4.** Run two commands over the touched R3 packages:
    - default tags: `go test -race -count=1`
    - compile proof: `go test -race -tags=replay,scenario,bench -run '^$'`

    The touched packages are `./internal/testkit/scenario/...`,
    `./internal/testkit/scenarios/...`, `./internal/testkit/web/...` and
    `./internal/ui/{composer,dock,gallery,menu,shell}/...`.
- **CI runner**: GitHub-hosted `ubuntu-latest` and `windows-latest`, the
  `gofmt-vet` and `harness` jobs of `.github/workflows/ci.yml`. The
  `harness-scenarios.yml` and `harness-browser-lane.yml` workflows run the
  bodies of scenario-tagged files against real Chromium. Those runs are
  lanes and are not acceptance (pin 2).
- **Secrets**: none.
- **Pre-test bootstrap**: `GOWORK=off go -C tools/harness-gate build -o "$OUT/hg.exe" .`
  Then `go mod download` in `src/harness`.
- **Gate provisioning**: This phase has no connection env-var. Each
  dependency is provisioned in-process:
  - **Stub Chromium.** The facade's failure rows (too old, hanging) and
    the hang-path release are proven against the stub Chromium. It is
    built per run by `dshbin.Program` from
    `internal/testkit/browser/testdata/stubbrowser`
    (`service:stub-browser`). Each failure case runs the facade under the
    isolating `recorder`, so the enclosing package run still passes. The
    hang path is released by the preflight's chromedp allocator
    (`startHeadless`), not by `browser.New`. Its release is proven by
    the bounded return of `rec.run`, with the stub unchanged (I-7). A
    per-process exit signal would need a stub change, so it is pending
    scope approval (see Stage 3.1). The stub cannot open a
    DevTools session, so the success-path release is pending a fixture
    (see Stage 3.1).
  - **Scenario driver.** `human2-classify` is proven in-process by calling
    the verb's `run`, with body files under `t.TempDir()`. The rig builds
    the driver with `launcher.Build` from the checkout
    (`service:dsh-build`).
  - **Test home.** `scenario.Home` uses `temphome`, which lives under
    `t.TempDir()` (`service:tempdir`).
  - **Store and listeners.** `testkit/web` default-tag tests use
    `modernc.org/sqlite` and `127.0.0.1:0` listeners.

  Scenario-tagged bodies need real Chromium, a provided service that the
  gate host does not have. They are proven by compile and link only
  (`-run '^$'`). No required scenario skips, and `OpenBrowser` against a
  missing Chromium fails rather than skips (M3-C-15).

### Scenarios

**Feature:** Scenario files import only the scenario kit, the launcher, the
standard library and `src/sdk`. Their waits go through the facade, and
their assertions and build tags are unchanged.

#### Stage 3.1: Scenario kit facade and R1 R2 files

- **Scenario:** S6 slice is vet-clean
  - **Given** the stage head rebased on current main
  - **When** the 18 census runs execute
  - **Then** all 9 standard runs exit 0
  - **And** no vettool run reports QG-4, QG-5 or DH-D-UTIL-8 in these files:
    `internal/ui/assets/{release,testhook}_test.go`,
    `internal/ui/nav/nav_scenario_test.go`, and every non-R3 file under
    `internal/testkit/scenarios/`, including `human_grant_rig_test.go`
  - *Proof*: `service:go-toolchain`

- **Scenario:** scenario.Until returns once the fact holds
  - **Given** a fact that becomes true after a few polls
  - **When** `scenario.Until(t, within, fact)` runs
  - **Then** it returns, and `t` has not failed
  - *Proof*: `in-process` (`internal/testkit/scenario/wait_test.go`)

- **Scenario:** scenario.Until fails fatally when the fact never holds
  - **Given** a fact that is always false
  - **And** the existing `recorder` from `internal/testkit/scenario/scenario_test.go`
  - **When** `scenario.Until(rec, within, fact)` runs in a goroutine. That
    goroutine's deferred function closes `finished`, and a statement after
    the call sets `returned`.
  - **Then** `finished` closes within `within` plus a margin
  - **And** `rec.Failed()` is true, and the recorded message carries the
    `procwait` timeout error
  - **And** `returned` is still false
  - *Proof*: `in-process`

- **Scenario:** scenario.Poll honours context cancellation
  - **Given** a context that is cancelled while the fact is still false
  - **When** `scenario.Poll(ctx, fact)` runs
  - **Then** it returns an error that satisfies `errors.Is(err, context.Canceled)`
  - *Proof*: `in-process`

- **Scenario Outline:** Edge -- OpenBrowser with no usable Chromium fails and does not skip (isolated)
  - **Given** a `browser.go` start setup of `<setup>`
  - **And** the existing `recorder` from `internal/testkit/scenario/scenario_test.go`.
    It embeds the real `testing.TB`, records `Fatal` and `Skip` instead of
    ending the real test, and ends only its own goroutine through
    `runtime.Goexit`. This is the same pattern `recordingTB` uses in
    `internal/testkit/browser/browser_test.go` for
    `TestRequireFailsAndNeverSkipsWithoutABrowser`.
  - **When** the outer test calls
    `rec.run(func() { scenario.OpenBrowser(rec, t.TempDir()); returned = true })`
    (`run` waits for the goroutine to finish)
  - **Then** `rec.Failed()` is true, `rec.Skipped()` is false, and the
    recorded failure message names `<reason>`
  - **And** `returned` is false, which shows the fatal path ended the
    goroutine before the call returned
  - **And** the outer test itself passes, so
    `go test -race -count=1 ./internal/testkit/scenario/...` still exits 0
    while the negative case is proven
  - **Examples:**

    | setup | reason |
    |---|---|
    | `DSH_BROWSER` points at a path that does not exist | `browser/unavailable` (`ReasonUnavailable`) |
    | stub built by `dshbin.Program`, `DSH_STUBBROWSER_VERSION` below the floor | `browser/too-old` (`ReasonTooOld`) |
    | stub at the floor version with `DSH_STUBBROWSER_HANG=1` | `ReasonStartTimeout` |
  - *Proof*: `in-process` (row 1); `service:stub-browser` and
    `service:dsh-build` (rows 2 and 3)

- **Scenario:** Edge -- a Chromium that hangs on start is stopped by the preflight, not leaked
  - **Given** the `ReasonStartTimeout` row above, where the stub runs with
    `DSH_STUBBROWSER_HANG=1`
  - **And** the actual release path, which is the preflight, not the
    browser session. `scenario.OpenBrowser` calls `browser.Require`
    first. `Require` calls `Probe.Preflight`, and `Preflight` calls
    `startHeadless` (`internal/testkit/browser/preflight.go`). So the
    hanging stub fails there, and `browser.New` never runs.
    `startHeadless` does three things:
    - it starts the stub through `chromedp.NewExecAllocator` on a
      throwaway profile from `os.MkdirTemp("", "dsh-preflight-")`.
      It does not use `world/subprocess` or the `profileDir` that
      `OpenBrowser` was given;
    - it bounds the start with `context.WithTimeout(parent, StartTimeout)`;
    - on return it runs its deferred `bcancel`, `acancel`, `cancel` and
      `os.RemoveAll(profile)`. In the pinned chromedp v0.24.0,
      `acancel` is `cancelWait`: it cancels the allocator context, which
      kills the child, and then calls `Allocator.Wait()`. That waits for
      the allocator goroutine, which waits on `cmd.Wait()`. So the stub
      is killed and reaped before `Require` reports
      `browser/start-timeout`.
  - **And** only facilities that `architecture.md` invariant I-7 already
    authorizes are used:
    - the new test file `internal/testkit/scenario/browser_test.go`,
      which I-7 names for S6;
    - the existing stub `internal/testkit/browser/testdata/stubbrowser`,
      **unchanged**. I-7 does not list it, so no stage edits it;
    - the existing `recorder`.
  - **When** the outer test starts a clock, then calls
    `rec.run(func() { scenario.OpenBrowser(rec, t.TempDir()); returned = true })`
  - **Then** `rec.Failed()` is true, the recorded message names
    `browser/start-timeout`, and `returned` is false
  - **And** `rec.run` returns within `browser.StartTimeout` plus 1s, the
    same 11s bound that `TestPreflightVersionFloorAndStartTimeout`
    already uses. This is the observable release signal. `Require`
    cannot report until `startHeadless` has run its deferred `acancel`.
    In the pinned chromedp v0.24.0, `acancel` is `cancelWait`: it
    cancels the allocator, which kills the stub, and then blocks in
    `Allocator.Wait()` until the allocator goroutine has returned from
    `cmd.Wait()`. So a bounded return means the stub was killed and
    reaped. A stub that was never reaped would leave `rec.run` blocked,
    and the test fails on the bound instead of passing.
  - **And** the outer test still passes, under
    `go test -race -count=1 ./internal/testkit/scenario/...`
  - **And** a diff check keeps that chain intact:
    - `git diff --quiet <base> -- src/harness/internal/testkit/browser/preflight.go src/harness/internal/testkit/browser/testdata`
      exits 0, so the deferred `acancel` and the stub are untouched;
    - `grep -F 'github.com/chromedp/chromedp v0.24.0' src/harness/go.mod`
      prints one line.
  - **And** nothing here searches a profile directory. The preflight's
    `dsh-preflight-*` profile is removed by `startHeadless` itself, and
    it is not evidence that the process ended.
  - *Proof*: `service:stub-browser`, `service:dsh-build` (the bounded
    return); `golden` (the diff and `go.mod` check)

- **Scenario:** Edge -- per-process exit signal for the hung stub (pending scope approval; not Stage 3.1 acceptance)
  - **Given** a stub that reports its own process identity to the test,
    for example an opt-in `DSH_STUBBROWSER_EXITSIGNAL=<addr>` under which
    the stub dials a `127.0.0.1:0` listener owned by the test, writes
    `pid <n>`, and then hangs holding the connection
  - **When** the hang row of the outline runs with that variable set
  - **Then** the test reads `pid <n>` with `n > 0`, and its next `Read`
    returns `io.EOF` or a reset within 5s, because the OS closes the
    socket only when the process ends. A read deadline instead fails
    with "stub pid <n> still running".
  - *Status*: pending. This scenario needs a change to
    `internal/testkit/browser/testdata/stubbrowser/main.go`. That file
    is outside `architecture.md` I-7 and outside
    `implementation-plan.md` Stage 3.1. This document does not authorize
    the change and does not make it a step of any stage. The scenario
    becomes acceptance only if the operator answers
    `stub-exit-signal-scope` with approval and the sibling docs add the
    fixture to S6. Until then, the bounded-return scenario above is the
    acceptance proof.
  - *Proof*: `service:stub-browser` once approved; none until then
- **Scenario:** OpenBrowser registers its release on the success path (fixture pending)
  - **Given** a browser that completes a DevTools session
  - **When** a sub-test calls `scenario.OpenBrowser(t, t.TempDir())`,
    evaluates `scenario.Eval[string](b, "1+1")`, and then ends
  - **Then** the browser process has exited, and the facade's `t.Cleanup`
    waited for it
  - *Status*: this scenario is not a Stage 3.1 acceptance item yet. The
    current `internal/testkit/browser/testdata/stubbrowser/main.go`
    implements no DevTools session: it only prints a version, hangs, or
    exits 1. So the scenario cannot pass in the gate until the upstream
    sibling docs approve one of two things:
    - a stub that answers the DevTools pipe, or
    - a revised proof contract.

    Until then, two things stand in for it:
    - the isolated failure rows above, plus the hang-path release
      scenario;
    - a diff review showing `OpenBrowser` calls `t.Cleanup` with the
      browser's `Close`.

    No lane or real-Chromium run is promoted to acceptance (pin 2).
  - *Proof*: `service:stub-browser` once the fixture exists; until then
    `golden` (diff review)

- **Scenario:** R2 assets tests become in-package and are no longer treated as foreign imports
  - **Given** `internal/ui/assets/release_test.go` and `testhook_test.go`,
    changed to `package assets` with the self-import removed
  - **When** the vettool runs with `-tags=` and `-tags=replay,scenario,bench`
  - **Then** they report no DH-D-UTIL-8 finding
  - **And** `go test -race -tags=testhook -run '^$' ./internal/ui/assets/...`
    exits 0
  - **And** the `//go:build` lines are byte-identical to the base
  - *Proof*: `service:go-toolchain`

- **Scenario:** R1 files use the facade
  - **Given** `internal/ui/nav/nav_scenario_test.go`,
    `internal/testkit/scenarios/ui_kit_scenario_test.go` and
    `internal/testkit/scenarios/s19_walks_scenario_test.go`
  - **When** QA reads their import blocks
  - **Then** none of them imports `internal/testkit/browser`
  - **And** they use `scenario.OpenBrowser`, `scenario.Eval` and
    `*scenario.Browser`
  - **And** the sleeps in `s19_walks_scenario_test.go` are `scenario.Until`
    calls
  - **And** its goroutine at line 351 has a waiting `t.Cleanup`
  - *Proof*: `service:go-toolchain` plus `golden`

- **Scenario:** human2-classify verdicts match the contract table
  - **Given** each row of the `human2_contract_test.go` table, written to a
    body file under `t.TempDir()`
  - **When** the verb's `run` is called with `--status` and `--body-file`
  - **Then** the printed JSON `status`, `code` and `detail` equal what
    `ClassifyHuman2Answer` returns
  - **And** `lang` is `en` and the exit code is 0
  - *Proof*: `service:tempdir` (`-tags=testhook,e2e -race`)

- **Scenario:** Edge -- human2-classify rejects bad input
  - **Given** a missing `--status`, a non-integer status, or a
    `--body-file` that does not exist
  - **When** the verb's `run` is called
  - **Then** it exits 2, writes a message to stderr, and prints nothing to
    stdout
  - *Proof*: `service:tempdir`

- **Scenario:** The human-grant rig drives the built driver
  - **Given** `internal/testkit/scenarios/human_grant_rig_test.go`
  - **When** QA reads its imports
  - **Then** it does not import `internal/testkit/scenariodriver`
  - **And** it builds `./internal/testkit/scenariodriver/cmd/dsh-scenario-driver`
    with tags `testhook`, `e2e` once, through `launcher.Build`
  - **And** every `.Code`, `.Status` and `.Detail` assertion is unchanged
  - **And** `Accepted()` keeps the rule `200 <= status < 300`
  - *Proof*: `service:go-toolchain` plus `golden`

- **Scenario:** Non-R3 scenario files release listeners and goroutines through references
  - **Given** the listener sites in `api_admission_scenario_test.go` (174,
    184), `host_signin_scenario_test.go` (216) and
    `storage_workspace_scenario_test.go` (425), and the goroutine at
    `storage_workspace_scenario_test.go:442`
  - **When** the vettool runs with `-tags=replay,scenario,bench`
  - **Then** it reports no QG-5 finding in these files
  - **And** no file imports `internal/testkit/procwait` or
    `internal/testkit/clock` directly (invariant I-5)
  - *Proof*: `service:go-toolchain`

- **Scenario:** The facade adds no import cycle
  - **When** `go vet -tags=replay,scenario,bench ./...` and the scenario-tag
    compile proof run from `src/harness`
  - **Then** both exit 0, with no `import cycle not allowed`
  - *Proof*: `service:go-toolchain`

- **Scenario:** No scenarioimport directive is added in Stage 3.1
  - **Given** `exceptionsBefore` with `scenarioimport 41`
  - **When** the gate prints `exceptions:` on the stage head
  - **Then** the whole line equals `exceptionsBefore`
  - **And** the guard grep finds no added `//lint:ignore`
  - *Proof*: `golden`

#### Stage 3.2: Scenario sleeps and releases in R3 files

- **Scenario:** The R3 files have no sleeps or unreleased starts
  - **Given** the stage head rebased on current main
  - **When** the vettool runs with `-tags=` and `-tags=replay,scenario,bench`
  - **Then** they report no QG-4 or QG-5 finding in any of the 12 R3 files
  - **And** this holds in particular for
    `internal/testkit/web/lane_test.go` (3 sleeps),
    `internal/ui/composer/composer_scenario_test.go` (5),
    `internal/ui/gallery/gallery_scenario_test.go`,
    `internal/ui/menu/widgets_scenario_test.go`,
    `internal/ui/shell/{island,stream}_scenario_test.go`, and the listener
    at `internal/testkit/scenarios/render_hostile_scenario_test.go:91`
  - *Proof*: `service:go-toolchain`

- **Scenario:** No R3 file gains a scenario import
  - **Given** the per-file `scenarioimport` counts recorded at stage start
  - **When** the census is repeated on the stage head
  - **Then** each R3 file's count is no higher than at the start
  - **And** no non-R3 file has a `scenarioimport` finding
  - **And** the only new import in any R3 file is `internal/testkit/scenario`
  - *Proof*: `service:go-toolchain`

- **Scenario:** Edge -- lane_test.go avoids a facade cycle
  - **Given** `internal/testkit/web/lane_test.go` (in-package `web`)
  - **When** the implementer checks whether `internal/testkit/scenario`
    imports `internal/testkit/web`, directly or transitively
  - **Then** if it does not, the sleeps become `scenario.Until` or
    `scenario.Poll`
  - **And** if it does, they become an explicit channel or a `select`
    against a timer
  - **And** in either case `go vet -tags=replay,scenario,bench ./internal/testkit/web/...`
    exits 0
  - *Proof*: `service:go-toolchain`

- **Scenario:** R3 packages build and pass under race
  - **When** the default-tag `-race` run and the scenario-tag compile proof
    run over the six touched packages
  - **Then** both exit 0
  - *Proof*: `service:dsh-build`, `service:sqlite-embedded`,
    `service:loopback-net`, `service:tempdir`, `service:cgo-race`

- **Scenario:** No test, assertion, window or build line is weakened, and the exception line is unchanged
  - **Given** the base commit and the stage head
  - **When** QA diffs the 7 files
  - **Then** no `Test*` function or assertion has been removed
  - **And** no `t.Skip` has been added and no `//go:build` line has changed
  - **And** the Stage Report gives each converted wait with its old and new
    bound
  - **And** the gate's `exceptions:` line equals `exceptionsBefore`
  - *Proof*: `golden`

#### Stage 3.3: Scenario kit import repair in R3 files

- **Scenario:** The R3 files have zero kit-import findings
  - **Given** the stage head rebased on current main
  - **When** the vettool runs with `-tags=`, `-tags=replay,scenario,bench`
    and `-tags=e2e`
  - **Then** no DH-D-UTIL-8 finding in the 12 R3 files names
    `internal/testkit` or any `internal/testkit/*` path. At `8caba586`
    that was 12 findings in 7 files.
  - **And** the remaining product-import findings in those files are no
    more than the stage-start count
  - *Proof*: `service:go-toolchain`

- **Scenario:** scenario.Tree disposes the tree at test end
  - **Given** a sub-test that calls `scenario.Tree(t)` and registers
    `root.Effect("probe", acquire)`, whose `Disposer` closes `disposed`
  - **When** the sub-test returns
  - **Then** a non-blocking receive on `disposed` succeeds in the outer test
  - *Proof*: `in-process` (`internal/testkit/scenario/tree_test.go`)

- **Scenario:** scenario.Home yields an initialized home with a checked cleanup
  - **Given** a sub-test that calls `scenario.Home(t)` and keeps the root it
    returns
  - **When** the sub-test inspects the root and then ends
  - **Then**, during the sub-test, every `home.Layout` directory exists and
    `home.Ensure` passes on the root
  - **And** after the sub-test, `os.Stat(root)` reports `fs.ErrNotExist`
  - *Proof*: `service:tempdir` (`internal/testkit/scenario/home_test.go`)

- **Scenario:** Edge -- scenario.Home honours the caller's TempDir parent
  - **Given** a `testing.TB` wrapper whose `TempDir` returns a fixed parent,
    like the `shortT` wrapper in `lane_test.go`
  - **When** `scenario.Home(wrapper)` runs
  - **Then** the returned root is under that parent
  - *Proof*: `service:tempdir`

- **Scenario Outline:** Each kit import is replaced by its facade equivalent
  - **Given** `<file>`, which imports `<kit>`
  - **When** QA reads the stage head
  - **Then** `<kit>` is no longer imported, and `<facade>` is used in its
    place
  - **Examples:**

    | file | kit | facade |
    |---|---|---|
    | `internal/testkit/web/lane_test.go` | `testkit/temphome`, `testkit/dshbin`, `testkit/browser` | `scenario.Home(short)`, `scenario.BinTagged(t, "testhook")`, `scenario.OpenBrowser` / `scenario.Eval` |
    | `internal/ui/composer/composer_scenario_test.go` | `testkit`, `testkit/browser` | `scenario.Tree(t)`, `scenario.OpenBrowser` |
    | `internal/ui/shell/island_scenario_test.go` | `testkit`, `testkit/browser` | `scenario.Tree(t)`, `scenario.OpenBrowser` |
    | `internal/ui/shell/stream_scenario_test.go` | `testkit`, `testkit/browser` | `scenario.Tree(t)`, `scenario.OpenBrowser` |
    | `internal/ui/dock/layout_scenario_test.go` | `testkit/browser` | `scenario.OpenBrowser` / `scenario.Eval` |
    | `internal/ui/gallery/gallery_scenario_test.go` | `testkit/browser` | `scenario.OpenBrowser` / `scenario.Eval` |
    | `internal/ui/menu/widgets_scenario_test.go` | `testkit/browser` | `scenario.OpenBrowser` / `scenario.Eval` |
  - *Proof*: `service:go-toolchain` plus `golden`

- **Scenario:** Edge -- a browser symbol the facade lacks gets a kit-to-kit delegate
  - **Given** an R3 file that uses a `testkit/browser` symbol not wrapped
    in Stage 3.1
  - **When** the implementer repairs it
  - **Then** a one-line delegate is added in `internal/testkit/scenario/browser.go`
  - **And** `browser_test.go` gains a unit case for it. The case proves the
    delegate by compiling it and, where the symbol can fail before a
    DevTools session exists, by calling it under the isolating `recorder`.
  - **And** the facade imports no product package
  - *Proof*: `service:go-toolchain`; `service:stub-browser` for the
    failure-path case

- **Scenario:** No suppression is added, and the exception line is unchanged
  - **Given** `git diff -U0 <base>` for the stage
  - **When** QA searches the added lines for `//lint:ignore`,
    `//lint:file-ignore` and `//go:build`
  - **Then** none of them is found
  - **And** the gate's `exceptions:` line equals `exceptionsBefore`, with
    `scenarioimport 41`
  - *Proof*: `golden`

- **Scenario:** R3 packages build and pass under race
  - **When** the default-tag `-race` run and the scenario-tag compile proof
    run over the seven touched packages
  - **Then** both exit 0, with no import cycle
  - *Proof*: `service:dsh-build`, `service:sqlite-embedded`,
    `service:loopback-net`, `service:tempdir`, `service:cgo-race`

#### Stage 3.4: Scenario product import repair in R3 files

This stage's code route depends on the operator's answer to
`r3-product-imports-under-pin`, which `implementation-plan.md` raised.
The scenarios below accept any route that pin 1 allows. They check
results, not technique, so they stay valid whatever the answer is.

- **Scenario:** The blocked stage is not claimed
  - **Given** no operator answer to `r3-product-imports-under-pin`
  - **When** QA reviews the story state
  - **Then** no code has been merged under Stage 3.4
  - **And** the Stage 4.1 closeout report lists the open DH-D-UTIL-8
    findings by `file:line` and package, and does not claim Done-when
  - *Proof*: `golden`

- **Scenario:** No R3 file or other file has scenarioimport findings
  - **Given** the stage head rebased on current main after the repair
  - **When** the vettool runs with `-tags=`, `-tags=replay,scenario,bench`
    and `-tags=e2e` from `src/harness`
  - **Then** they report no DH-D-UTIL-8 finding anywhere in `src/harness`
  - **And** this includes
    `internal/testkit/scenarios/{render_hostile_check_test,render_hostile_scenario_test,uiconv_approval_scenario_test,uiconv_check_test,uiconv_toolcards_scenario_test}.go`
  - *Proof*: `service:go-toolchain`

- **Scenario:** No suppression, retag or move
  - **Given** `git diff -M <base>` for the stage
  - **When** QA searches the added lines for `//lint:ignore`,
    `//lint:file-ignore` and `//go:build`, and checks whether any of the
    12 files was renamed or deleted
  - **Then** none of these is found
  - **And** each of the 12 files still has its `scenario` trigger, either
    its build tag or its directory
  - *Proof*: `golden`

- **Scenario:** No assertion is weakened
  - **Given** the base commit and the stage head
  - **When** QA diffs the 12 files
  - **Then** no `Test*` function or assertion has been removed, and no
    `t.Skip` has been added
  - **And** every assertion on rendered DOM, stream events or HTTP
    responses is still present after the rewrite. Where the file now drives
    a built program through `internal/testkit/launcher`, the assertion
    applies to that program's observable output.
  - *Proof*: `golden`

- **Scenario:** Repaired packages pass under race, and the exception line is unchanged
  - **When** the default-tag `-race` run and the scenario-tag compile proof
    run over every package the repair touched
  - **Then** both exit 0
  - **And** the gate's `exceptions:` line equals `exceptionsBefore`, with
    `scenarioimport 41`
  - *Proof*: `service:dsh-build`, `service:sqlite-embedded`,
    `service:loopback-net`, `service:tempdir`, `service:cgo-race`, `golden`

---

# Phase 4: Story closeout

Stage 4.1 (S9). It sweeps up any finding that no earlier slice matched,
then runs the story's Done-when check on the final merged commit. After
that check passes, the operator retries harness:DSH-M4 stage 2.5. The
retry itself is outside this story.

### Setup
- **Type**: inline
- **Local**: Use a Windows workstation, because the acceptance census
  must compile the `_windows.go` files. Use the pinned toolchain and a C
  compiler.
  1. Check out the story's final merged commit on `main`.
  2. Run the census.
  3. Run `gofmt -l src/go src/sdk src/harness`.
  4. Run `GOWORK=off go -C tools/harness-gate run . --root ../.. --through vet`.
  5. Run `CGO_ENABLED=1 GOWORK=off go test -race -count=1 <union of touched packages>`
     from each module, taking the union from all Stage Reports.

  For the advisory cross-OS census, repeat the vettool runs with
  `GOOS=linux` and `GOOS=darwin`. That census is not acceptance.
- **CI runner**: GitHub-hosted `windows-latest` and `ubuntu-latest`. The
  `gofmt-vet` job of `.github/workflows/ci.yml` runs
  `harness-gate --through vet` and should turn green on the final commit.
  CI is a mirror only. Acceptance is the worktree run (pin 2).
- **Secrets**: none.
- **Pre-test bootstrap**: `GOWORK=off go -C tools/harness-gate build -o "$OUT/hg.exe" .`
  Then `go mod download` in each module.
- **Gate provisioning**: This phase has no connection env-var. The `-race`
  union uses the same in-process resources the earlier phases listed:
  - `modernc.org/sqlite` under `t.TempDir()`
  - `127.0.0.1:0` listeners
  - `dshbin` builds from the checkout
  - the stub Chromium
  - self re-exec

  The register is in `architecture.md` sec. 9.1.1. No Docker is needed,
  and no required scenario skips.

### Scenarios

**Feature:** On the story's final merged commit, main passes gate 2, and
the exception ledger has grown only by reasoned `unsafe` directives.

- **Scenario:** The residual sweep routes any leftover finding
  - **Given** current main after the last of Stages 1.1 to 3.4 has merged
  - **When** the census finds a finding that no earlier predicate matched,
    for example in a package added to main during the story
  - **Then** the finding is fixed by its rule family's pattern in one PR of
    at most about 20 files: synctest, signal or poll; a waiting
    `t.Cleanup`; `FormAs`, a typed holder or comma-ok; an `unsafe`
    directive naming the Windows API; `world/subprocess`; or the facade or
    an in-package test
  - **And** if a new scenario file needs a product import, that becomes an
    operator question and is not suppressed
  - *Proof*: `service:go-toolchain`

- **Scenario:** Edge -- the sweep finds nothing and changes no code
  - **Given** the census on current main reports zero findings
  - **When** Stage 4.1 runs
  - **Then** no code PR is opened
  - **And** the closeout report is posted on the last merged stage PR
  - *Proof*: `service:go-toolchain`

- **Scenario:** The advisory cross-OS census is recorded but is not acceptance
  - **Given** vettool runs with `GOOS=linux` and `GOOS=darwin` from the
    Windows worktree
  - **When** they report a finding in a `_linux.go` or `_darwin.go` file
  - **Then** the finding is fixed by the same patterns
  - **And** a package that does not type-check for a foreign `GOOS` is
    recorded as "not analysable here"
  - **And** neither result blocks acceptance
  - *Proof*: `service:go-toolchain` (advisory)

- **Scenario:** All 18 runs exit 0 on the final commit
  - **Given** the story's final merged commit on main
  - **When** `hg.exe` is built from it and the 18 census runs execute from
    `src/go`, `src/sdk` and `src/harness`
  - **Then** every one of the 18 runs exits 0
  - *Proof*: `service:go-toolchain`

- **Scenario:** The full gate passes gate 1 and gate 2
  - **Given** the final merged commit
  - **When** `harness-gate --through vet` runs
  - **Then** gofmt prints no file, the vet gate exits 0, and the gate
    prints its `exceptions:` line
  - *Proof*: `service:go-toolchain`

- **Scenario:** The final exception total is within the allowance
  - **Given** the baseline
    `exceptions: 101 (SA1019 1, SA2001 1, U1000 1, cleanup 2, errdiscard 1, onespawn 1, scenarioimport 41, typeassert 53)`
  - **When** the final commit's `exceptions:` line is compared with it
  - **Then** it reads `exceptions: 103 (SA1019 1, SA2001 1, U1000 1, cleanup 2, errdiscard 1, onespawn 1, scenarioimport 41, typeassert 55)`,
    plus one `typeassert` for each extra reasoned `unsafe` directive listed
    in a Stage Report
  - **And** no other bucket differs from the baseline
  - *Proof*: `golden`

- **Scenario:** Edge -- the exception total grew for a reason other than unsafe
  - **Given** the final line shows `scenarioimport` above 41, or
    `typeassert` above 55 plus the listed extras
  - **When** QA evaluates Done-when
  - **Then** Done-when is not met
  - **And** the extra directive is traced to its stage PR and reverted in
    favour of a code fix
  - *Proof*: `golden`

- **Scenario:** Touched packages pass under race on the final commit
  - **Given** the union of touched packages from all Stage Reports
  - **When** `go test -race -count=1` runs over that set on the final commit
  - **And** this includes any package whose earlier `-race` run predates a
    later merge into it
  - **Then** every package passes
  - *Proof*: `service:dsh-build`, `service:sqlite-embedded`,
    `service:loopback-net`, `service:tempdir`, `service:stub-browser`,
    `service:self-reexec`, `service:cgo-race`

- **Scenario:** The gate and evidence records are untouched across the story
  - **Given** commit `8caba586` and the final commit
  - **When** `git diff --quiet 8caba586 -- tools/harness-gate` and
    `git diff --name-only 8caba586` run
  - **Then** the first exits 0
  - **And** the second lists no `docs/stories/harness-DSH-*/evidence/` path,
    no `closure.md`, no built-through marker, and no `impl.md`
  - **And** no baseline or exemption file was added anywhere
  - *Proof*: `golden`

- **Scenario:** The closeout hands off to DSH-M4
  - **Given** every scenario above in this phase passes
  - **When** the closeout report is posted
  - **Then** it states that main is ready for the harness:DSH-M4 stage 2.5
    retry
  - **And** it does not run or claim lanes, guarded runs, S17 or S18
  - *Proof*: `golden`
