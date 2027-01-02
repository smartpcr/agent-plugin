# DH-S-49 evidence

Closure status: open

Evidence record of [impl.md DH-S-49](../../../harness/impl.md#dh-s-49), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2: no step is built and no scenario has run. Two run sections follow, and neither is closure evidence. "Evidence record, RM-1" is the harness pin of implementation-plan Stage 2.6 (P-9), on its own commits. "Evidence record (impl.md sec. 7.3)" holds this S49 code stage's own lane runs (`b9cc089b`, `e4485580`, all superseded); it is unrelated to the pin. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 49.1 | DH-D-CORDIS-6 | 4bac1bb7c676d6642b539af8a3f760f730b077ef |  |
| 49.2 | DH-D-CORDIS-11 | 4bac1bb7c676d6642b539af8a3f760f730b077ef |  |
| 49.3 | DH-D-LOADER-9 | 4bac1bb7c676d6642b539af8a3f760f730b077ef |  |
| 49.4 | DH-D-LOADER-14 | 4bac1bb7c676d6642b539af8a3f760f730b077ef |  |
| 49.5 | DH-D-FS-8 | 72e7538a9f6570fdbf96730a39f2ce8b46b5af99 | Branch commits (Stage 2.2, unmerged; the Commit column takes the merge commit): 9529203c (forge iter 1), viewDir fix 945a611c. `str_replace_editor`, default off; DH-T-FS editor tests in `world/fs/tools/editor_test.go` |
| 49.6 | DH-D-CONTEXT-10 | 72e7538a9f6570fdbf96730a39f2ce8b46b5af99 | Branch commits (Stage 2.2, unmerged): 945a611c (forge iter 2); boot item and fixes forge iter 4. `context/compact/recall`: `history_read`, `history_search`; DH-T-CONTEXT-24; mounted by the `compact.recall` preset child (optional.yml row), exercised through a release `dsh` in `TestReleaseRecallToolsMountInThePreset` |
| 49.7 | DH-D-STORAGE-10 | 72e7538a9f6570fdbf96730a39f2ce8b46b5af99 | Branch commits (Stage 2.2, unmerged): 357c4dfc (forge iter 3); request path forge iter 4; read-back retry forge iter 5. `storage/attachments/quarantine`: `Resolve`, `Quarantine`, `Recover`, `Sweep`, `attachment/quarantined` (rewrite to placeholder) and `attachment/recovered`; DH-T-STORAGE-22; `storage.attachments` raises `llm/attachment-unreadable` when a request image cannot be copied and its `agent.AttemptFailed` listener quarantines and retries once per step, also when the reread succeeds and nothing is quarantined (`TestReleaseDeletedAttachmentIsQuarantined`, `TestAttachmentRepairRetriesAReadThatRecovers`). Forge iter 12: `blob.Store.Stat` sizes a message's reference and keeps absence apart from a failed metadata read (`attachment/read-failed`, retried once) in `OpenRef` and `CopyRequestImages` (`TestStatTellsAbsenceFromAFailedRead`, `TestFailedMetadataReadIsRetriedNotQuarantined`) |
| 49.8 | DH-D-SANDBOX-10 | c875c510e88f6b53e625ca23d7f895387ec32026 |  |
| 49.9 | DH-D-CONTEXT-11 | c875c510e88f6b53e625ca23d7f895387ec32026 |  |
| 49.10 | DH-D-CONTEXT-12 | 72e7538a9f6570fdbf96730a39f2ce8b46b5af99 | Branch commit (Stage 2.2, unmerged): 945a611c (forge iter 2). `sessionref.BodyMatches` feeding `@` completions below title matches; DH-T-CONTEXT-26. Forge iter 11: it follows the search's pages, so sessions the caller skips never hide a later eligible match (`TestBodyMatchesFollowPagesPastSkippedSessions`) |
| 49.11 | DH-D-CONNECT-10 | c875c510e88f6b53e625ca23d7f895387ec32026 |  |
| 49.12 | DH-D-CONNECT-11 | b3b6c71c57bf9241b2bcc4c468b8ccf44639bbdb | Two-lane proof of the integrated code: Stage 3.13's lane records of its E, which holds `b3b6c71c` (P-128 (4), option A); Stage 2.7's PR names attempt 1 on G. Stage 3.13's lanes ended with no qualifying record; the proof is now Stage 3.8's two lane records (P-258 (2)). |
| 49.13 | DH-D-MEDIA-7 | b3b6c71c57bf9241b2bcc4c468b8ccf44639bbdb | Two-lane proof of the integrated code: Stage 3.13's lane records of its E, which holds `b3b6c71c` (P-128 (4), option A); Stage 2.7's PR names attempt 1 on G. Stage 3.13's lanes ended with no qualifying record; the proof is now Stage 3.8's two lane records (P-258 (2)). |
| 49.14 | DH-D-SDK-11 | b3b6c71c57bf9241b2bcc4c468b8ccf44639bbdb | Two-lane proof of the integrated code: Stage 3.13's lane records of its E, which holds `b3b6c71c` (P-128 (4), option A); Stage 2.7's PR names attempt 1 on G. Stage 3.13's lanes ended with no qualifying record; the proof is now Stage 3.8's two lane records (P-258 (2)). |
| 49.15 | DH-D-EXT-9 | 1ce716f2e7e24307807c418a02f29929d53d40d0 |  |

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
| 49.7 | Delete an attachment file under a scratch home; the session continues with a placeholder | Seen, Windows: `dsh.exe` built from the tree with `go build ./cmd/dsh`, scratch home `%TEMP%\dsh-quarantine-manual\home`, keyless `llm.replay` layer adding `storage.attachments`. Run 1: `dsh --home ... --layer r1\layer.yml headless --json --attach photo.png "describe the photo"` exited 0, session `ses_6bc2226dd136d8d51d30359062b9d20e`. The one object `blobs\v1\file\6b\6b7fa434f92a…` was then deleted by hand (`Remove-Item`). Run 2: `dsh ... headless --json --session ses_6bc2… "what was in it?"` exited 0 with `run/result` `completed`; its log shows `assistant/attempt` failed `llm/attachment-unreadable` (seq 19), then one `attachment/quarantined` (seq 20, class `not-found`, name `photo.png`); the one request the model saw (`r2\requests\000.json`) carried `[image unavailable: photo.png (file:6b7fa434f92a), not-found; the stored image could not be read and was set aside]` in the image's place. Checked at: forge iter 4 commit (built from 357c4dfc plus this iteration's changes) | engineer agent at a PowerShell prompt running the `dsh` binary (not a person at a terminal) | 1d891a32c39b9b47e6adc297d70aeac4e16f212e | manual |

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

