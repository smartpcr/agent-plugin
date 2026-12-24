# DH-S-54 evidence

Closure status: open

Evidence record of [impl.md DH-S-54](../../../harness/impl.md#dh-s-54), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2. No scenario has run; steps 54.1 and 54.2 are built on the Stage 7.1 branch and not closed. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 54.1 | DH-D-XFORGE-1 |  | Not ticked: built on the Stage 7.1 branch. `internal/x/worktree` (`x.worktree.service`) and `x/worktree/tools`, default-off in `x.worktree.yml`; no shipped profile composes it (M5-TC-56: `TestShippedProfilesComposeNoExperimentalEntry`, goldens unchanged). Tests on real Git: `TestEnterCommitExitLeavesTheOriginalCheckout`, `TestKillMidCreateIsRepairable` (real `dsh` killed between branch and checkout, restarted, then `Restore`; sandbox `danger-full-access`), `TestPolicyAsksForTheFirstEnter`. |
| 54.2 | DH-D-XFORGE-2 |  | Not ticked: built on the Stage 7.1 branch. A cleanup never deletes a branch (DH-ADR-XFORGE-7). Real Git under the real Windows restricted tokens: `TestCleanupUnderTheRealBackend` (dirty kept as `dirty`, clean removed). Real Git with a stand-in for the sandbox backend: `TestDirtyWorktreeSurvivesDelete`, `TestCleanupRetains`, `TestCleanupRunsConfined`, `TestArchiveAndRestore`, `TestComponentCleansUp`, `TestLosingCreateKeepsTheWinnersWork`, `TestRacingCreates`, `TestEntryAndCleanupExcludeEachOther`, `TestUnarchiveCancelsOrAwaitsTheCleanup`, `TestARemovedCheckoutIsNoLongerOwned`, `TestUnflushedMovesStayInForce`. Not run on Linux. Not tested: a `workspace-write` session creating a worktree on Windows; confined Git with only a scratch root exited 128 on `/dev/null` there, so it is expected to be refused. |
| 54.3 | DH-D-XFORGE-3 |  |  |
| 54.4 | DH-D-XFORGE-4 |  |  |
| 54.5 | DH-D-XFORGE-5 |  |  |
| 54.6 | DH-D-XFORGE-6 |  |  |
| 54.7 | DH-D-SUBAGENT-6 |  |  |
| 54.8 | DH-D-SUBAGENT-10 |  |  |

## Scenarios

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-XFORGE-1 | 54.7 | -- | guarded |  |  | pending |  |  |  |
| DH-E-XFORGE-2 | 54.7 | -- | guarded |  |  | pending |  |  |  |
| DH-E-XFORGE-4 | 54.7 | -- | guarded |  |  | pending |  |  |  |
| DH-E-SUBAGENT-7 | 54.7 | -- | guarded |  |  | pending |  |  |  |
| DH-E-XFORGE-3 | 54.7 | -- | guarded |  |  | pending |  |  |  |

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 54.2 | Delete a session that owns a worktree with an uncommitted file and a clean worktree (`dsh session delete`, then the next `dsh headless` start sweeps). | Real `dsh` (testhook build) on a temp home, Windows, Git run by the real sandbox backend: `session delete` exited 0; after the next start `unsaved.txt` still read `not committed`, and both worktrees and branches were in place. Not as designed: both were reported `retained`, reason `failed`, not `dirty` and removed, because confined Git exits 128, `could not open '/dev/null' for reading and writing: Permission denied`, under the restricted token. The uncommitted work is safe; cleanup removes nothing on this Windows host. Linux not checked. | Forge engineer agent | iteration 1 on 68cfd21a | manual |
| 54.2 | The same check after the fix: one session owns a clean worktree and one with an uncommitted file, both made through the seam with network `allowed`; `dsh session delete`, then the next `dsh headless` start sweeps. | Real `dsh` (testhook build) on a temp home, Windows, Git run by the real sandbox backend: `session delete` exited 0; after the next start the clean checkout was gone and `Pending` listed only the other, `retained`, reason `dirty`; `unsaved.txt` still read `not committed`; branches `dsh-clean` and `dsh-dirty` stayed. Linux not checked. | Forge engineer agent | iteration 2 working tree on 559bffd2 | manual |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## ClosureRecord
