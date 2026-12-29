@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-sandbox-start-limits-in-tests-on-main @setup-inline
Feature: Sandbox Start Limits in Tests on Main (Stage 22.14, P-260)
  Stage 22.14 gives one-minute sandbox start limits to the tests in ten files. "This stage's PR" is its merged pull
  request. (s1) to (s4) are P-260 (2)'s commands. An overlay is a copy of that checkout's own
  internal/world/sandbox/launch/stage.go with "time.Sleep(8 * time.Second)" as the first statement of Main, which is
  P-260 (2)'s way to make every sandbox stage slow to start.
  Both overlay scenarios always run live, each command word for word, once in each checkout. (s4) takes 555 s, so its
  scenario stands last and its checkouts and runs start with the first scenario, beside the others: its steps wait for
  them. A missing host, tool or gh fails, it never skips.

  Scenario: A sandbox stage that is slow to start no longer fails the Windows tests
    Given two clean checkouts on the Windows lane host with lane Go 1.27.5, one of this stage's PR head and one of its merge base with origin/main
    And outside each its own overlay, which go reads and which delays the launch stage by 8 s
    When (s3) runs once in each
    Then the merge base exits 1 with one "--- FAIL:" line for each of the five tests P-260 names
    And the head exits 0 with one "--- PASS:" line for each of the five and for TestPwshExecutor, each at least 8 s long, so the delay was there

  Scenario: Ten test files change and the product keeps its limits
    Given this stage's PR head and its merge base with origin/main as X and B, and the squash commit and its parent as a second pair, with origin/main fetched
    When "git diff --numstat B X" runs for each pair, leaving out this stage's e2e files, and the changed files and local.go are read at both
    Then the only paths are the ten of P-260 (2)'s table
    And each place of that table passes "ProbeTimeout: time.Minute" and "LaunchTimeout: time.Minute" at X, and its two contexts are "2*time.Minute"
    And DefaultProbeTimeout and DefaultLaunchTimeout are "5 * time.Second" at both
    And no added line holds "t.Skip"
    And every t.Error, t.Errorf, t.Fatal, t.Fatalf and t.Skip line of B is still there at X

  Scenario: The proof is quoted for both hosts on the pushed commit
    Given this stage's PR, read live, whose head X is the one the other scenarios check out, with origin/main fetched
    And its Sandbox start limit repair (P-260) block, which names C3 and B
    When "git merge-base --is-ancestor <C3> <X>" and "git diff --numstat origin/main...<C3>" run
    Then C3 is X or an ancestor of it, and B is its merge base with origin/main
    And the numstat equals the one the block quotes
    And the block quotes (s1) with exit code 0 on Windows and three "--- PASS:" lines for each of the five tests, 15 in all
    And it quotes (s2) with exit code 0 on Windows and in WSL, and a "--- PASS: TestPwshExecutor" line on Windows
    And it quotes (s3) with exit code 1 at B and 0 at C3, there with a "--- PASS:" line for each of the five tests and TestPwshExecutor
    And it quotes (s4) with exit code 1 at B and 0 at C3, there with 0 lines of "cannot confine here"
    And its table gives the same seven exit codes, and it names no commit but C3 and B

  Scenario: A slow sandbox stage neither fails nor hides the Linux tests
    Given two clean checkouts under /tmp of the lane machine's WSL distribution with bubblewrap and lane Go 1.27.5, one of this stage's PR head and one of its merge base with origin/main
    And beside each its own overlay, which go reads and which delays the launch stage by 8 s
    When (s4) runs once in each
    Then the merge base exits 1 with tests that failed, not with a build that failed
    And the head exits 0 with one "--- PASS:" line for TestPersistentRunsUnderWorkspaceWrite and for TestConfinedHookCannotWriteOutsideTheWorkspace, each at least 8 s long
    And the head prints no line with "cannot confine here"
    And the checkouts and overlays under /tmp are gone
