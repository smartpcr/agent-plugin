@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-store-append-budget-test-repair-on-main @setup-inline
Feature: Store Append Budget Test Repair on Main (Stage 22.5, P-235)
  Stage 22.5 makes the store's append budget test read an append p95 over its budget against the disk it ran on.
  On Linux it also times a plain synced write after each append ("F-2 disk sync"), and the same appends to a store in
  /dev/shm ("F-2 append (no disk)"). No budget changes. "This stage's PR" is the stage's merged pull request and C the
  commit its Append budget repair (P-235) block names. <budget test> is
  src/harness/internal/session/store/sqlite/budget_test.go and <evidence file> is
  docs/stories/harness-DSH-M1/evidence/DH-S-7.md.
  Scenarios 1 to 3 need git and Go only, 2 and 3 in the lane's WSL distribution: the PR is merged, so the suite holds
  its head and C as constants, and scenario 4 checks both against the live PR as P-87 (3) (a) to (d) says. A missing
  WSL distribution or gh fails, it never skips.
  Scenarios 2 and 3 run in the budget gate's environment (P-194 (8)). The disk decides the exit code of scenario 3, so
  its steps require the result that fits the figures the run printed.
  The block also quotes three commands that go refused for its version before it built a test. They are no runs.

  Scenario: The append budget tells a slow disk from a slow store
    Given a clean checkout of this stage's PR head
    When "GOWORK=off go -C src/harness test -count=1 -v -run '^(TestAppendBudgetTellsASlowDiskFromASlowStore|TestMemoryAppendsTellsAFullFileSystemFromAStoreError)$' ./internal/session/store/sqlite" runs there
    And <budget test> is read there
    Then the command exits 0 with one "--- PASS: " line for each of the two tests
    And of the seven cases of TestAppendBudgetTellsASlowDiskFromASlowStore two are accepted: an append p95 at the budget, and one that a slow disk explains
    And five are refused: a slow store on a fast disk, a slow tail of the store on a slow disk, an excess larger than the disk explains, two syncs for each append on a slow disk, and an excess with no measurement without a disk
    And the refused slow tail has the append and disk figures of the accepted slow disk, and a p95 of 12 ms without a disk
    And the five cases of TestMemoryAppendsTellsAFullFileSystemFromAStoreError use a usable memory file system, report as unusable one that is missing, full before the run or full during it, and return a store error as an error when room is left
    And each of the five leaves nothing behind
    And budgetOpenP95 is 250 ms, budgetAppendP95Default 10 ms, budgetAppendP95OnWindows 30 ms and budgetAppendFlushP95 50 ms
    And TestBudgetStoreAppend compares "open p95" and "append+flush p95" with their constants, and calls t.Errorf when appendOverBudget returns true

  Scenario: A store with a slow tail still fails the append budget
    Given a clean checkout of C in the lane's WSL distribution
    And outside it, a copy of handles.go that delays every tenth append by 12 ms and the overlay file of P-235 (3) (c)
    When "GOWORK=off go -C src/harness test -v -count=1 -p=1 -timeout 25m -run '^TestBudgetStoreAppend$' ./internal/session/store/sqlite" runs there with "GOFLAGS=-overlay=<that overlay file>"
    Then it exits 1
    And its output holds a line with "append p95 = " and "over its budget of "
    And it holds an "F-2 disk sync" line
    And it holds an "F-2 append (no disk)" line whose p95 is at least 12 ms

  Scenario: A full memory file system leaves the append budget strict
    Given a clean checkout of C in the lane's WSL distribution
    When this command of P-235 (3) (e) runs there from the repository root:
      """
      unshare -rm sh -c 'mount -t tmpfs -o size=8m none /dev/shm && GOWORK=off go -C src/harness test -v -count=1 -p=1 -timeout 25m -run "^TestBudgetStoreAppend$" ./internal/session/store/sqlite'
      """
    Then its output holds an "F-2 append " line with n=1000 and an "F-2 disk sync" line
    And it holds one line with "F-2 no memory file system: " and "no space left on device"
    And it holds no "F-2 append (no disk)" line and no "append (no disk): " line
    And with an append p95 over 10 ms it exits 1 with an "append p95 = " error line, and otherwise it has no such line and exits 0 unless "open p95" or "append+flush p95" is over its budget

  Scenario: The repair is proved on both hosts and changes two files
    Given this stage's PR head with origin/main fetched
    And the PR's Append budget repair (P-235) block, which names C
    When "git merge-base --is-ancestor <C> <PR head>" is run
    And "git diff --numstat origin/main...<C>" is run, leaving out this stage's e2e files
    And "git rev-parse <C>:<path>" is run for the two paths
    Then the first exits 0
    And the numstat equals the one the block quotes and names only <budget test> with 215 added and 30 deleted lines and <evidence file> with 18 added and 0 deleted lines
    And the blob ids equal the block's and P-235 (2)'s
    And the block quotes P-235 (3) (a) with exit code 0, on Windows and in WSL each
    And it quotes a run of (b) with exit code 0 and three "--- PASS: TestBudgetStoreAppend (" lines, on Windows and in WSL each, and every other run of (b) with its failing line, none of which is an "append p95" line
    And it quotes (c) once, in WSL, with exit code 1 and its "append p95 = " and "F-2 append (no disk)" lines
    And it quotes (d) once, with exit code 0
    And it quotes (e) once, in WSL, with its "F-2 no memory file system: " line
