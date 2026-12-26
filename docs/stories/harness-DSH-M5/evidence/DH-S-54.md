# DH-S-54 evidence

Closure status: open

Evidence record of [impl.md DH-S-54](../../../harness/impl.md#dh-s-54), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2. No scenario has run; steps 54.1 and 54.2 are built on the Stage 7.1 branch and not closed. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

Merged-head check (P-224 (2), Stage 7.1), run on Windows on 2026-12-25 from 04:28:20Z to 04:28:32Z on `661abb2a2d24f72995be07fe85e85c3958b75cb7`, Forge's clean merge of `main` at `221e8d64a357269e210d041d989398f0ff531297`:

- `git merge-base --is-ancestor c6b506fd HEAD` (R223, `c6b506fdd50a46def4b40f59c2b20100c0cdfd2f`) and `git merge-tree --write-tree --name-only origin/main HEAD` exit 0.
- `optional.yml` holds `x.worktree.service`, `x.worktree.tools` and `main`'s `x.hooks`; `persisted.notes` holds `worktree/created`, `worktree/entered`, `worktree/left` and `main`'s `hook/invoked`, `hook/result`.
- `GOWORK=off go -C src/harness test -count=1 ./internal/boot/catalog/ ./internal/boot/profile/bundles/ ./internal/session/store/allevents/ ./internal/cli/output/` exits 0 with an `ok` line for each of the four packages.

Forge does not gate its own clean merges (P-104 facts), so `661abb2a` is not the head H of P-224 (3). H is named in the PR block *No-lane proof (P-224)*.

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 54.1 | DH-D-XFORGE-1 |  | Not ticked: built on the Stage 7.1 branch. `internal/x/worktree` (`x.worktree.service`) and `x/worktree/tools`, default-off in `x.worktree.yml`; no shipped profile composes it (M5-TC-56: `TestShippedProfilesComposeNoExperimentalEntry`, goldens unchanged). Tests on real Git: `TestEnterCommitExitLeavesTheOriginalCheckout`, `TestKillMidCreateIsRepairable` (real `dsh` killed between branch and checkout, restarted, then `Restore`; sandbox `danger-full-access`), `TestPolicyAsksForTheFirstEnter`, `TestComponentRegistersBothTools`, `TestExitAndFailuresOfTheSeam`; refusals and a failure at each Git command of an enter: `TestEnterFailsWholeAtEveryStep`, `TestSitesThatAreRefused`, `TestConfiguredFiltersDoNotRun`. The generated catalogues in `docs/reference` list the component, its config and its events. |
| 54.2 | DH-D-XFORGE-2 |  | Not ticked: built on the Stage 7.1 branch. A cleanup never deletes a branch (DH-ADR-XFORGE-7). Real Git under the real Windows restricted tokens: `TestCleanupUnderTheRealBackend` (dirty kept as `dirty`, clean removed). Real Git with a stand-in for the sandbox backend: `TestDirtyWorktreeSurvivesDelete`, `TestCleanupRetains`, `TestCleanupRunsConfined`, `TestArchiveAndRestore`, `TestComponentCleansUp`, `TestLosingCreateKeepsTheWinnersWork`, `TestRacingCreates`, `TestEntryAndCleanupExcludeEachOther`, `TestUnarchiveCancelsOrAwaitsTheCleanup`, `TestARemovedCheckoutIsNoLongerOwned`, `TestUnflushedMovesStayInForce`, `TestAForkHoldsItsParentsWorktree`, `TestAPathHasOneOwner`. A failure at each Git command: `TestCleanupRetainsAtEveryFailedStep`, `TestRestoreCanBeRepeatedAfterEveryFailedStep`. A host that stopped mid-create: `TestSweepNamesADeadHostsOperation`, `TestComponentLoadsOverLiveSessions`. Ownership across crashes and replacements: `TestRestoreTellsWhoMadeTheBranch`, `TestRestoreRespectsAnotherCheckoutOfTheBranch`, `TestOwnershipWaitsForTheDurableEvent`, `TestRestoreKeepsStagedChanges`, `TestRestoreLeavesAReplacementCheckout`, `TestRestoreKeepsAnEmptyDirectory`, `TestFailedCreateKeepsAReplacementCheckout`; two hosts of one home: `TestAReferencedCleanupDoesNotOverwriteTheNext`, `TestCleanupSeesEverySessionInTheCheckout`, `TestMoveAndCleanupExcludeEachOther` and `TestReopenAndCleanupExcludeEachOther` (the second host with and without `x.worktree`), `TestMovesOfAStoppedHostDoNotCount`; step admission during an unarchive: `TestUnarchiveBlocksStepsUntilSettled`. A `workspace-write` session on Windows creates, leaves, enters and restores worktrees under the real restricted token once its repository is prepared, and is refused `sandbox/consent-denied` before: `TestWorkspaceWriteUnderTheRealBackend`. Open limit there: see the manual check of iteration 3. Both hosts: the tests, coverage and pins of this stage on Windows and in WSL are in the PR block *No-lane proof (P-224)*. The two-lane proof of this code is Stage 7.5's records (P-242 (5)). |
| 54.3 | DH-D-XFORGE-3 |  |  |
| 54.4 | DH-D-XFORGE-4 |  |  |
| 54.5 | DH-D-XFORGE-5 |  |  |
| 54.6 | DH-D-XFORGE-6 |  |  |
| 54.7 | DH-D-SUBAGENT-6 |  |  |
| 54.8 | DH-D-SUBAGENT-10 |  | Not ticked: built on the Stage 7.2 branch; `DH-E-SUBAGENT-7` is authored (`TestIsolatedChildrenLeaveTheUsersTree`) and has not run. The seam on real Git, `x/worktree`: `TestForChildReleasesByWhatTheChildLeft`, `TestForChildRollsBackEachStep`, `TestForChildOutsideGitCreatesNothing`, `TestForChildGrantsTheGitDirectoryForTheRun`, `TestForChildOfASubagentIsReleased`, `TestRejoinReleasesAnew`, `TestRejoinRefusesAnotherCheckout`, `TestRejoinRefusesAnOccupiedCheckout`, `TestChildReleasedDuringAcquisition`. The option on real Git with a stand-in for the sandbox backend, `delegate/subagent`: `TestIsolatedChildWorksOnItsOwnBranch`, `TestIsolatedChildThatChangesNothingLeavesNothing`, `TestCancelledIsolatedChildLeavesTheUsersTree`, `TestIsolationUnavailableStartsNoChild`, `TestIsolatedChildWritesOnlyItsWorktree`, `TestFollowUpReleasesTheCheckoutItCleaned`, `TestFollowUpRefusesAReplacedCheckout`, `TestFailedWorktreeReleaseIsReported`, `TestOwnerLeavesAsTheWorktreeIsMade`; the write boundary in the resolver, `world/sandbox/policy`: `TestConfineKeepsConfiguredRootsOut`; with fakes: `TestIsolationThatFailsToStartSettles`, `TestIsolatedRunnerAndItsFollowUp`, `TestConfinedNarrowsAnIsolatedRunToItsRoots`, `TestTargetIsolatesItsChildren`. Limits: a follow-up may commit only while its first creator's session is live and may write, and otherwise only edits; on Windows an external isolated child may write its checkout only, so it cannot commit, and a local one's shell commands meet the consent rule of the 54.1 check below. Not proven here: the real sandbox backend refusing a write outside the checkout. Both hosts: the tests and coverage of this stage on Windows and in WSL are in the PR block *No-lane proof (P-242)*. The two-lane proof of this code is Stage 7.5's records (P-242 (5)). |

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
| 54.1 | What a `workspace-write` session's own next command gets on Windows after it entered a worktree, the repository being prepared (`dsh sandbox prepare`). | A throwaway Go test on the real sandbox backend: the policy resolved inside the worktree has the write roots `<repo>\.agents\worktrees\tree` and `<repo>\.git`, and preparing a command under those roots was refused `sandbox/consent-denied`, naming both and `dsh sandbox prepare`; the same command under the repository root was accepted. So a session can enter, but its commands wait until those two paths are prepared too. Fails closed; the consent rule was not changed. | Forge engineer agent | iteration 3 working tree on 953c8f8d | manual |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## ClosureRecord