- Commit (c): Stage 2.6 merged as `e8757d148cdcd75627eb14743b75cb707e5b8749` (#775) with Windows attempt 1 on `a772ab28` only (implementation-plan P-138); Stage 14.1's lanes ended at Windows attempt 1 on its E 3 `50a7f5fb` with nothing accepted (implementation-plan P-174), and the two-lane proof of the re-pin is the two qualifying lane records that Stage 17.1's PR names, on a commit that holds `e8757d14` (Stage 14.1 E 3).

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## Evidence record (impl.md sec. 7.3)

Only the lane fields are filled while the stage is open; the other fields are written at closure.

### Run identifiers

No lane has passed on this stage's code. No passing Windows and WSL pair exists, and no record below is closure evidence. Records are committed unchanged under `docs/stories/harness-DSH-M1/evidence/runs/`. The latest runs come first.

Commit `b9cc089b` (latest runs; superseded, see Open items):

- `win-b9cc089-20261209T1127Z.txt`: complete, `tree: clean`, **`exit: 1`** (line 437), `sha256: def69d913aa2571a1234883c6d1653d5f850cafe021f7dd2a33eb5fc7090f666`. Failed in gate `test`: `TestUnconfirmedCleanupBlocksReplacement` (`internal/connect/mcp/fleet`, line 102), `TestConnectionsBounded` (`internal/tools/endpoint`, line 298) and `TestFenceHoldsThroughASwappedLink` (`internal/world/fs/local`, line 395).
- `win-b9cc089-20261209T1145Z.txt`: incomplete. It stops during gate `vet` with no `exit:` or `sha256:` line (the lane host's session ended).
- `wsl-b9cc089-20261209T1127Z.txt`: incomplete. It ends at lines 381-383, after the `internal/host/sharing` coverage test binary failed, with no `exit:` or `sha256:` line and no `-rehearse` record (the WSL VM was terminated).

Commit `e4485580` (earlier runs; superseded):

- `win-e448558-20261209T0139Z.txt` and `win-e448558-20261209T0233Z.txt`: incomplete (no `exit:` or `sha256:` line).
- `wsl-e448558-20261209T0237Z.txt`: incomplete (no `exit:` or `sha256:` line; no `-rehearse` record).
- `win-e448558-20261209T0948Z.txt`: complete, `tree: clean`, **`exit: 1`** (line 742).
- `wsl-e448558-20261209T0948Z.txt`: complete, `tree: clean`, **`exit: 1`** (line 570); `wsl-e448558-20261209T0948Z-rehearse.txt`: `exit: 0`.

### Results

- **Every complete run failed** (`exit: 1`), and every other run is incomplete. A nonzero or incomplete run does not close the stage.
- `e4485580` WSL: `XDG_RUNTIME_DIR=/run/user/1000` named a directory that did not exist after a VM restart, so `internal/tools/endpoint` failed `stat /run/user/1000` in seven packages, among them `boot/builtin`, which this stage changes. The lane user now lingers (`loginctl enable-linger dsh`), and `/run/user/1000` exists after a restart.
- `e4485580` Windows: `internal/cli` and `internal/session/transcript` hit the 10m package timeout, and `internal/ui/preview` failed.
- **Stage record shape.** `TestCommittedM5SkeletonRecords` (`tools/harness-gate/closure`) failed while the Steps rows carried branch commits in the Commit column. The Commit column takes the merge commit, so branch commits now sit in Notes.

### Open items

- **No final evidence commit yet.** Merge `8eae064f` brought `main` (`1419fde8`) into this branch and resolved the nine conflicting files (`docs/reference/{configuration,events,persisted-types,services}.md`, `src/go/cordis/subscribe_test.go`, `boot/catalog/testdata/catalog.golden`, `host/telemetry/report/report_test.go`, `session/store/allevents/allevents_test.go`, `allevents/testdata/persisted.golden`). Its `internal/cli/output/status.go` kept both sides' copies of the same five `report/*` codes and did not compile. `917ee90b` removes the duplicates, and `go build ./...` passes at the branch head `f7a17a91`. That head merges into `main` (`42a3f63e`) without conflict (`git merge-tree --write-tree --name-only origin/main HEAD` exits 0). Review fixes after the merge (`917ee90b`, `283f8b7d`, `f7a17a91` and this record's update) move the head, so no commit has been named the final evidence commit yet.
- **Remaining lane runs.** The rule is P-1, P-33 and P-38 of `docs/stories/harness-DSH-M5/implementation-plan.md`, which the merge brought onto this branch. When review fixes stop, the branch head is the final evidence commit. On it, `win.ps1` and `wsl.sh` each run once. Their three records (`win-<sha7>-<UTC>.txt`, `wsl-<sha7>-<UTC>.txt` and `wsl-<sha7>-<UTC>-rehearse.txt`), plus every file of any interrupted or eligible failed run, go unchanged into a records-only commit. No lane has run on `8eae064f` or on any later commit. Neither `b9cc089b` nor `e4485580` is the final evidence commit, and no further lane runs on either.
- No person has made a manual check of this stage (impl.md sec. 1.3); a register row records what an agent saw. The checks owed are build blockers, listed under Story status (P-285) in README.md.

## ClosureRecord
