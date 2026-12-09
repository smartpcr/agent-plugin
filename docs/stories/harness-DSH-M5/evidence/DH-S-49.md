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

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## Evidence record (impl.md sec. 7.3)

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
commit (a), so these are the checks of the stage's three scenarios plus the gate's first two gates
(`gofmt`, `vet`) that Forge's per-push build gate runs; the full gate on both lanes is the P-1 run on
commit (b), recorded under `docs/stories/harness-DSH-M1/evidence/runs/` by commit (c).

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

### Results

All of the above exit 0: the pin names a revision on the base branch (M, through the peeled tag),
a `GOWORK=off` release build resolves the pinned module from `go.mod` and `go.sum` alone, `tidy`
leaves both files unchanged, and the pinned module carries the S49 API (`Context.OnFiber`).

## ClosureRecord
