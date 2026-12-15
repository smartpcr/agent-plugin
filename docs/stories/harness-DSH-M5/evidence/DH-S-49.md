# DH-S-49 evidence

Closure status: open

Evidence record of [impl.md DH-S-49](../../../harness/impl.md#dh-s-49), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2: no step is built and no scenario has run; the only record below is the RM-1 harness pin of implementation-plan Stage 2.6 (P-9). Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 49.1 | DH-D-CORDIS-6 |  |  |
| 49.2 | DH-D-CORDIS-11 |  |  |
| 49.3 | DH-D-LOADER-9 |  |  |
| 49.4 | DH-D-LOADER-14 |  |  |
| 49.5 | DH-D-FS-8 |  |  |
| 49.6 | DH-D-CONTEXT-10 |  |  |
| 49.7 | DH-D-STORAGE-10 |  |  |
| 49.8 | DH-D-SANDBOX-10 |  |  |
| 49.9 | DH-D-CONTEXT-11 |  |  |
| 49.10 | DH-D-CONTEXT-12 |  |  |
| 49.11 | DH-D-CONNECT-10 |  |  |
| 49.12 | DH-D-CONNECT-11 |  |  |
| 49.13 | DH-D-MEDIA-7 |  |  |
| 49.14 | DH-D-SDK-11 |  |  |
| 49.15 | DH-D-EXT-9 |  |  |

## Scenarios

A `later` row is authored by this stage and runs at its DH-S-58 step; its result is recorded in [DH-S-58.md](DH-S-58.md).

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-CONTEXT-6 | 58.19 | -- | later |  |  | pending |  |  |  |
| DH-E-CONNECT-8 | 58.19 | -- | later |  |  | pending |  |  |  |
| DH-E-MEDIA-6 | 58.19 | -- | later |  |  | pending |  |  |  |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |

## Evidence record, RM-1 (impl.md sec. 7.3)

### RM-1: harness pin of the M5 cordis release

The four S49 changes to `src/go` (49.1..49.4: DH-D-CORDIS-6, -11, DH-D-LOADER-9, -14) are one
tagged change of that module, made first (tech-spec RM-1; implementation-plan P-9). The Steps rows
above stay unticked: their deliverables close with their own stages' records, not with the pin.

- **Commit M:** `4bac1bb7c676d6642b539af8a3f760f730b077ef`, the squash commit of Stage 2.1's
  PR #644 ("[impl] Fiber Subscriptions Accessors and Loader Merge (#644)"), an ancestor of
  `origin/main`.
- **Tag:** `src/go/v0.1.5`, annotated (tag object `a462e872c35c1cd1c7bc131eae837e0456b88602`,
  message "Go module v0.1.5"), already on origin when Stage 2.6 started, so the stage only checked
  it and neither created nor pushed a tag:

```text
$ git fetch origin "+refs/tags/src/go/v0.1.5:refs/tags/src/go/v0.1.5"
$ git rev-parse --verify --quiet "refs/tags/src/go/v0.1.5^{commit}"
4bac1bb7c676d6642b539af8a3f760f730b077ef
$ git ls-remote --tags origin 'src/go/v0.1.5*'
a462e872c35c1cd1c7bc131eae837e0456b88602	refs/tags/src/go/v0.1.5
4bac1bb7c676d6642b539af8a3f760f730b077ef	refs/tags/src/go/v0.1.5^{}
```

- **Re-pin, commit (a):** `0af8396c6e3ec2fd1af1116ae7686fb7ee003307`, which changes only
  `src/harness/go.mod` and `src/harness/go.sum` (`GOWORK=off go -C src/harness get
  github.com/smartpcr/agent-plugin/src/go@v0.1.5`, then `GOWORK=off go -C src/harness mod tidy`).
  The pin keeps its comment, no `replace` is added, and it replaces the pseudo-version
  `v0.1.5-0.20261203113005-95e86469926c`. The resulting lines:

```text
src/harness/go.mod:  github.com/smartpcr/agent-plugin/src/go v0.1.5
src/harness/go.sum:  github.com/smartpcr/agent-plugin/src/go v0.1.5 h1:M2oq7VfV/tC37n2Hgr9fNduWQGrXsbk7/J/56KFVdQk=
src/harness/go.sum:  github.com/smartpcr/agent-plugin/src/go v0.1.5/go.mod h1:ZDOTK32XUqH6d5cR5VIuaLgc/FyssscZAswpGp7Z6Dc=
```

### Exact tests and commands

Pre-merge gate run on commit (a), 2026-12-09, on a fresh detached worktree of
`0af8396c6e3ec2fd1af1116ae7686fb7ee003307` (Windows host, `go version go1.27.4 windows/amd64`,
`GOWORK=off`). The hosted `ci` workflow runs on `pull_request` only, and the branch had no PR at
commit (a). The pre-merge gate has two parts: the build gate (the gate's first two gates, `gofmt`
and `vet`) and the test gate (`go test -count=1 -timeout 30m -skip
'^(TestBudgetDirSourceFirstMatches|TestStageFailureBeforeReadyReprobesOnce|TestRepositoryPassesEveryGate)$' ./...`
in `src/harness`). Neither is a full gate pass; that is the P-1 lane run, recorded under
`docs/stories/harness-DSH-M1/evidence/runs/` by commit (c).

Build gate and the stage's three scenarios on commit (a):

```text
$ GOWORK=off go -C tools/harness-gate test -count=1 -v -run TestPinsResolveToCommittedModules ./modcheck
=== RUN   TestPinsResolveToCommittedModules
--- PASS: TestPinsResolveToCommittedModules (0.68s)
PASS
ok  	github.com/smartpcr/agent-plugin/tools/harness-gate/modcheck	0.797s
$ GOWORK=off go -C src/harness list -m github.com/smartpcr/agent-plugin/src/go
github.com/smartpcr/agent-plugin/src/go v0.1.5
$ GOWORK=off go -C src/harness mod tidy -diff
(no output, exit 0)
$ GOWORK=off go -C src/harness mod verify
all modules verified
$ GOWORK=off go -C src/harness build ./...
(exit 0)
$ GOWORK=off go -C src/harness doc github.com/smartpcr/agent-plugin/src/go/cordis Context.OnFiber
package cordis // import "github.com/smartpcr/agent-plugin/src/go/cordis"

func (c *Context) OnFiber(fn func(fiber *Fiber)) (*EffectHandle, error)
    OnFiber subscribes fn to fibers of the tree being created and disposed,
    ...
$ GOWORK=off go -C tools/harness-gate run . --root ../.. --through vet
harness-gate: PASS gofmt (5.506s)
...
vet baseline: 0 new, 181 known (tools/harness-gate/vet-baseline.txt), 13 fixed and removable
harness-gate: PASS vet (9m27.671s)
harness-gate: PASSED all 2 gates
harness-gate: --through vet ran 2 of 14 gates; this is not a full gate pass
(exit 0)
```

Test gate. Forge's per-push test gate ran twice (2026-12-09, Windows) on the branch tree of
`b1a3b6deb7bddea5667a18e10d4e5a67928c25e5` (commit (a) plus a clean merge of `main` at
`a9935f59`). Both runs exit 1. The failing package results:

```text
run 1: FAIL src/harness/tools/catalog                      TestCataloguesEqualCommittedFiles, TestRunWritesTheCataloguesIntoOut
       FAIL src/harness/internal/session/store/allevents    TestInventory
       FAIL src/harness/internal/session/store/sqlite       TestBudgetStoreAppend (open p95 over its 250ms budget)
       FAIL src/harness/internal/testkit/browser            TestPreflightVersionFloorAndStartTimeout
       FAIL src/harness/internal/world/shellexec/tools      TestPersistentInterruptKeepsEarlierOutput
run 2: FAIL src/harness/tools/catalog                      TestCataloguesEqualCommittedFiles, TestRunWritesTheCataloguesIntoOut
       FAIL src/harness/internal/session/store/allevents    TestInventory
       FAIL src/harness/internal/session/store/sqlite       TestBudgetStoreAppend
       FAIL src/harness/internal/ui/preview                 TestSwitchingPreviewsFollowsOnlyTheShownFile
       FAIL src/harness/internal/util/fsx                   TestReplaceNeverExposesPartialFile
       FAIL src/harness/internal/world/shellexec/tools      TestPersistentInterruptKeepsEarlierOutput
```

The same command on commit (a) itself, run only on those seven packages, on a detached worktree of
`0af8396c`:

```text
FAIL src/harness/tools/catalog                    TestCataloguesEqualCommittedFiles, TestRunWritesTheCataloguesIntoOut
FAIL src/harness/internal/session/store/allevents TestInventory
ok   src/harness/internal/session/store/sqlite
FAIL src/harness/internal/ui/preview              TestALightPreviewRedrawsWhenItsFileChanges
ok   src/harness/internal/util/fsx
FAIL src/harness/internal/world/shellexec/tools   TestPersistentInterruptKeepsEarlierOutput, TestPersistentFailedResetIsNotReused
ok   src/harness/internal/testkit/browser
```

Attribution, checked against `origin/main` at `cc3363ae` (which still pins
`v0.1.5-0.20261203113005-95e86469926c`) on a detached worktree:

- `tools/catalog` and `allevents` fail the same way on `main`. They are deterministic. #655 added the
  `context.tmux` component without regenerating `docs/reference/configuration.md` and
  `services.md` (`go -C src/harness generate ./tools/catalog` on `main` adds the `context.tmux`
  section and row). `persisted.notes` has no line for `approval/asked` v2, `browser/state` v1 and
  `grant/created` v1.
- `ui/preview` fails on `main` too (`TestSwitchingPreviewsFollowsOnlyTheShownFile`). It is the Windows
  redraw-timing flake named in P-33.
- `shellexec/tools`: `go test -count=3 -run '^TestPersistent'` passes 3 of 3 on commit (a) and on
  `main` alike, run alone. Its failures come only under the load of a parallel run.
- `sqlite` (`TestBudgetStoreAppend`, the named Windows timing flake), `fsx` and `testkit/browser`
  pass on commit (a).

None of the seven package directories holds a file of this stage's diff (`src/harness/go.mod`,
`src/harness/go.sum`, this record).

