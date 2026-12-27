@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-store-open-budget-test-repair-on-main @setup-inline
Feature: Store Open Budget Test Repair on Main (Stage 22.6, P-244)
  Stage 22.6 makes the store's open budget test read an open p95 over its budget against the disk it ran on. It opens
  100 new stores and times the same file work without a store after each ("F-2 open's disk work"). On Linux it opens
  100 more in /dev/shm ("F-2 open (no disk)"). No budget changes. "This stage's PR" is the stage's merged pull request
  and C the commit its Open budget repair (P-244) block names. <budget test> is
  src/harness/internal/session/store/sqlite/budget_test.go and <evidence file> is
  docs/stories/harness-DSH-M1/evidence/DH-S-7.md.
  Scenarios 1 and 2 need git and Go only, 2 in the lane's WSL distribution: the PR is merged, so the suite holds its
  head and C as constants, and scenario 3 checks both against the live PR as P-87 (3) (a) to (d) says. A missing WSL
  distribution or gh fails, it never skips.

  Scenario: The open budget tells a slow disk from a slow store
    Given a clean checkout of this stage's PR head
    When "GOWORK=off go -C src/harness test -count=1 -v -run '^TestOpenBudgetTellsASlowDiskFromASlowStore$' ./internal/session/store/sqlite" runs there
    And <budget test> is read there
    Then the command exits 0 with "--- PASS: TestOpenBudgetTellsASlowDiskFromASlowStore"
    And its eight cases are P-244 (2)'s table, each 90 samples of a median and 10 of a tail, in ms, with a budget of 250:
      | Case                                             | Open    | Disk work | No disk | memoryNeeded | Over |
      | at the budget                                    | 200/250 | 1/2       | none    | yes          | no   |
      | slow store on a fast disk                        | 30/300  | 20/40     | 10/20   | yes          | yes  |
      | slow disk                                        | 60/700  | 50/600    | 10/20   | yes          | no   |
      | slow disk, a system without a memory file system | 60/700  | 50/600    | none    | no           | no   |
      | slow disk, no usable memory file system          | 60/700  | 50/600    | none    | yes          | yes  |
      | slow tail of the store on a slow disk            | 60/700  | 50/600    | 10/500  | yes          | yes  |
      | slower than the disk explains                    | 60/900  | 50/200    | 10/20   | yes          | yes  |
      | slow median on a slow disk                       | 180/700 | 50/600    | none    | no           | yes  |
    And budgetOpenP95 is 250 ms, budgetAppendP95Default 10 ms, budgetAppendP95OnWindows 30 ms and budgetAppendFlushP95 50 ms
    And TestBudgetStoreAppend calls t.Errorf when openOverBudget returns true

  Scenario: A store whose opens have a slow tail still fails the open budget
    Given a clean checkout of C in the lane's WSL distribution
    And outside it, a copy of open.go that delays every tenth new store by 400 ms and the overlay file of P-244 (3) (c)
    When "GOWORK=off go -C src/harness test -v -count=1 -p=1 -timeout 25m -run '^TestBudgetStoreAppend$' ./internal/session/store/sqlite" runs there with "GOFLAGS=-overlay=<that overlay file>"
    Then it exits 1
    And its output holds a line with "open p95 = " and "over its budget of 250ms"
    And it holds an "F-2 open's disk work" line
    And it holds an "F-2 open (no disk)" line whose p95 is at least 400 ms

  Scenario: The open budget repair is proved on both hosts and changes two files
    Given this stage's PR head with origin/main fetched
    And the PR's Open budget repair (P-244) block, which names C
    When "git merge-base --is-ancestor <C> <PR head>" is run
    And "git diff --numstat origin/main...<C>" is run, leaving out this stage's e2e files
    Then the first exits 0
    And the numstat equals the one the block quotes and names only <budget test> with 147 added and 35 deleted lines and <evidence file> with 17 added and 0 deleted lines
    And the block quotes P-244 (3) (a) with exit code 0, on Windows and in WSL each
    And it quotes a run of (b) with exit code 0 and three "--- PASS: TestBudgetStoreAppend (" lines, on Windows and in WSL each, and before it on each host at most two other runs of (b), each with its failing line, none of which is an "open p95" line
    And it quotes (c) once, in WSL, with exit code 1, its "open p95 = " line and a p95 of at least 400 ms without a disk
    And it quotes (d) once, on Windows, with exit code 1, its "open p95 = " line and an open median of at least 600 ms
    And it quotes (e) once, with exit code 0
