@story-harness:DSH-M5 @phase-m5-entry-and-gate-scaffolding @stage-main-catalogue-and-persisted-notes-repair @setup-inline
Feature: Main Catalogue and Persisted Notes Repair (Stage 1.4)
  Stage 1.4 repairs main's catalogues, persisted notes and staticcheck findings, speeds up the
  gate's own tests, raises the test gate's per-package timeout, adds the lane tools (lanelock,
  lanerun, lanediag) and records its lane runs. It merged as PR #680. "This stage's branch head"
  is a fresh worktree of PR #680's head; "this stage's final evidence commit" is a fresh worktree
  of e3ae6ff8, the commit PR #680 names. Every `command` below runs with GOWORK=off. A command
  that may outlast the suite's deadline (a gate run, or a -timeout above what is left) runs live
  when the deadline allows; otherwise it replays the sha256-sealed record under testdata/m5cn/ of
  a live run of that exact command on that exact commit, on this host kind with lane Go 1.27.5,
  written by a run with M5CN_RECORD=1 outside Forge's iteration.

  @proof-golden @service-go-toolchain
  Scenario: Catalogues equal the committed reference
    Given this stage's branch head
    When `GOWORK=off go -C src/harness test -count=1 -v ./tools/catalog` runs
    Then it exits 0
    And the output holds "--- PASS: TestCataloguesEqualCommittedFiles"
    And the output holds "--- PASS: TestRunWritesTheCataloguesIntoOut"
    When `GOWORK=off go -C src/harness generate ./tools/catalog` runs
    Then it exits 0
    And `git status --porcelain docs/reference` prints nothing

  @service-go-toolchain
  Scenario: The staticcheck gate passes on both modules
    Given this stage's branch head
    When `GOWORK=off go -C tools/harness-gate run . --root ../.. --through staticcheck` runs
    Then it exits 0
    And the output holds "PASS staticcheck"
    And the output holds no "cordis/subscribe_test.go:120"
    And the output holds no "report_test.go:21"
    And the output holds no "policy.go:85"

  @service-repo-files
  Scenario: Every persisted shape has a note
    Given this stage's branch head
    When `GOWORK=off go -C src/harness test -count=1 -v -run ^TestInventory$ ./internal/session/store/allevents` runs
    Then it exits 0
    And the output holds "--- PASS: TestInventory"
    And the stage's diff adds exactly one persisted.notes line each for "approval/asked 2->2", "browser/state 0->1" and "grant/created 1->1"
    And `git diff --name-only origin/main...HEAD` lists only files this stage may touch

  @in-process
  Scenario: The self gate sets the variable for its go test only
    Given this stage's branch head
    When `GOWORK=off go -C tools/harness-gate test -count=1 -v -run ^(TestSelfGateSetsItsVariableForItsGoTestOnly|TestBudgetEnv)$ .` runs
    Then it exits 0
    And the output holds "--- PASS: TestSelfGateSetsItsVariableForItsGoTestOnly"
    And the output holds "--- PASS: TestBudgetEnv"

  # P-52: Forge's per-iteration command, with its skip list (TestRepositoryPassesEveryGate is left
  # out, as Forge leaves it out). Replayed from testdata/m5cn/run-e3ae6ff-8d2e2c43.txt; the older
  # run-e3ae6ff-ad2936cb.txt of the bare command is superseded and not read.
  @service-windows-host
  Scenario: Forge's per-iteration test run of the gate module passes within its limit
    Given the shared Windows lane machine
    And a fresh clean git worktree of this stage's final evidence commit
    And "DSH_GATE_SELF" is unset
    When `GOWORK=off go -C tools/harness-gate test -count=1 -timeout 30m -p=8 -skip '^(TestBudget|TestStageFailureBeforeReadyReprobesOnce$|TestRepositoryPassesEveryGate$)' ./...` runs
    Then it exits 0
    And the output holds no "panic: test timed out"
    And the "ok" line of "github.com/smartpcr/agent-plugin/tools/harness-gate" reports at most 1200 seconds
    And the output holds an "ok" line for "github.com/smartpcr/agent-plugin/tools/harness-gate/variants"

  @service-windows-host
  Scenario: The self gate's own bound leaves headroom on Windows
    Given the shared Windows lane machine
    And a fresh clean git worktree of this stage's final evidence commit
    When `DSH_GATE_SELF=1 GOWORK=off go -C tools/harness-gate test -tags= -count=1 -timeout <selfTimeout> -skip ^TestRepositoryPassesEveryGate$ ./...` runs
    Then it exits 0
    And the output holds no "panic: test timed out"
    And selfTimeout in "tools/harness-gate/gates.go" is at least 30 minutes
    And the "ok" line of "github.com/smartpcr/agent-plugin/tools/harness-gate" reports at most two thirds of selfTimeout

  # P-46 (operator's answer A to win-lane-e3ae6ff8) accepts this one record, which ends
  # "failed 3: test coverage budget"; P-1's merge-ready test reads it on those terms only.
  @proof-golden
  Scenario: The Windows lane passes the self gate
    Given this stage's committed "win-e3ae6ff-20261212T0051Z.txt" record of its final evidence commit
    When its output section is read
    Then it holds a line starting "harness-gate: PASS self ("
    And it holds no line containing "panic: test timed out"
    And its last line is "harness-gate: PASSED all <n> gates", or the ending P-46 accepts for this record

  @service-go-toolchain
  Scenario: The core browser tests still run after the variants repair
    Given this stage's final evidence commit
    When `GOWORK=off go -C src/harness test -count=1 -v -run TestWebsiteGrantPerOrigin|TestBrowserToolWithNoProvider ./internal/tools/core` runs
    Then it exits 0
    And the output holds "--- PASS: TestWebsiteGrantPerOrigin"
    And the output holds "--- PASS: TestBrowserToolWithNoProvider"
    When `GOWORK=off go -C tools/harness-gate test -count=1 ./variants ./acceptance` runs
    Then it exits 0
    And the output holds an "ok" line for "github.com/smartpcr/agent-plugin/tools/harness-gate/variants"
    And the output holds an "ok" line for "github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
    And `git ls-files src/harness/internal/tools/core/*_scenario_test.go` prints nothing
    And "src/harness/internal/tools/core/browser_tools_test.go" exists with no "//go:build" line
    And `git diff --name-only origin/main...HEAD -- tools/harness-gate/acceptance` prints nothing
    And "//dsh:test DH-T-MEDIA-11" sits directly above "func TestWebsiteGrantPerOrigin" under "src/harness/internal/tools/core"

  @in-process
  Scenario: The test gate gives each package 30 minutes
    Given this stage's branch head
    When `GOWORK=off go -C tools/harness-gate test -count=1 -v -run ^TestTestGateGivesEachPackage30Minutes$ .` runs
    Then it exits 0
    And the output holds "--- PASS: TestTestGateGivesEachPackage30Minutes"

  @proof-golden
  Scenario: archtest and cli pass within the test gate's timeout in the Windows lane
    Given this stage's committed "win-e3ae6ff-20261212T0051Z.txt" record of its final evidence commit
    When its "test" gate output is read
    Then it holds exactly one "ok" line for "github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
    And it holds exactly one "ok" line for "github.com/smartpcr/agent-plugin/src/harness/internal/cli"
    And it holds no line containing "panic: test timed out"
    And no "FAIL" package result names "github.com/smartpcr/agent-plugin/src/harness/internal/archtest" or "github.com/smartpcr/agent-plugin/src/harness/internal/cli"

  @in-process
  Scenario: The test gate keeps passing package durations
    Given this stage's branch head
    When `GOWORK=off go -C tools/harness-gate test -count=1 -v -run ^TestTestGatePrintsPassingPackageDurations$ .` runs
    Then it exits 0
    And the output holds "--- PASS: TestTestGatePrintsPassingPackageDurations"

  @service-repo-files
  Scenario: The PR durations come from both lane records
    Given PR #680's description read through gh
    And this stage's committed records "win-e3ae6ff-20261212T0051Z.txt" and "wsl-e3ae6ff-20261212T0216Z.txt"
    When the archtest and cli "ok" lines of each record's "test" gate are read
    Then both records hold both lines
    And the PR description lists the four durations, each naming its record's file

  @service-go-toolchain
  Scenario: The timeout repair keeps every test
    Given this stage's final evidence commit
    And a fresh git worktree of its merge base with origin/main
    When `GOWORK=off go -C src/harness test -list .* ./internal/archtest ./internal/cli` runs on both
    Then every test name listed on the merge base is listed on the head
    When `GOWORK=off go -C tools/harness-gate test -list .* .` runs on both
    Then every test name listed on the merge base is listed on the head
    And `git diff --name-only origin/main...HEAD -- src/harness/internal/archtest src/harness/internal/cli` lists only "_test.go" files directly in those directories, "src/harness/internal/cli/admin.go" and "go.mod" files under "src/harness/internal/archtest/testdata/"
    And `git diff -U0 origin/main...HEAD -- src/harness/internal/archtest/testdata` holds no added or removed line other than "-go 1.27.4" and "+go 1.27.5"

  @service-go-toolchain
  Scenario: An admin command writes nothing after it returns
    Given this stage's final evidence commit
    When `GOWORK=off go -C src/harness test -count=1 -v -run ^TestAdminCommandWritesNothingAfterItReturns$ ./internal/cli` runs
    Then it exits 0
    And the output holds "--- PASS: TestAdminCommandWritesNothingAfterItReturns"
    And "//dsh:test DH-T-CLI-16" sits directly above "func TestAdminCommandWritesNothingAfterItReturns" under "src/harness/internal/cli"
    And every hunk of `git diff -U0 origin/main...HEAD -- src/harness/internal/cli/admin.go` falls inside "func (t *adminTree) unload()" or its doc comment

  @service-tempfs
  Scenario: The lane lock sets itself up in a fresh directory
    Given this stage's branch head
    And the harness-gate binary built from it
    When lanerun runs a marker-writing child with "--wait 5s --hold 60s" on a lock path whose parents do not exist
    Then lanerun exits 0
    And both parent directories, the lock file and the marker exist
    And the lanerun log holds "lanerun: acquired after"
    And the lanerun log ends with a "sha256:" line equal to the SHA-256 of its preceding bytes
    When lanerun runs a marker-writing child with "--wait 5s --hold 60s" on the same lock path
    Then lanerun exits 0
    And the lanerun log holds "lanerun: acquired after 0.0 s"
    When `GOWORK=off go -C tools/harness-gate test -count=1 -v -run ^(TestLanerunSetsUpTheLockInAFreshDirectory|TestLaneLockSetsItselfUpInAFreshDirectory)$ .` runs
    Then it exits 0
    And the output holds "--- PASS: TestLanerunSetsUpTheLockInAFreshDirectory"
    And the output holds "--- PASS: TestLaneLockSetsItselfUpInAFreshDirectory"

  @service-tempfs
  Scenario: A lock set-up failure ends at once and starts nothing
    Given this stage's branch head
    And the harness-gate binary built from it
    When lanerun runs a marker-writing child with "--wait 60s --hold 60s" on a lock path whose parent is a regular file
    Then lanerun exits 120 within 5 seconds
    And the lanerun log holds "lanerun: lock error:"
    And the marker does not exist
    When `GOWORK=off go -C tools/harness-gate test -count=1 -v -run ^(TestLanerunLockSetUpFailureStartsNothing|TestLaneLockSetUpErrorsAreNotRetried|TestLanediagStopsOnALockOrTreeError)$ .` runs
    Then it exits 0
    And the output holds "--- PASS: TestLanerunLockSetUpFailureStartsNothing"
    And the output holds "--- PASS: TestLaneLockSetUpErrorsAreNotRetried"
    And the output holds "--- PASS: TestLanediagStopsOnALockOrTreeError"

  @service-tempfs
  Scenario: A busy lock is given up at the wait deadline
    Given this stage's branch head
    When `GOWORK=off go -C tools/harness-gate test -count=1 -v -run ^(TestLanerunGivesUpABusyLockAtTheWait|TestLaneLockBusyGivesUpAtTheWait)$ .` runs
    Then it exits 0
    And the output holds "--- PASS: TestLanerunGivesUpABusyLockAtTheWait"
    And the output holds "--- PASS: TestLaneLockBusyGivesUpAtTheWait"

  @service-windows-host
  Scenario: The hold deadline kills the whole tree before releasing the lock
    Given the shared Windows lane machine
    And this stage's branch head
    When `GOWORK=off go -C tools/harness-gate test -count=1 -v -run ^TestLanerunKillsTheWholeTreeBeforeReleasingTheLock$ .` runs
    Then it exits 0
    And the output holds "--- PASS: TestLanerunKillsTheWholeTreeBeforeReleasingTheLock"
    And the output holds no "--- SKIP"

  @service-linux-wsl
  Scenario: A detached Linux grandchild dies at the supervisor's deadline and an unrelated process lives
    Given the WSL lane's Linux distribution
    And this stage's branch head
    When `GOWORK=off go -C tools/harness-gate test -count=1 -v -run ^(TestSupervisorSweepsADetachedGrandchild|TestSupervisorEndsAtEndOfInput|TestSupervisorKillsOnlyMatchingLeftovers)$ .` runs on Linux
    Then it exits 0
    And the output holds "--- PASS: TestSupervisorSweepsADetachedGrandchild"
    And the output holds "--- PASS: TestSupervisorEndsAtEndOfInput"
    And the output holds "--- PASS: TestSupervisorKillsOnlyMatchingLeftovers"
    And the output holds no "--- SKIP"

  @service-repo-files
  Scenario: A diagnosis repeats the lane's test order
    Given this stage's branch head
    When `GOWORK=off go -C tools/harness-gate test -count=1 -v -run ^(TestParsePackageResultsTakesTheSeedAndTimeoutOfEachPackage|TestLanediagClassesEveryTimeout|TestLanediagClassesTheCommittedTwoTimeoutRecord)$ .` runs
    Then it exits 0
    And the output holds "--- PASS: TestLanediagClassesEveryTimeout/no_seed_runs_the_commit_with_-shuffle=on_and_is_never_load"
    And the output holds "--- PASS: TestLanediagClassesTheCommittedTwoTimeoutRecord/a_same-commit_command_with_another_seed"
    And the output holds "--- PASS: TestLanediagClassesTheCommittedTwoTimeoutRecord/a_same-commit_command_with_-shuffle=on_for_a_record_seed"
    And the output holds "--- PASS: TestParsePackageResultsTakesTheSeedAndTimeoutOfEachPackage"

  @service-go-toolchain
  Scenario: An order-dependent deadlock stays code-caused
    Given this stage's branch head
    When `GOWORK=off go -C tools/harness-gate test -count=1 -v -run ^TestLanediagKeepsAnOrderDependentDeadlockOwn$ .` runs
    Then it exits 0
    And the output holds "--- PASS: TestLanediagKeepsAnOrderDependentDeadlockOwn"
    And the output holds no "--- SKIP"

  @service-repo-files
  Scenario: The merge base counts only a reproduced timeout as main
    Given this stage's branch head
    When `GOWORK=off go -C tools/harness-gate test -count=1 -v -run ^TestLanediagClassesEveryTimeout$ .` runs
    Then it exits 0
    And the output holds "--- PASS: TestLanediagClassesEveryTimeout/a_pass_over_the_bar_goes_to_the_base,_which_reproduces_it:_main"
    And the output holds "--- PASS: TestLanediagClassesEveryTimeout/a_failure_on_the_commit_that_the_base_passes_is_own"
    And the output holds "--- PASS: TestLanediagClassesEveryTimeout/a_kill_at_the_hold_deadline_on_the_base_is_own"
    And the output holds "--- PASS: TestLanediagClassesEveryTimeout/a_timeout_on_the_base_that_is_then_killed_at_the_hold_is_own"

  @service-repo-files
  Scenario: One own timeout makes the whole run not load-interrupted
    Given this stage's branch head
    When `GOWORK=off go -C tools/harness-gate test -count=1 -v -run ^TestLanediagClassesTheCommittedTwoTimeoutRecord$ .` runs
    Then it exits 0
    And the output holds "--- PASS: TestLanediagClassesTheCommittedTwoTimeoutRecord/one_own_timeout_makes_the_run_not_load-interrupted"
    And the output holds "--- PASS: TestLanediagClassesTheCommittedTwoTimeoutRecord/a_wait_expiry_on_the_first_leaves_the_run_undiagnosed"
    And the output holds "--- PASS: TestLanediagClassesTheCommittedTwoTimeoutRecord/both_load_with_a_third_failure_outside_the_diff"
    And the output holds "--- PASS: TestLanediagClassesTheCommittedTwoTimeoutRecord/both_load_with_a_third_failure_inside_the_diff"
    And the output holds "--- PASS: TestLanediagClassesTheCommittedTwoTimeoutRecord/load-interrupted_over_an_own_class"

  @service-repo-files
  Scenario: An own class found before a diagnosis wait expiry wins over the expiry
    Given this stage's branch head
    When `GOWORK=off go -C tools/harness-gate test -count=1 -v -run ^(TestLanediagClassesEveryTimeout|TestLanediagNumbersAttemptsAndKeepsItsBound|TestLanediagCheckRecomputesEveryClass)$ .` runs
    Then it exits 0
    And the output holds "--- PASS: TestLanediagClassesEveryTimeout/an_own_class_before_the_expiry_decides_the_verdict"
    And the output holds "--- PASS: TestLanediagClassesEveryTimeout/a_wait_expiry_leaves_that_package_and_every_later_one_undiagnosed"
    And the output holds "--- PASS: TestLanediagNumbersAttemptsAndKeepsItsBound"
    And the output holds "--- PASS: TestLanediagCheckRecomputesEveryClass/a_verdict_the_classes_do_not_give"

  @service-repo-files
  Scenario: Repeated wait expiries keep every attempt's evidence and stop at three
    Given this stage's branch head
    When `GOWORK=off go -C tools/harness-gate test -count=1 -v -run ^(TestLanediagNumbersAttemptsAndKeepsItsBound|TestLanediagCheckRecomputesEveryClass)$ .` runs
    Then it exits 0
    And the output holds "--- PASS: TestLanediagNumbersAttemptsAndKeepsItsBound"
    And the output holds "--- PASS: TestLanediagCheckRecomputesEveryClass/a_diagnosis_file_removed"
    And the output holds "--- PASS: TestLanediagCheckRecomputesEveryClass/a_run_after_the_third_attempt"

  @proof-golden
  Scenario: Every committed classification recomputes from committed files
    Given this stage's branch head
    When `GOWORK=off go -C tools/harness-gate run . lanediag --check --out ../../docs/stories/harness-DSH-M1/evidence/runs` runs
    Then it exits 0
    And every committed "load" class has a same-commit diagnosis with "exit: 0", its package's "ok" line, an elapsed of at most 900 seconds, its record's seed and a "lanerun: acquired after" line

  @service-repo-files
  Scenario: Attempts of a lane on one commit stop at three
    Given this stage's branch head
    When the committed gate records, lanerun logs and class files are grouped by lane and commit
    Then no group has more than three attempts
    And no group has a file after a lanerun exit 120 or 123
    And no committed "run load-interrupted" class file holds an "own" or "undiagnosed" line
    And "win-cdea0ec-20261211T0811Z.txt" is committed with its diagnosis and class files
    And for every "own" class of a commit C the final evidence commit differs from C and descends from it

  @service-repo-files
  Scenario: The browser lane is named and its files are untouched
    Given PR #680's description read through gh
    And this stage's branch head
    When the "Browser lane (P-47)" block of the description is read
    Then the block names a "harness-browser-lane" run whose head SHA is the PR head, with its conclusion and its failed tests
    And `git diff --name-only origin/main...HEAD -- src/harness/internal/testkit/web src/harness/internal/host/routes/workspaces` prints nothing

  @service-repo-files
  Scenario: The e3ae6ff8 Windows record is accepted on P-46's terms
    Given PR #680's description read through gh
    And this stage's branch head
    And this stage's committed "win-e3ae6ff-20261212T0051Z.txt" record of its final evidence commit
    When its output section is read
    Then its failed gates are exactly "test coverage budget"
    And its "test" and "coverage" gate failures name only "TestPersistentTimeoutInterruptsAndKeepsTheShell"
    And its "budget" gate failure names only "TestBudgetStoreAppend"
    And the committed "wsl-e3ae6ff-20261212T0216Z.txt" record ends "harness-gate: PASSED all 14 gates"
    When the "Accepted failures (P-45, P-46)" block of the description is read
    Then the block shows "TestPersistentTimeoutInterruptsAndKeepsTheShell" run alone on "e3ae6ff8" with "-count=3" and 3 passes out of 3
    And the block shows "TestBudgetStoreAppend" run alone on "e3ae6ff8" with "-count=3" and 3 passes out of 3
    And P-51 part 1's head condition holds for the PR head "1807d9cc"

  @service-repo-files
  Scenario: The operator's commit is off this stage's branch
    Given this stage's branch head
    When `git diff --name-only 7f7840a4 HEAD -- $(git diff --name-only 7f7840a4 52cbb5cc)` runs
    Then it prints nothing or only "tools/harness-gate/README.md"
    And in that case `git diff 7f7840a4 HEAD -- tools/harness-gate/README.md` holds none of the "+" lines of `git diff 7f7840a4 52cbb5cc -- tools/harness-gate/README.md`
    When P-51 part 2's review-fix check runs
    Then it prints exactly "tools/harness-gate/README.md", "tools/harness-gate/lanediag.go" and "tools/harness-gate/lanediag_test.go"
    And "src/harness/internal/ui/feedbackui/testdata/form.golden" is absent from the tree
    And `git log --format=%s 52cbb5cc..HEAD` holds the line "Revert "fix test gate""

  @service-repo-files
  Scenario: The post-pass gate failure is recorded and changes no code
    Given PR #680's description read through gh
    And this stage's branch head
    When the "Forge post-pass test gate" block of the description is read
    Then the block holds "TestSessionNewRollsBackAFailedMCPServer"
    And the block holds "FAIL\tgithub.com/smartpcr/agent-plugin/src/harness/internal/wire/acpserver"
    And the block holds "git diff --name-only origin/main...HEAD -- src/harness/internal/wire` prints nothing"
    And the block holds 3 "--- PASS: TestSessionNewRollsBackAFailedMCPServer" lines
    And the block holds "ok  \tgithub.com/smartpcr/agent-plugin/tools/harness-gate\t"
    And the block holds "exit: 0"
    And the block holds "panic-lines: 0"
    And `git diff --name-only origin/main...HEAD -- src/harness/internal/wire` prints nothing
    When P-51 part 1's head condition is checked for the PR head "1807d9cc"
    Then the head condition holds
