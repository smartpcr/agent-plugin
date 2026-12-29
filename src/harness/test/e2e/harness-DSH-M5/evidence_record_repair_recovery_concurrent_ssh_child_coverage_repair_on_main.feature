@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-concurrent-ssh-child-coverage-repair-on-main @setup-inline
Feature: Concurrent SSH Child Coverage Repair on Main (Stage 22.15, P-261)
  Stage 22.15 gives each of the two programs that TestThreeConcurrentStreams starts at the same moment a coverage
  directory of its own. "The two coverage commands" are P-194 (8)'s for that test in internal/world/ssh, with
  "-test.count=100" in place of 3 and "-test.timeout=30m0s" in place of 10 minutes. They use a new output directory
  outside the checkout, whose covdata is the run's GOCOVERDIR and is empty at the start.
  The PR is merged, so the suite holds its head and its squash commit as constants, and scenario 4 checks the head against
  the live PR, read as P-87 (3) (a) to (d) says. A missing host or gh fails, it never skips.

  Scenario: Two SSH children started together no longer break the Windows coverage run
    Given a clean checkout of this stage's PR head on the Windows lane host
    When the two coverage commands run on Windows
    Then on Windows the build and the run exit 0
    And the Windows output has 100 "--- PASS: TestThreeConcurrentStreams" lines, no "--- FAIL:" line and no "coverage meta-data emit failed"
    And the Windows run's GOCOVERDIR holds 301 "covcounters.*" files, three for each run and one of the test program itself, and no "tmp.covmeta*" file

  Scenario: The same run stays green on Linux and the package's tests still pass
    Given a clean checkout of this stage's PR head inside the lane machine's WSL distribution
    When the two coverage commands run in WSL
    And "GOWORK=off go -C src/harness test -count=1 -timeout 30m ./internal/world/ssh/..." runs in WSL
    Then in WSL the build and the run exit 0
    And the WSL output has 100 "--- PASS: TestThreeConcurrentStreams" lines, no "--- FAIL:" line and no "coverage meta-data emit failed"
    And the WSL run's GOCOVERDIR holds 301 "covcounters.*" files, three for each run and one of the test program itself, and no "tmp.covmeta*" file
    And the package tests exit 0 with an "ok" line for each of the five packages

  Scenario: One test file changes and no check is weakened
    Given this stage's squash commit X, which is on the fetched origin/main and has the tree of the PR head, and its parent B
    When "git diff --numstat B X" runs, leaving out this stage's e2e files
    And conn_test.go is read at B and at X
    Then the only path is "src/harness/internal/world/ssh/conn_test.go"
    And no added line holds "t.Skip"
    And every "t.Error", "t.Errorf", "t.Fatal", "t.Fatalf" and "errs <-" line of TestThreeConcurrentStreams at B is still there at X, save that the one that calls terminal passes one more argument
    And the output that the run must give is still exactly "echo: ok\r\nbye\r\n"
    And the run and the terminal each get their own directory, and but for that the file is the one at B

  Scenario: The proof is quoted for both hosts on the pushed commit
    Given this stage's PR, read live, whose head X is the one the other scenarios check out, with origin/main fetched
    And its Concurrent child coverage repair (P-261) block, which names C4 and its merge base
    When "git merge-base --is-ancestor <C4> <X>" runs
    And "git diff --numstat origin/main...<C4>" runs
    Then C4 is X or an ancestor of it
    And the numstat equals the one the block quotes
    And the block quotes the two coverage commands, and (c1) on Windows at the merge base with its exit code and counts, whatever they are
    And it quotes (c2) at C4 with exit code 0, 100 passes, 0 failures, 0 "coverage meta-data emit failed" lines, 301 counter files and no "tmp.covmeta*" file on Windows and in WSL
    And it quotes (c3) at C4 with exit code 0 and an "ok" line for each of the five packages on both
