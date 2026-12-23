@story-harness:DSH-M5 @phase-plugin-attach-race-recovery @stage-attached-plugin-tools-declared-when-attach-returns @setup-inline
Feature: Attached Plugin Tools Declared When Attach Returns
  Stage 15.1 (P-146) diagnoses the load-sensitive failure of
  TestReleaseResumeDoesNotRestoreAnAttachedPlugin at line 316. Its PR
  description records the diagnostic commit (d), the class, the regression
  proof, the repeat proof on C and the coverage runs on M. These scenarios
  read that description with gh pr view and check it against git, the
  archived load sessions and fresh runs on both lane hosts.

  Scenario: The diagnostic commit changes only the failure message
    Given the commit (d) that the PR's Race (P-146) block names
    When git diff --name-only and git diff -U0 run between (d)~1 and (d), and (d)'s release_attach_test.go is searched for the line-315 condition
    Then the name list holds only src/harness/internal/boot/builtin/release_attach_test.go
    And every removed line belongs to the t.Fatalf call of old line 316, and the added lines hold "attach outcome: " and json.Marshal
    And the grep counts the line-315 condition once

  Scenario: The initial class follows from valid quoted load sessions, and any later class from a permitted move
    Given the PR's Race (P-146) block and its Repeat proof (P-146) block, read with gh pr view
    When the block's Initial class part is read against P-146 (2b) to (2d), and its Later class part, if any, against P-146 (2c)
    Then the block states exactly one initial class
    And each quoted load session is valid, with its wrapper times in order and the archived wrapper files, where this host holds them, matching its quotes
    And the class the valid sessions give is the class the block states
    And no Later class part exists, or exactly one moves from (N) or (S3) by a permitted move
    And in (N) and (S3) git diff --name-only origin/main...<head> lists no path except release_attach_test.go, p146_coverage_test.go files and a coverage.go entry

  Scenario: Attach returns only with its work done, and the healthy stub's tool is declared on return
    Given the head of this stage's branch and the class the Race (P-146) block records
    When git ls-files lists the attach_ready, attach_start, attach_declared and attach_empty test files at the head
    Then the class is (N) or (S3), so the block names no test T, package R or observable V and the class (P), (S1) and (S2) runs do not apply
    And the listing prints nothing

  Scenario: The failure is demonstrated before the fix and the regression test catches it
    Given the PR's Regression (P-146) block and the class the Race (P-146) block records
    When the block is read for its demonstration, hook chain, fix commit (f) and R*
    Then in (N) and (S3) the block states that no regression test exists
    And the head holds no hook patch under docs/stories/harness-DSH-M5/evidence and the stage's diff adds no test file but release_attach_test.go

  Scenario: Every own-diff staticcheck correction is confined to its finding and its sequence ends green, in every class
    Given the Regression (P-146) block's Staticcheck corrections record and the branch's head
    When git log --first-parent --no-merges --format=%H <d>..<head> -- src/harness runs, and the three diffs run for each row's hash
    Then every row's hash is printed by the log and is no hook-chain, fix or test-adding commit
    And every row quotes its findings once, changes only the named lines and ends its sequence with gates: green
    And every commit the log prints is a row of the record or a commit that changes only p146_coverage_test.go files

  Scenario: The resumed release keeps its attached plugin out, ten runs in a row on each host
    Given the PR's Repeat proof (P-146) block, the commit C that both its Windows and its WSL parts name, and the branch's head
    When P-156 (1)'s three checks for C against the head run
    And the release test with -count=10 and Stage 3.2's five-package command without its -skip, three times, run on C on the Windows lane host and in WSL
    Then both parts name the same C and each quotes, for every command, results that pass under P-151 (1)
    And each host prints 10 "--- PASS" and no "--- FAIL" for the release test
    And each host's three five-package runs pass under P-151 (0) and (1), each package alone
    And the commits after C are carried for C under P-156 (1) (i), (ii) and (iii)

  Scenario: The repair stays in its packages and changes no gate
    Given this stage's merged PR, its squash commit <s> and the Race (P-146) block's class
    When git diff --name-only <s>~1 <s> and git diff <s>~1 <s> -- tools/harness-gate run
    Then the first lists only src/harness/internal/boot/builtin/release_attach_test.go and the paths the class allows
    And the second prints nothing

  Scenario: Each host's recorded coverage runs on the measured commit show no judged failure, and its final run meets every floor or is settled by a named P-151 rule
    Given the Coverage (P-146) block read with gh pr view, the measured commit M it names and the branch's head with origin/main fetched
    When P-156 (1)'s checks for M against the head run, with (iv) when that diff lists a path under docs/stories/harness-DSH-M5/ or tools/harness-gate/test/
    And each host's recorded runs on M are read from the block
    And the read-only checks the block's verdicts cite are rerun on M on the host they name
    Then no run recorded on M exits 1 or prints a figure under its floor, and no (2B) run on M shows a failure of a named test
    And each host's final run on M exits 0 with exactly one changed-coverage line, for internal/boot/builtin
    And each final run is a complete figure at or above its floor, or a foreign not-judged run closed by P-151 (2A) whose (U1), (U2) and P-151 (0) checks print what the block quotes
    And each host has no limit run on M and its limit run label says none
    And the commits after M are carried for M under P-156 (1) (i) to (iv)
