@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-operator-test-gate-lane-proof-on-main @setup-inline
Feature: Operator Test Gate Lane Proof on Main (Stage 3.13)
  Stage 3.13 was to prove Stage 3.12's code on the Windows and the WSL lane. Its tries ended
  without a lane proof, and it claims none (P-258). Its evidence is PR #752: the lane files
  under docs/stories/harness-DSH-M1/evidence/runs/, and the blocks of its body and evidence
  comments. The scenarios read that evidence live and hold it to git. In scenario 2 the steps
  that need Stage 22.13's seal repair on main come last.

  Scenario: Stage 3.13 claims no lane proof, and its code reached main (P-258 (1), (2))
    Given PR #752 read live with its evidence comments, and a clean checkout of its head
    When the lane files of 50d2e0e in the PR's merge commit 23bb9fd1 are listed, and the diffs of 3c1706b6 and 23bb9fd1 read
    Then those files are exactly these four, and none is a WSL file:
      | alone-win-50d2e0e-20261228T0835Z.txt   |
      | gatetest-50d2e0e-20261228T0727Z.txt    |
      | lanerun-win-50d2e0e-20261228T0835Z.txt |
      | win-50d2e0e-20261228T0835Z.txt         |
    And the Windows record among them is sealed and has the lines:
      | commit: 50d2e0e479872f25feacc02e99b2a8c34d161d96                               |
      | harness-gate: --keep-going: ran 14 of 14 gates, failed 3: test coverage budget |
      | exit: 1                                                                        |
    And the block "Lanes" marks that record "tries ended (P-157 (4a) (iv))" and calls no record of 50d2e0e qualifying
    And PR #752 is MERGED as 23bb9fd1, which is an ancestor of origin/main
    And both coverage.go diffs only remove entries, together those of:
      | connect/mcp/fleet            |
      | delegate/workflow/engine     |
      | delegate/workflow/tools      |
      | testkit/stubmcp/cmd/stub-mcp |
    And "testkit/fakesoffice/cmd/soffice" is not in tools/harness-gate/coverage.go at 23bb9fd1
    And neither diff adds a t.Skip, removes a func Test or changes a budget constant

  Scenario: The lanes ran under the lock with no wait, within three attempts
    Given PR #752 read live with its evidence comments, and a clean checkout of origin/main
    When the lane files of the stage's commits are read
    Then each refusal log is one, and the block "Lock refusals" names it
    And each run's log is named in the block "Lanes"
    And each entry of that block has one disposition and its own log, and the tries of each commit end at the sixth held refusal or past 1440 minutes with the mark of that bound; 79a5ac4 has R, F2 and a second span of 4320
    And each lane has at most three attempts on each commit
    And each acquired log holds the lock for 6h40m on Windows, 4h in WSL and 3h55m in its inner log, and 4h in the two Windows logs of P-157 (1)
    And the log of the final E found the lane lock free at its one try
    And the f6bea7d files are under runs/interrupted/ as d6f3a8d0 committed them, and the block "Lanes" names them
    And the block "Lanes" quotes the stage's own lanediag --check with its command, build and exit code, and no failure in it but the one seal Stage 22.13 repairs
    And that checkout is clean and holds the squash commit of Stage 22.13's one merged PR
    And lanediag --check, built from that checkout, prints for its runs folder exactly the check lines the evidence expects

  Scenario: Every failure in `50d2e0e4`'s Windows record has a repair on main, a passing alone run or a pending budget (P-258 (3))
    Given a clean checkout of origin/main on the Windows lane host
    When this command runs there once:
      """
      GOWORK=off go -C src/harness test -count=3 -v -timeout 30m -run '^(TestNoSpawnOutsideSubprocess|TestCatalogueAndBody|TestCleanupUnderTheRealBackend)$' ./internal/archtest ./internal/x/featureguide ./internal/x/worktree
      """
    Then the tests that failed in the test, coverage and budget gates of win-50d2e0e-20261228T0835Z.txt, with their alone runs on 50d2e0e4, are:
      | test                                  | failed in     | alone, test   | alone, coverage | answer               |
      | TestNoSpawnOutsideSubprocess          | test coverage | failed 3 of 3 | failed 3 of 3   | repaired by f3e13d50 |
      | TestCatalogueAndBody                  | test coverage | failed 3 of 3 | failed 3 of 3   | repaired by f3e13d50 |
      | TestCleanupUnderTheRealBackend        | test coverage | exited 1      | passed 3 of 3   | repaired by 668fd4db |
      | TestWorkspaceWriteUnderTheRealBackend | test coverage | passed 3 of 3 | passed 3 of 3   | set aside            |
      | TestStdioServerOutlivesStartup        | coverage      | none          | passed 3 of 3   | set aside            |
      | TestRestrictedTokenCallsTools         | coverage      | none          | passed 3 of 3   | set aside            |
      | TestThreeConcurrentStreams            | coverage      | none          | passed 3 of 3   | set aside            |
      | TestBudgetDirSourceFirstMatches       | budget        | none          | none            | pending              |
    And each repair is on origin/main, each test set aside passed alone every time, and the pending budget failed by its p95 lines alone
    And the command exits 0 with three passes of each repaired test and no skip in them

  Scenario: The lane proof PR changes only what P-78 allows
    Given PR #752 read live with its evidence comments, and a clean checkout of its head
    When the files the PR changes since its merge base with origin/main are listed
    Then they are the evidence README, src/go/loader/loader_test.go and added lane files, with no alone-gatetest- file but:
      | alone-gatetest-8ff61cc-20261223T0810Z.txt |
      | alone-gatetest-d923bf1-20261223T1654Z.txt |
    And the README change is the one Stage 3.13 paragraph
    And these are the gatetest- logs, and the block "Main repairs" has a P-124 (4) entry for each with its SHA-256 and the verdict its lines bear out:
      | gatetest-79a5ac4-20261219T0731Z.txt | passing                                    |
      | gatetest-c658001-20261221T2250Z.txt | passing                                    |
      | gatetest-8ff61cc-20261223T0727Z.txt | non-passing                                |
      | gatetest-8ff61cc-20261223T0810Z.txt | non-passing                                |
      | gatetest-d923bf1-20261223T1654Z.txt | failures outside the diff only (P-194 (9)) |
      | gatetest-1c7ce1d-20261224T0310Z.txt | non-passing                                |
      | gatetest-1c7ce1d-20261224T0401Z.txt | failures outside the diff only (P-194 (9)) |
      | gatetest-9d29921-20261224T1932Z.txt | passing                                    |
      | gatetest-6b7ea6b-20261226T1353Z.txt | passing                                    |
      | gatetest-ed6678f-20261227T0550Z.txt | passing                                    |
      | gatetest-50d2e0e-20261228T0727Z.txt | passing                                    |
    And each section of an added alone- file is entered where P-78 allows: in "Other failures seen" under its record and gate if its test passed alone, in a plan gap that places the section if it failed
    And these are its main-repair commits, with exactly these files, and the block "Main repairs" has an entry for each that names them and gives this reason:
      | 6d9b6ec93f15aedcc942ac2bca043ccb117df263 | harness-gate/coverage.go | #746 (3c1706b6) raised the package |
      | 9afce2e45f61f69f68474e787774233bdb919773 | harness-gate/coverage.go | internal/ui/modelpicker: 86.2% reaches 85%; remove its CoverageDebt entry |
      | 95103ffab3bbb4c7db9681d9b906d5cc945794f6 | harness-gate/coverage.go | internal/delegate/plan: 86% reaches 85%; remove its CoverageDebt entry |
      | f6c243209bd3cd21e49e68649ce2189582ab2ee2 | go/loader/loader_test.go | main's readFile retried only syscall.Errno(32) |
      | a09b8d8bde7640f2c4b410fb9addca2ef60b2a8b | testkit/browser/browser_test.go, testkit/browser/preflight.go | TestPreflightVersionFloorAndStartTimeout, win-79a5ac4-20261221T0903Z.txt line 323 (P-166 (2)) |
      | 14412d0099f095a68238747c4ddd8cc04cb9948d | testkit/browser/browser_test.go, testkit/browser/preflight.go | needed a real --version child to finish inside versionTimeout, 5 s |
      | 3431d29070de21de00efab27f5199c572a4757b2 | testkit/browser/browser_test.go, testkit/browser/preflight.go | the test passes a simulated runner |
      | aedfeb6a09d9c9c2f9751e3abb0ffba20f248790 | testkit/browser/browser_test.go, testkit/browser/preflight.go | starts the browser under one 10 s deadline |
      | 7f31e074fb498979a9169e38315d39f706992357 | harness-gate/lanediag_test.go, harness-gate/lanequeue_test.go | The owned failure of win-d923bf1-20261223T2106Z.txt |
      | 301621540f35a046d765915def8b5de90284069e | testkit/browser/browser_test.go, testkit/browser/preflight.go, harness-gate/lanediag_test.go, harness-gate/lanequeue_test.go, harness-gate/lanerun_test.go | main's bytes |
    And none of those commits removes a func Test, adds a t.Skip, or adds a line to coverage.go

  Scenario: The loader tests survive a missing file during a rename on Windows
    Given PR #752 read live with its evidence comments, and a clean checkout of its head
    When "GOWORK=off go -C src/go test -count=1 ./loader" runs there
    And its race-built test binary runs in 3 rounds of 12 copies at once, each with the two rename tests 40 times
    Then the package passes
    And each copy prints PASS and neither Windows file error
    And readFile retries on both Windows errors, at most 100 times
    And the commit f6c24320 changes comment, loop and lint lines of loader_test.go alone, and the block "Main repairs" names it

  Scenario: The pin deletion has its own check and the replacement E has its own Forge result
    Given PR #752 read live with its evidence comments, and a clean checkout of its head
    Then the commit 6d9b6ec9 deletes one line of coverage.go and changes no test file
    And the block "Main repairs" holds:
      | 6d9b6ec93f15aedcc942ac2bca043ccb117df263                            |
      | --- PASS: TestCoverageFloorOverMergedProfiles                       |
      | --- PASS: TestCheckFloorEdges                                       |
      | --- PASS: TestCoverageDeduplicatesAcrossPackagesAndKeepsEachPackage |
      | --- PASS: TestCoverageDebt (                                        |
      | --- PASS: TestCoverageDebtPerPlatform                               |
      | --- PASS: TestCoverageDebtEntriesArePinsUnderTheFloor               |
      | no TestChangedCoverage* test run, root ok, exit 0                   |
      | ran three times on 2026-12-16                                       |
      | ended panic: test timed out after 10m0s                             |
      | failed TestLanediagKeepsAnOrderDependentDeadlockOwn                 |
      | retry hit panic: test timed out after 30m0s                         |
      | R's test-file diff is empty                                         |
    And 6d9b6ec9, ac95daf4 and f72d427d are ancestors of 50d2e0e4^1
    And 50d2e0e4 is an evidence commit whose README holds "6d9b6ec9" and "f72d427d"
    And each launch entry of 50d2e0e shows runner-temp unset and a temp path of at most 63 bytes
    And its one gatetest log passes, was started before its first lane file, and is called passing in the block "Evidence commit E"
    And every first-parent commit of 12109f35..50d2e0e4 is listed in the block "Main repairs" with the mark of its class, and each one Forge gated with the result on it
    And the PR's branch changes nothing under tools/harness-gate, and no lane record of 12109f3 exists

  Scenario: `c658001d` stays ended and E 3 holds the repairs of Stages 21.1, 21.3 and 21.4 with fresh counts (P-186, P-196, P-203)
    Given PR #752 read live with its evidence comments, and a clean checkout of its head
    Then no file of c658001 was added after 9aeabd0c
    And the evidence holds:
      | c658001d ends at P-157 (4a) (iv) (P-186 (1)); nothing accepted.            |
      | ### Settled plan gap (Forge iteration 52): settled by P-186                |
      | ### Settled plan gap (Forge iteration 59): settled by P-196                |
      | E 3 append 8ff61cc7a60c2d0f8855c663886006c2f1188379 (P-186 (3))            |
      | E 3 S214 append f73d6957f3b6580afd535526b923534c0b582a8b (P-196)           |
      | E 3 S213 append d923bf1dc07aa91d2262c81aea1ae97f2a763085 (P-203)           |
      | E 3 d923bf1dc07aa91d2262c81aea1ae97f2a763085 (P-186 (3))                   |
      | ended, not confirmed (P-196)                                               |
      | ended, not confirmed (P-203)                                               |
      | review correction (P-203) of 14412d0099f095a68238747c4ddd8cc04cb9948d      |
      | --ticket d923bf1-win                                                       |
    And 8ff61cc7 is an evidence commit whose README holds "S21 1da516e6 (P-186)"
    And f73d6957 is an evidence commit whose README holds "S214 23a8d103 (P-196)"
    And d923bf1d is an evidence commit whose README holds "S213 5ccc0025 (P-203)"
    And 8ff61cc7, f73d6957, 1da516e6, ac95daf4, 23a8d103, 4d67b90a and 5ccc0025 are ancestors of d923bf1d
    And "context/skill/fsprovider" is not in tools/harness-gate/coverage.go at d923bf1d
    And the files under runs/ that hold "-8ff61cc-" are:
      | alone-gatetest-8ff61cc-20261223T0810Z.txt |
      | gatetest-8ff61cc-20261223T0727Z.txt       |
      | gatetest-8ff61cc-20261223T0810Z.txt       |
    And no file under runs/ holds "-14412d0-" or "-3431d29-"
    And the blocks "Lanes" and "Lock refusals" have a section "#### E 3 d923bf1 (P-186 (3))"
    And the lane records of d923bf1 are named there, sealed, and name their commit and their own file
    And the block "Lock refusals" starts the counts of d923bf1d at zero, and its entries number from 1 and give the held refusals it counts
    And the attempts on d923bf1d count from 1 in launch entries after that commit, each with its ticket, one lanerun log that acquired the lock and at most one record
    And no main repair in d923bf1d touches a package that Stages 21.1 to 21.4 repaired

  Scenario: `1c7ce1d4` stays ended and the P-219 E holds both repairs with fresh counts
    Given PR #752 read live with its evidence comments, and a clean checkout of its head
    Then the evidence holds:
      | P-219 append dbd8188f78771b55c1797a0ea3fdd668199eb491                                 |
      | P-219 E dbd8188f78771b55c1797a0ea3fdd668199eb491                                      |
      | ### Settled plan gap (turn of 2026-12-24 00:30 PT): settled by P-219                  |
      | ### Settled plan gap (turn of 2026-12-25 15:43 PT): settled by P-238                  |
      | --ticket dbd8188-win                                                                  |
    And the sections of 1c7ce1d in the block "Lanes" give its lane records, and WSL where it never ran, these final marks:
      | win-1c7ce1d-20261224T0529Z.txt | `tries ended (P-157 (4a) (iv))`; tries ended (P-157 (4)); not accepted |
      | WSL                            | `not run`                                                              |
    And dbd8188f is an evidence commit whose README holds "S222 fdd46771 (P-219)"
    And the first 3 of the five checks passed on the parent of dbd8188f, before the edit
    And fdd46771, 70811a2e, 42213cbd and 5ccc0025 are ancestors of dbd8188f^1
    And "time\.Sleep" is not in src/harness/test/e2e/harness-DSH-M5/evidence_record_repair_recovery_share_manual_check_row_repair_on_main_test.go at dbd8188f
    And the win-, wsl- and alone- files of 1c7ce1d are:
      | alone-win-1c7ce1d-20261224T0529Z.txt |
      | win-1c7ce1d-20261224T0529Z.txt       |
    And the blocks "Lanes" and "Lock refusals" have a section "#### E dbd8188 (P-219)"
    And the lane records of dbd8188 are named there, sealed, and name their commit and their own file
    And the block "Lock refusals" starts the counts of dbd8188f at zero, and its entries number from 1 and give the held refusals it counts
    And the attempts on dbd8188f count from 1 in launch entries after that commit, each with its ticket, one lanerun log that acquired the lock and at most one record

  Scenario: `9d299219` stays ended and the P-235 E holds the append budget repair with fresh counts
    Given PR #752 read live with its evidence comments, and a clean checkout of its head
    Then the evidence holds:
      | P-235 append da272a7c4c5522fde4afb14fdafa0f1c55e44156                                 |
      | P-235 E da272a7c4c5522fde4afb14fdafa0f1c55e44156                                      |
      | ### Settled plan gap (turn of 2026-12-25 11:14 PT): settled by P-235                  |
      | --ticket da272a7-win                                                                  |
    And the sections of 9d29921 in the block "Lanes" give its lane records, and WSL where it never ran, these final marks:
      | win-9d29921-20261225T0158Z.txt          | `qualifying`; tries ended (P-157 (4)); not accepted                    |
      | wsl-9d29921-20261225T1630Z.txt          | `tries ended (P-157 (4a) (iv))`; tries ended (P-157 (4)); not accepted |
      | wsl-9d29921-20261225T1630Z-rehearse.txt | `tries ended (P-157 (4a) (iv))`; tries ended (P-157 (4)); not accepted |
    And da272a7c is an evidence commit whose README holds "S225 f8012e3e (P-235)"
    And the first 4 of the five checks passed on the parent of da272a7c, before the edit
    And f8012e3e, 1d2c98a5 and fdd46771 are ancestors of da272a7c^1
    And the win-, wsl- and alone- files of 9d29921 are those that 63a2242d added
    And the five checks on da272a7c are quoted in order, each with "exit: 0", and ended before its first lane file
    And the blocks "Lanes" and "Lock refusals" have a section "#### E da272a7 (P-235)"
    And the lane records of da272a7 are named there, sealed, and name their commit and their own file
    And the block "Lock refusals" starts the counts of da272a7c at zero, and its entries number from 1 and give the held refusals it counts
    And the attempts on da272a7c count from 1 in launch entries after that commit, each with its ticket, one lanerun log that acquired the lock and at most one record

  Scenario: `ed6678fb` is superseded and the P-253 E holds `main`'s versions of the conflicting files with fresh counts
    Given PR #752 read live with its evidence comments, and a clean checkout of its head
    Then the evidence holds:
      | P-253 append 50d2e0e479872f25feacc02e99b2a8c34d161d96                                              |
      | P-253 E 50d2e0e479872f25feacc02e99b2a8c34d161d96                                                   |
      | Settled plan gap: settled by P-253 (#                                                              |
      | Windows 0 of 3, WSL 0 of 3, held refusals 0 of 6                                                   |
      | Nothing is carried over from ed6678fb                                                              |
    And the sections of ed6678f in the block "Lanes" give its lane records, and WSL where it never ran, these final marks:
      | win-ed6678f-20261227T1906Z.txt | `interruption, attempt 1: race toolchain (P-251); superseded (P-253); not accepted` |
      | WSL                            | `not run`                                                                           |
    And 50d2e0e4 is an evidence commit whose README holds "f20befe2" and "ff32d568"
    And f20befe2 and ff32d568 are ancestors of 50d2e0e4^1
    And 50d2e0e4 has main's bytes of testkit/browser and tools/harness-gate, and every merge after ed6678fb is Forge's
    And the files under runs/ that hold "-ed6678f-" are:
      | gatetest-ed6678f-20261227T0550Z.txt     |
      | lanerun-win-ed6678f-20261227T1906Z.txt  |
      | lockbusy-win-ed6678f-20261227T0642Z.txt |
      | win-ed6678f-20261227T1906Z.txt          |
    And the lane records of 50d2e0e are named there, sealed, and name their commit and their own file
    And the attempts on 50d2e0e4 count from 1 in launch entries after that commit, each with its ticket, one lanerun log that acquired the lock and at most one record

  Scenario: The alone runs on `50d2e0e4` decide whether Stage 3.13 needs R254 (P-254 (7))
    Given PR #752 read live with its evidence comments, and a clean checkout of its head
    When the "P-254 outcome of 50d2e0e4:" line of the block "Main repairs" is read, as its last "Update to part" entry leaves it
    Then it is one of the three outcomes of P-254 (7), and the end or the alone runs it names bear it out
    And what that outcome asks holds: 50d2e0e4 is still the last E and nothing of R254 is there, or the P-254 E holds R254 and replaces it

  Scenario: When R254 is needed, `50d2e0e4` is superseded and the P-254 E holds the repair of both failing tests
    Given PR #752 read live with its evidence comments, and a clean checkout of its head
    When the "P-254 outcome of 50d2e0e4:" line of the block "Main repairs" is read, as its last "Update to part" entry leaves it
    Then it is one of the three outcomes of P-254 (7), and the end or the alone runs it names bear it out
    And what that outcome asks holds: 50d2e0e4 is still the last E and nothing of R254 is there, or the P-254 E holds R254 and replaces it

  Scenario: The stage's long blocks are complete in their numbered parts (P-203 (8) to (12), P-258 (5))
    Given PR #752 read live with its evidence comments, and a clean checkout of its head
    Then the body and each evidence comment have at most 60000 characters
    And each evidence comment is on PR #752, starts with the heading of its pointer, and the parts of each block count from 1 to n in order
    And the last version of the body that holds the whole block, without its E 3 section, is the same source
    And E 3 opens part 4 of the block "Lanes", and one "E 3 <full hash> (P-186 (3))" line exists
    And the evidence holds:
      | ### Settled plan gap (Forge iteration 63, classification): settled by P-203 (# |
      | ### Settled plan gap (Forge iteration 63, Lanes block): settled by P-203 (#    |
      | Lanes split (P-203): source 121656 characters, SHA-256 759cd9333f953e8a4a91ae8bdd4d61de6ad34a0b659560ddefa18d744d20f1c8, parts 1 to 3, changes before the split: none |
    And the moved terminal report of 1c7ce1d ends part 3 of the block "Lanes", stands there once, and part 4 keeps only its first line and the line that says where it is
    And that report has 3694 characters with the SHA-256 P-258 (5) states, and is what part 4 held on 2026-12-25T18:37:55Z
    And without that report and its heading, parts 1 to 3 of the block "Lanes" rebuild to the source P-203 (9) fixes, 121656 characters with its SHA-256

  Scenario: Stage 3.13's looks cost its E nothing (P-246)
    Given PR #752 read live with its evidence comments, and a clean checkout of its head
    Then the block "Evidence commit E" names 50d2e0e4 as the current E
    And its refusal logs, its refusal entries and the held refusals its section of the block "Lock refusals" counts are the same number, at most six
    And each look line of 50d2e0e and of ed6678f gives the reason P-246 accepts for its hold or for no try, and names no log
    And the evidence holds:
      | Settled plan gap (turn of 2026-12-26 16:29 PT): settled by P-246 (# |