### Gate run on the merged head (P-40 (2))

Stage 1.4 ("Main Catalogue and Persisted Notes Repair", squash `b5ac8439`, #680) repairs `main`'s
`tools/catalog` and `allevents` failures (P-40 (1)). Forge's merger brought it into this branch with
its clean merge of `origin/main` at `0ae247097a05a344853cc3a89de9717be9196940`, giving the merged head
`6aa343b38d9e10ef6e43e1ee42928d021470489e`. That merge came after the earlier commit (b)
(`b1a3b6de`, then `ff3d6c97`), so this record is the new commit (b) on that head, touching this file
only (P-40 (2)). The checks below ran on 2026-12-13 in the stage worktree at that head (Windows host,
`go version go1.27.4 windows/amd64`, `GOWORK=off`):

```text
$ git merge-base --is-ancestor b5ac8439 HEAD          (exit 0: the head holds Stage 1.4's squash)
$ git merge-base --is-ancestor origin/main HEAD       (exit 0)
$ git merge-tree --write-tree --name-only origin/main HEAD
c6f9515e108572c08b6aca1889ba384c17e52066             (exit 0: no conflict, P-38 (2))
$ GOWORK=off go -C tools/harness-gate test -count=1 -v -run TestPinsResolveToCommittedModules ./modcheck
--- PASS: TestPinsResolveToCommittedModules (0.74s)
ok  	github.com/smartpcr/agent-plugin/tools/harness-gate/modcheck	0.829s
$ GOWORK=off go -C src/harness list -m github.com/smartpcr/agent-plugin/src/go
github.com/smartpcr/agent-plugin/src/go v0.1.5
$ GOWORK=off go -C src/harness mod tidy -diff
(no output, exit 0)
$ GOWORK=off go -C src/harness mod verify
all modules verified
$ GOWORK=off go -C src/harness build ./...
(exit 0)
$ GOWORK=off go -C src/harness doc github.com/smartpcr/agent-plugin/src/go/cordis Context.OnFiber
func (c *Context) OnFiber(fn func(fiber *Fiber)) (*EffectHandle, error)
$ GOWORK=off go -C src/harness test -count=1 -timeout 30m -skip '^(TestBudget|TestStageFailureBeforeReadyReprobesOnce$|TestRepositoryPassesEveryGate$)' \
    ./tools/catalog ./internal/session/store/allevents ./internal/session/store/sqlite ./internal/ui/preview \
    ./internal/util/fsx ./internal/world/shellexec/tools ./internal/testkit/browser
ok  	github.com/smartpcr/agent-plugin/src/harness/tools/catalog	20.064s
ok  	github.com/smartpcr/agent-plugin/src/harness/internal/session/store/allevents	6.392s
ok  	github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite	85.603s
ok  	github.com/smartpcr/agent-plugin/src/harness/internal/ui/preview	28.386s
ok  	github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx	56.591s
ok  	github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools	206.613s
ok  	github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser	35.761s
(exit 0)
```

The test command is Forge's per-push test gate (its current `-skip`), limited to the seven packages
that failed on the earlier heads. Forge's per-push build gate (`--through vet`) and test gate over
`./...` run on this commit after it is pushed. Every gate on both lanes is the P-1 run on this
commit, recorded under `docs/stories/harness-DSH-M1/evidence/runs/` by commit (c).

### Results

- Commit (a) and the merged head: the three scenario commands exit 0. The pin names a revision on
  the base branch (M, through the peeled tag). A `GOWORK=off` release build resolves the pinned
  module from `go.mod` and `go.sum` alone, `tidy` leaves both files unchanged, and the pinned module
  carries the S49 API (`Context.OnFiber`). The build gate passed on commit (a).
- Test gate on the pre-repair heads (commit (a), `b1a3b6de`): exit 1. The deterministic failures
  (`tools/catalog`, `allevents`) were `main`'s, without this stage's pin. The others were timing
  failures that passed on commit (a) or on `main`. The re-pin caused none of them.
- On the merged head, which holds Stage 1.4's repair, all seven of those packages pass.

### Open items

- Commit (c): one P-1 run each of `win.ps1` and `wsl.sh` (both with `--keep-going`, P-45) on this
  commit (b), under `harness-gate lanerun` and the lane lock (P-44 (3)), judged under P-1, P-33,
  P-44 and P-45.

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## ClosureRecord
