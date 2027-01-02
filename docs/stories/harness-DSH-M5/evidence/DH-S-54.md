# DH-S-54 evidence

Closure status: open

Run kind: rehearsal

Evidence record of [impl.md DH-S-54](../../../harness/impl.md#dh-s-54), a build stage of story `harness:DSH-M5`; it closes with `--built`. Skeleton opened by implementation-plan Stage 1.2. The only runs of batch 54.7 recorded below are the rehearsals of Stage 7.5, which never count (D-M5-1); the runs made while the scenarios were written are in the manual checks register and count for nothing either; steps 54.1 and 54.2 are built on the Stage 7.1 branch, 54.3 to 54.5 on the Stage 7.3 branch and 54.8 on the Stage 7.2 branch, and none is closed. Format and outcome vocabulary: [README.md](README.md). Closure waits for DH-S-48 to close (D-M5-1).

Merged-head check (P-224 (2), Stage 7.1), run on Windows on 2026-12-25 from 04:28:20Z to 04:28:32Z on `661abb2a2d24f72995be07fe85e85c3958b75cb7`, Forge's clean merge of `main` at `221e8d64a357269e210d041d989398f0ff531297`:

- `git merge-base --is-ancestor c6b506fd HEAD` (R223, `c6b506fdd50a46def4b40f59c2b20100c0cdfd2f`) and `git merge-tree --write-tree --name-only origin/main HEAD` exit 0.
- `optional.yml` holds `x.worktree.service`, `x.worktree.tools` and `main`'s `x.hooks`; `persisted.notes` holds `worktree/created`, `worktree/entered`, `worktree/left` and `main`'s `hook/invoked`, `hook/result`.
- `GOWORK=off go -C src/harness test -count=1 ./internal/boot/catalog/ ./internal/boot/profile/bundles/ ./internal/session/store/allevents/ ./internal/cli/output/` exits 0 with an `ok` line for each of the four packages.

Forge does not gate its own clean merges (P-104 facts), so `661abb2a` is not the head H of P-224 (3). H is named in the PR block *No-lane proof (P-224)*.

## Steps

| Step | Deliverable | Commit | Notes |
| --- | --- | --- | --- |
| 54.1 | DH-D-XFORGE-1 | f6aeb1a1a3ea346a30eeb9041316e1ae5cb6f1ea | Not ticked: built on the Stage 7.1 branch. `internal/x/worktree` (`x.worktree.service`) and `x/worktree/tools`, default-off in `x.worktree.yml`; no shipped profile composes it (M5-TC-56: `TestShippedProfilesComposeNoExperimentalEntry`, goldens unchanged). Tests on real Git: `TestEnterCommitExitLeavesTheOriginalCheckout`, `TestKillMidCreateIsRepairable` (real `dsh` killed between branch and checkout, restarted, then `Restore`; sandbox `danger-full-access`), `TestPolicyAsksForTheFirstEnter`, `TestComponentRegistersBothTools`, `TestExitAndFailuresOfTheSeam`; refusals and a failure at each Git command of an enter: `TestEnterFailsWholeAtEveryStep`, `TestSitesThatAreRefused`, `TestConfiguredFiltersDoNotRun`. The generated catalogues in `docs/reference` list the component, its config and its events. |
| 54.2 | DH-D-XFORGE-2 | f6aeb1a1a3ea346a30eeb9041316e1ae5cb6f1ea | Not ticked: built on the Stage 7.1 branch. A cleanup never deletes a branch (DH-ADR-XFORGE-7). Real Git under the real Windows restricted tokens: `TestCleanupUnderTheRealBackend` (dirty kept as `dirty`, clean removed). Real Git with a stand-in for the sandbox backend: `TestDirtyWorktreeSurvivesDelete`, `TestCleanupRetains`, `TestCleanupRunsConfined`, `TestArchiveAndRestore`, `TestComponentCleansUp`, `TestLosingCreateKeepsTheWinnersWork`, `TestRacingCreates`, `TestEntryAndCleanupExcludeEachOther`, `TestUnarchiveCancelsOrAwaitsTheCleanup`, `TestARemovedCheckoutIsNoLongerOwned`, `TestUnflushedMovesStayInForce`, `TestAForkHoldsItsParentsWorktree`, `TestAPathHasOneOwner`. A failure at each Git command: `TestCleanupRetainsAtEveryFailedStep`, `TestRestoreCanBeRepeatedAfterEveryFailedStep`. A host that stopped mid-create: `TestSweepNamesADeadHostsOperation`, `TestComponentLoadsOverLiveSessions`. Ownership across crashes and replacements: `TestRestoreTellsWhoMadeTheBranch`, `TestRestoreRespectsAnotherCheckoutOfTheBranch`, `TestOwnershipWaitsForTheDurableEvent`, `TestRestoreKeepsStagedChanges`, `TestRestoreLeavesAReplacementCheckout`, `TestRestoreKeepsAnEmptyDirectory`, `TestFailedCreateKeepsAReplacementCheckout`; two hosts of one home: `TestAReferencedCleanupDoesNotOverwriteTheNext`, `TestCleanupSeesEverySessionInTheCheckout`, `TestMoveAndCleanupExcludeEachOther` and `TestReopenAndCleanupExcludeEachOther` (the second host with and without `x.worktree`), `TestMovesOfAStoppedHostDoNotCount`; step admission during an unarchive: `TestUnarchiveBlocksStepsUntilSettled`. A `workspace-write` session on Windows creates, leaves, enters and restores worktrees under the real restricted token once its repository is prepared, and is refused `sandbox/consent-denied` before: `TestWorkspaceWriteUnderTheRealBackend`. Open limit there: see the manual check of iteration 3. Both hosts: the tests, coverage and pins of this stage on Windows and in WSL are in the PR block *No-lane proof (P-224)*. The two-lane proof of this code is Stage 7.5's records (P-242 (5)). |
| 54.3 | DH-D-XFORGE-3 | 668fd4db1f0bfcac405234bfb2be89db2f985974 | Not ticked: built on the Stage 7.3 branch. `x/forge`, polling, back-off and snapshots, with a scripted provider: `TestPollCadenceIsSharedAndOnlyWhileWatched`, `TestFailuresBackOffAndKeepTheLastSnapshot`, `TestRateLimitHoldsTheHostUntilItsReset`, `TestRefreshesShareOneReadInFlight`, `TestRefreshJoinsTheRefreshUnderWay`, `TestSlowAndUnloadedProvidersSettleAsUnavailable`, `TestStoredSnapshotSurvivesARestart`; refusals: `TestAnUnlistedHostNeverReachesTheProvider`, `TestRegisterRefusesATakenFamilyOrHost`, `TestReasonsAndConfigAreChecked`. Both hosts: the tests and coverage of this stage on Windows and in WSL are in the PR block *No-lane proof (P-245)* (#948). The two-lane proof of this code is Stage 7.5's records (P-245 (5)). |
| 54.4 | DH-D-XFORGE-4 | 668fd4db1f0bfcac405234bfb2be89db2f985974 | Not ticked: built on the Stage 7.3 branch. All reads run against the stub `gh` and `glab` of `testkit/stubforge`; no real host was called. `x/forge/cli`: `TestFailuresHaveTheirReason`, `TestRemoteAndPageAddresses`, `TestRunsOfAllKindsShareOneBound`, `TestConfigIsChecked`. `x/forge/github`: `TestStatusReadThroughTheStubCLI`, `TestStatusFieldsMapToTheSnapshot`, `TestAnAnswerWithoutAStatusIsRefused`, `TestBranchDiscoveryAndReadiness`, `TestAddresses`, `TestWithoutGhTheHostIsUnavailable`. `x/forge/gitlab`: `TestOutputCapEnforced`, `TestStatusFieldsMapToTheSnapshot`, `TestAnAnswerWithoutAStatusIsRefused`, `TestASlowMergeRequestFailsAlone`, `TestBranchDiscoveryAndReadiness`, `TestAddresses`. The stub itself, `testkit/stubforge`: `TestStubAnswersItsScriptAndRefusesWrites`, `TestServeAnswersFromTheScriptBesideIt`, `TestMainWithoutAnExecutablePathLogsNoCall`, `TestSlowAndFloodingStubsAreEndedByTheReader`. Both hosts: the tests and coverage of this stage on Windows and in WSL are in the PR block *No-lane proof (P-245)* (#948). The two-lane proof of this code is Stage 7.5's records (P-245 (5)). |
| 54.5 | DH-D-XFORGE-5 | 668fd4db1f0bfcac405234bfb2be89db2f985974 | Not ticked: built on the Stage 7.3 branch. `x/forge/bind`, what binds: `TestCommandsAndOutputsBindWhatTheyName`, `TestOnlyAConfirmedPushIsLookedUp`, `TestDirectEvidenceComesBeforeTheLookup`, `TestPushesOfManyBranchesAreLookedUpTwoAtATime`, `TestTheScanCeilingHoldsForEveryOutput`, `TestPagersAreHeadTailAndCatOverStandardInput`, `TestOnlyLiteralLinesAreRead`, `TestAShortenedResultIsReadFromTheSpillStore`, `TestASettledBackgroundJobIsReadOnce`; the user and the watch: `TestTheUserTracksDismissesAndDiscovers`, `TestAWatchFollowsTheListAndItsStatus`; durability and refusals: `TestABindingSurvivesResumeAndFork`, `TestBadEventsAndConfigAreRefused`. Both hosts: the tests and coverage of this stage on Windows and in WSL are in the PR block *No-lane proof (P-245)* (#948). The two-lane proof of this code is Stage 7.5's records (P-245 (5)). |
| 54.6 | DH-D-XFORGE-6 | 1c7db67ba66b1fba9b6cdf7d2aa3b33a8242bf07 |  |
| 54.7 | DH-D-SUBAGENT-6 |  |  |
| 54.8 | DH-D-SUBAGENT-10 | d77b500ed5d15fc39b29c2416c89cc569d11c80a | Not ticked: built on the Stage 7.2 branch; `DH-E-SUBAGENT-7` is authored (`TestIsolatedChildrenLeaveTheUsersTree`) and has not run. The seam on real Git, `x/worktree`: `TestForChildReleasesByWhatTheChildLeft`, `TestForChildRollsBackEachStep`, `TestForChildOutsideGitCreatesNothing`, `TestForChildGrantsTheGitDirectoryForTheRun`, `TestForChildOfASubagentIsReleased`, `TestRejoinReleasesAnew`, `TestRejoinRefusesAnotherCheckout`, `TestRejoinRefusesAnOccupiedCheckout`, `TestChildReleasedDuringAcquisition`. The option on real Git with a stand-in for the sandbox backend, `delegate/subagent`: `TestIsolatedChildWorksOnItsOwnBranch`, `TestIsolatedChildThatChangesNothingLeavesNothing`, `TestCancelledIsolatedChildLeavesTheUsersTree`, `TestIsolationUnavailableStartsNoChild`, `TestIsolatedChildWritesOnlyItsWorktree`, `TestFollowUpReleasesTheCheckoutItCleaned`, `TestFollowUpRefusesAReplacedCheckout`, `TestFailedWorktreeReleaseIsReported`, `TestOwnerLeavesAsTheWorktreeIsMade`; the write boundary in the resolver, `world/sandbox/policy`: `TestConfineKeepsConfiguredRootsOut`; with fakes: `TestIsolationThatFailsToStartSettles`, `TestIsolatedRunnerAndItsFollowUp`, `TestConfinedNarrowsAnIsolatedRunToItsRoots`, `TestTargetIsolatesItsChildren`. Limits: a follow-up may commit only while its first creator's session is live and may write, and otherwise only edits; on Windows an external isolated child may write its checkout only, so it cannot commit, and a local one's shell commands meet the consent rule of the 54.1 check below. Not proven here: the real sandbox backend refusing a write outside the checkout. Both hosts: the tests and coverage of this stage on Windows and in WSL are in the PR block *No-lane proof (P-242)*. The two-lane proof of this code is Stage 7.5's records (P-242 (5)). |

## Scenarios

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-XFORGE-1 | 54.7 | Windows | guarded | scratch homes and Git repositories, pinned Chrome and the signed-in Claude Code route | e35ff60 | passed | [run record](runs/DH-S-54-guarded-win-e35ff60.txt). The refusal shown is `apply_patch`'s (`fs/sandbox-denied`), not a shell's. On Windows, a command that a session runs through Git Bash can write any checkout the owner prepared for the sandbox, the source checkout among them (`msys-shells-under-token`). The file tools and native commands are refused there. `TestSourceCheckoutUnderAWorktreeSessionsToken` shows both sides (P-265). | git 2.45.1.windows.1, Claude Code 2.1.358 | signed-in-route |
| DH-E-XFORGE-2 | 54.7 | Windows | guarded | scratch homes and Git repositories, pinned Chrome and the signed-in Claude Code route | e35ff60 | passed | [run record](runs/DH-S-54-guarded-win-e35ff60.txt) | git 2.45.1.windows.1 | none (keyless) |
| DH-E-XFORGE-4 | 54.7 | Windows | guarded | scratch homes and Git repositories, pinned Chrome and the signed-in Claude Code route | e35ff60 | passed | [run record](runs/DH-S-54-guarded-win-e35ff60.txt) | git 2.45.1.windows.1, Claude Code 2.1.358; Chromium 159.0.8154.113 | signed-in-route |
| DH-E-SUBAGENT-7 | 54.7 | Windows | guarded | scratch homes and Git repositories, pinned Chrome and the signed-in Claude Code route | e35ff60 | dropped (environment unavailable: codex) | [preflight record](runs/DH-S-54-guarded-win-e35ff60.txt#preflight). When it runs, the refusal it shows is `apply_patch`'s. On Windows, a command that a session runs through Git Bash can write any checkout the owner prepared for the sandbox, the source checkout among them (`msys-shells-under-token`). The file tools and native commands are refused there. `TestSourceCheckoutUnderAWorktreeSessionsToken` shows both sides (P-265). |  | none |
| DH-E-XFORGE-3 | 54.7 | Windows | guarded | scratch homes and Git repositories, pinned Chrome and the signed-in Claude Code route | e35ff60 | dropped (environment unavailable: github-test-repo) | [preflight record](runs/DH-S-54-guarded-win-e35ff60.txt#preflight) |  | none |

The batch has one row per scenario, the Windows run's. The WSL runs and the macOS rows are in [Other platforms](#other-platforms).

## Manual checks register

| Step | Check | Seen | Operator | Commit | Label |
| --- | --- | --- | --- | --- | --- |
| 54.2 | Delete a session that owns a worktree with an uncommitted file and a clean worktree (`dsh session delete`, then the next `dsh headless` start sweeps). | Real `dsh` (testhook build) on a temp home, Windows, Git run by the real sandbox backend: `session delete` exited 0; after the next start `unsaved.txt` still read `not committed`, and both worktrees and branches were in place. Not as designed: both were reported `retained`, reason `failed`, not `dirty` and removed, because confined Git exits 128, `could not open '/dev/null' for reading and writing: Permission denied`, under the restricted token. The uncommitted work is safe; cleanup removes nothing on this Windows host. Linux not checked. Checked at: iteration 1 on 68cfd21a | Forge engineer agent | 67f847d2a8d5a1a9802aa5f38e84b44f4d0e2047 | manual |
| 54.2 | The same check after the fix: one session owns a clean worktree and one with an uncommitted file, both made through the seam with network `allowed`; `dsh session delete`, then the next `dsh headless` start sweeps. | Real `dsh` (testhook build) on a temp home, Windows, Git run by the real sandbox backend: `session delete` exited 0; after the next start the clean checkout was gone and `Pending` listed only the other, `retained`, reason `dirty`; `unsaved.txt` still read `not committed`; branches `dsh-clean` and `dsh-dirty` stayed. Linux not checked. Checked at: iteration 2 working tree on 559bffd2 | Forge engineer agent | 953c8f8d47480d3c8ff481987b021d65ac0af23b | manual |
| 54.1 | What a `workspace-write` session's own next command gets on Windows after it entered a worktree, the repository being prepared (`dsh sandbox prepare`). | A throwaway Go test on the real sandbox backend: the policy resolved inside the worktree has the write roots `<repo>\.agents\worktrees\tree` and `<repo>\.git`, and preparing a command under those roots was refused `sandbox/consent-denied`, naming both and `dsh sandbox prepare`; the same command under the repository root was accepted. So a session can enter, but its commands wait until those two paths are prepared too. Fails closed; the consent rule was not changed. Checked at: iteration 3 working tree on 953c8f8d | Forge engineer agent | 5fe47b337226e49417d6d18c7891f9985ea2732f | manual |
| 54.7 | The test of DH-E-XFORGE-1 by `go test -tags=scenario`, outside the batch, on Windows. | Passed in 143.65 s: `dsh` built from the working tree, signed-in Claude Code 2.1.358 (`sonnet`), git 2.45.1.windows.1, Git Bash; the listings of worktrees and branches after the cleanup equal those before. The refused write into the source checkout is the file tool's (`apply_patch`, `fs/sandbox-denied`), not a shell's. On Windows, a command that a session runs through Git Bash can write any checkout the owner prepared for the sandbox, the source checkout among them (`msys-shells-under-token`). The file tools and native commands are refused there. `TestSourceCheckoutUnderAWorktreeSessionsToken` shows both sides with the session's own token. Checked at: iteration 4 working tree on b0a5996c | Forge engineer agent | 74559054ee86ab62559c0e8d0cf3e2940cce636a | manual |
| 54.7 | The same test in WSL. | Passed in 87.64 s: Ubuntu 24.04, `dsh` built there from the working tree, git 2.43.0, `/usr/bin/bash`; `claude` is a shim to the owner's signed-in Windows Claude Code 2.1.358. The refused write into the source checkout is a shell command's. The listings after the cleanup equal those before. Checked at: iteration 4 working tree on b0a5996c | Forge engineer agent | 74559054ee86ab62559c0e8d0cf3e2940cce636a | manual |
| 54.7 | The test of DH-E-XFORGE-2 by `go test -tags=scenario`, outside the batch, in WSL. | Passed in 4.43 s: git 2.43.0, no model. Checked at: iteration 4 working tree on b0a5996c | Forge engineer agent | 74559054ee86ab62559c0e8d0cf3e2940cce636a | manual |
| 54.7 | The tests of DH-E-XFORGE-2 and DH-E-XFORGE-4 by `go test -tags=scenario`, outside the batch, on Windows; DH-E-XFORGE-4 also in WSL. | Windows: DH-E-XFORGE-2 passed in 33.80 s and DH-E-XFORGE-4 in 54.07 s, git 2.45.1.windows.1, Claude Code 2.1.358, Chrome 159.0.8154.113. WSL: DH-E-XFORGE-4 passed in 20.31 s, git 2.43.0, Chrome 158.0.8127.107, the same shim. Checked at: iteration 4 working tree on b0a5996c | Forge engineer agent | 74559054ee86ab62559c0e8d0cf3e2940cce636a | manual |
| 54.7 | A dry run of the whole batch on Windows, from an unpublished commit; no rehearsal. | DH-E-XFORGE-1 (149.78 s) and DH-E-XFORGE-4 (66.00 s) passed; DH-E-SUBAGENT-7 and DH-E-XFORGE-3 were dropped (`codex`, `github-test-repo`). DH-E-XFORGE-2 failed: the host was killed only after Git had written all 30000 files, so the crash in the middle of a checkout was not shown. Repaired in iteration 5, next row. Checked at: iteration 4 working tree on b0a5996c | Forge engineer agent | 74559054ee86ab62559c0e8d0cf3e2940cce636a | manual |
| 54.7 | The test of DH-E-XFORGE-2 after the repair, by `go test -tags=scenario`, outside the batch: the host is found before the create and killed directly, once Git holds the index and has made the first directory. | Windows: passed three times (68.96 s, 45.21 s, 173.69 s), the host killed with 60, 45 and 50 of 30000 files written. WSL: passed three times (4.44 s, 4.42 s, 4.47 s), killed with 100, 307 and 162. An earlier WSL run of the whole batch on `a54bd0c8`, without the repair, exited 0 with 0 files written; the rehearsal below replaces it. Checked at: iteration 5 working tree on a54bd0c8 | Forge engineer agent | 05c682e807e072377d21c7d819ce3e2ec4c87e65 | manual |

## Owner defaults (M2-C-4)

| Default | Raised in | Confirmed | By | Commit |
| --- | --- | --- | --- | --- |

## Evidence record (impl.md sec. 7.3)

The 54.7 rehearsals of 2026-12-29, one per platform, run by Stage 7.5's agent. Each is one runner
file: [Windows](runs/DH-S-54-guarded-win-e35ff60.txt) and [WSL](runs/DH-S-54-guarded-wsl-e35ff60.txt).

### Source and build identity

Commit `e35ff60528f26d25ca17fba3f51d4d3e628b94a6`, clean tree. **It is not published:** it is a local
commit whose parent is the branch's `c28c856d8de14a69c64aa8e937e13cb8f7bf2576` and which changes two
test files of `src/harness/internal/testkit/scenarios`. The commit that adds this record holds the
same two trees, which `git rev-parse <commit>:<path>` shows:

| Path | Tree |
| --- | --- |
| `src/harness` | `c6a5db6f2d563ea8771b70cd79bc273a6530f20e` |
| `tools/harness-gate` | `899dc0d2b7ef946bd00807a50e1190231eb438ab` |

go1.27.5. `dsh` (tag `testhook`) SHA-256: Windows
`f992df513de3cfd5ef344c0ff885f8d4ed521b05bbb3da3367d3d82abbd7a824`, WSL
`ca5b267996b402a267e8ecd198e8b3354feade1963ff15d4b54114b09ca068c4`.

### Environment and fixture

Windows 10.0.28000.3782 with Git for Windows' Bash and the real sandbox backend, and Ubuntu 24.04.5 on
WSL2, kernel 6.18.64.2; scratch homes and repositories. `claude` in that distribution is a shim to the
owner's signed-in Windows Claude Code 2.1.358, so there the model route ran in the owner's session on
the Windows side. Model `sonnet`; no vendor key was used (D-M5-3). Another stage's Windows lane was
running on the machine.

### Exact tests and commands

```
harness-gate guarded --root ../.. --story harness:DSH-M5 --batch 54.7 --lane windows --evidence <file>
harness-gate guarded --root ../.. --story harness:DSH-M5 --batch 54.7 --lane wsl --evidence <file>
```

The inputs are `tools/harness-gate/inputs/guarded-dh-s-54.env`; `TEMP` on Windows is a short directory
the user has full control of. Both exited 0; gates entry, require, inputs, build, preflight and
scenarios passed. `DSH_REQUIRE_SCENARIOS=DH-E-XFORGE-1,DH-E-XFORGE-2,DH-E-XFORGE-4`. Preflight
`TestSignedInRoutePreflight/claude-code` passed. Preflight of `service:codex`:
`DSH_SCENARIO_CODEX_PATH` is unset. Preflight of `service:github-test-repo`: `DSH_GITHUB_TEST_REPO` is
unset. Nobody provided either, so their scenarios started nothing; the `preflight:` lines of the runner
files are their preflight records.

### Run identifiers

| Lane | Started | Ended | SHA-256 of the output (the file's last line) |
| --- | --- | --- | --- |
| Windows | 2026-12-29T20:58:40Z | 2026-12-29T21:05:58Z | `92a7ddb7dacbebec4b1e99a65547904c494db58c6017bb0b1685cfcfc2c8e8c6` |
| WSL | 2026-12-29T20:59:52Z | 2026-12-29T21:03:41Z | `1b834266040213ee11edd520f25e3e89f8fbfe18ca8767202eca203339d9c3b5` |

The two ran at the same time. They replace three rehearsals of the same day, whose files stay: on
`f10b72a2bef4`, before WSL's attempt had to be the one command that writes the file
([Windows](runs/DH-S-54-guarded-win-f10b72a.txt), [WSL](runs/DH-S-54-guarded-wsl-f10b72a.txt)), on
`e297526e7866`, before a second attempt or another path failed the check of the refused write in WSL too
([Windows](runs/DH-S-54-guarded-win-e297526.txt), [WSL](runs/DH-S-54-guarded-wsl-e297526.txt)), and on
`320b8f3d9c26`, before the same check was strict on Windows
([Windows](runs/DH-S-54-guarded-win-320b8f3.txt), [WSL](runs/DH-S-54-guarded-wsl-320b8f3.txt)).

### Results

| Scenario | Test | Windows | WSL |
| --- | --- | --- | --- |
| DH-E-XFORGE-1 | `TestParallelSessionsCommitInTheirOwnWorktrees` | passed (206.13 s) | passed (152.69 s) |
| DH-E-XFORGE-2 | `TestWorktreesOutliveArchiveDeleteAndCrash` | passed (54.10 s), killed with 59 of 30000 files written | passed (6.81 s), killed with 177 of 30000 files written |
| DH-E-XFORGE-4 | `TestSessionStartsInAWorktreeFromTheBrowser` | passed (123.79 s) | passed (45.18 s) |
| DH-E-SUBAGENT-7 | `TestIsolatedChildrenLeaveTheUsersTree` | dropped (environment unavailable: codex) | the same |
| DH-E-XFORGE-3 | `TestRequestsShowLiveStatusFromTheUsersSignIn` | dropped (environment unavailable: github-test-repo) | the same |

### Other platforms

The same batch where the Scenarios table has no row of its own.

| Scenario | Step | Variant | Venue | Environment | Commit | Result | Artifacts | Versions | Account class |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| DH-E-XFORGE-1 | 54.7 | Linux (WSL) | guarded | scratch homes and Git repositories, pinned Chrome and the signed-in Claude Code route | e35ff60 | passed | [run record](runs/DH-S-54-guarded-wsl-e35ff60.txt). The refusal shown is a shell command's. | git 2.43.0, Claude Code 2.1.358 | signed-in-route |
| DH-E-XFORGE-2 | 54.7 | Linux (WSL) | guarded | scratch homes and Git repositories, pinned Chrome and the signed-in Claude Code route | e35ff60 | passed | [run record](runs/DH-S-54-guarded-wsl-e35ff60.txt) | git 2.43.0 | none (keyless) |
| DH-E-XFORGE-4 | 54.7 | Linux (WSL) | guarded | scratch homes and Git repositories, pinned Chrome and the signed-in Claude Code route | e35ff60 | passed | [run record](runs/DH-S-54-guarded-wsl-e35ff60.txt) | git 2.43.0, Claude Code 2.1.358; Chromium 158.0.8127.107 | signed-in-route |
| DH-E-SUBAGENT-7 | 54.7 | Linux (WSL) | guarded | scratch homes and Git repositories, pinned Chrome and the signed-in Claude Code route | e35ff60 | dropped (environment unavailable: codex) | [preflight record](runs/DH-S-54-guarded-wsl-e35ff60.txt#preflight) |  | none |
| DH-E-XFORGE-3 | 54.7 | Linux (WSL) | guarded | scratch homes and Git repositories, pinned Chrome and the signed-in Claude Code route | e35ff60 | dropped (environment unavailable: github-test-repo) | [preflight record](runs/DH-S-54-guarded-wsl-e35ff60.txt#preflight) |  | none |
| DH-E-XFORGE-1 | 54.7 | macOS | guarded |  |  | not run (macos-return-stage) |  |  | none |
| DH-E-XFORGE-2 | 54.7 | macOS | guarded |  |  | not run (macos-return-stage) |  |  | none |
| DH-E-XFORGE-4 | 54.7 | macOS | guarded |  |  | not run (macos-return-stage) |  |  | none |
| DH-E-SUBAGENT-7 | 54.7 | macOS | guarded |  |  | not run (macos-return-stage) |  |  | none |
| DH-E-XFORGE-3 | 54.7 | macOS | guarded |  |  | not run (macos-return-stage) |  |  | none |

### Cleanup evidence

`git worktree list` and the branches of each scratch repository, before and after, are the
`cleanup evidence:` lines of the runner files. In each of the five repositories, on both platforms, the
two lists are equal, commits included. No checkout was left, so the exception for a named, unremovable
dirty worktree was not used.

| Repository | Worktrees before and after | Branches before and after |
| --- | --- | --- |
| DH-E-XFORGE-1 `parallel` | the checkout itself | the default branch |
| DH-E-XFORGE-2 `clean`, `dirty` | the checkout itself | the default branch |
| DH-E-XFORGE-2 `killed` | the checkout itself | the default branch, `wide` |
| DH-E-XFORGE-4 `browser` | the checkout itself | the default branch, `dsh-taken`, `taken` |

DH-E-XFORGE-3 opened no request, so no code host holds anything to close. The runner's secret scan of
both files passed.

### Open items

- DH-E-XFORGE-3 needs a test repository on GitHub and one on GitLab, `gh` and `glab` signed in with a
  test account, and the recording proxy (`tools/harness-gate/README.md`, batch 54.7). DH-E-SUBAGENT-7
  needs a signed-in Codex of a version the runner accepts. What the two prove stays built, not done.
  Of DH-E-XFORGE-3, unit tests on both platforms show that Git takes the proxy's authority
  (`TestGitTrustsTheProxysAuthority`), that a request of dsh's own process is told from a client's
  (`TestFrontNamesTheProgramOfARequest`) and that a write is told from a read
  (`TestProviderWritesInACapture`); no code host was asked.
- The two-lane proof of Stages 7.1 to 7.3 (P-242 (5), P-245 (5)) is not made, and no commit is chosen for
  it yet. `ecfa5c9628498c42ae40aea7934e015f66f58f40` and `2b9bc1fef3526ed089a863242a552acc2555fc53` are no
  longer final evidence commits (P-268). Three lane runs were started on them on 2026-12-29. Each was ended
  in gate 4 (`modules`), its record has no `sha256:` line, and it accepts nothing:

  | Commit | Lane | Started | Entry (P-268 (4)) |
  | --- | --- | --- | --- |
  | `ecfa5c96` | WSL | 13:52:39Z | interrupted, 1 of 3 attempts of `ecfa5c96`, accepts nothing (P-268) |
  | `2b9bc1fe` | Windows | 18:49:32Z | interrupted, 1 of 3 attempts of `2b9bc1fe`, accepts nothing (P-268) |
  | `2b9bc1fe` | WSL | 18:49:32Z | interrupted, 1 of 3 attempts of `2b9bc1fe`, accepts nothing (P-268) |

  No Windows lane was started on `ecfa5c96` (0 of 3). The `modules` gate reads the source surface
  (`surface.Read`) once for each of five build tags; on `ecfa5c96` the first two took 2 h 1 min and
  2 h 35 min. Stage 22.17 repaired that reader on `main`; its squash commit is R268,
  `b5da924af4829336eec2efb0ec40c3db55163862` (#1029), and no lane starts on a commit without it. The files
  of the three runs are in `docs/stories/harness-DSH-M1/evidence/runs/interrupted/`, filed by `a2336b2c`, a
  commit that holds nothing else (P-62 (B6), P-227 (3a)). What is left, in this order:

  1. The final evidence commit is the first pushed head that holds those files, has R268 as an ancestor
     (P-268 (5)) and has `lanediag_test.go` and `policytext_test.go` of `tools/harness-gate` as `main` has
     them, because Stage 22.18 owns them (P-269 (7)). Its counts start at zero.
  2. Both lanes run on it, each under `lanerun` with the lane lock (P-268 (8) (d)), and their two records are
     committed in `docs/stories/harness-DSH-M1/evidence/runs/`, named by that commit.
- No person has made a manual check of this stage (impl.md sec. 1.3); a register row records what an agent saw. The checks owed are build blockers, listed under Story status (P-285) in README.md.
- The counted batch 54.7 was not run, because DH-S-48 is open: [DH-S-58.md, Entry refusals (P-285), Stage 11.1](DH-S-58.md#stage-111).

## ClosureRecord
