@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-browser-and-sandbox-start-limit-test-repair-on-main @setup-inline
Feature: Browser and Sandbox Start Limit Test Repair on Main (Stage 22.12, P-257)
  Stage 22.12 gives two tests a start limit that a loaded host can keep. "This stage's PR" is its merged pull request.
  (r1) to (r5) are P-257 (2)'s commands, word for word. "The browser test" is
  "GOWORK=off go -C src/harness test -overlay <file> -count=1 -v -run '^TestDeafBrowserIsStopped$' ./internal/x/browsercdp".
  Scenarios 1 to 3 run on the Windows lane host with git and Go only: the PR is merged, so the suite holds its head as a
  constant, and scenario 4 checks that against the live PR, read as P-87 (3) (a) to (d) says. A missing host or gh fails,
  it never skips.

  Scenario: A browser that is late to start no longer fails the test
    Given a clean checkout of this stage's PR head on the Windows lane host
    And outside it a copy of deaf_test.go at the merge base with origin/main and one at the head, each with "time.Sleep(20 * time.Second)" directly before "child := exec.Command(os.Args[0])" and its own overlay file
    When the browser test runs once with each copy
    Then the merge base's copy exits 1 with "the browser did not start" as its one error
    And the head's copy exits 0 with "--- PASS: TestDeafBrowserIsStopped", after more than a minute and so in its second round

  Scenario: The test still catches a browser that is left running
    Given a clean checkout of this stage's PR head on the Windows lane host
    And outside it a copy of browsercdp.go in which Open's error return is "browser.Unavailable(cause)" alone, without p.stop, and its overlay file
    When the browser test runs with that copy, and what still runs once it has returned is stopped by its pid and start when the suite ends
    And the same command runs without "-overlay"
    Then the run with the copy exits 1 with two lines "process <pid> of the browser still runs (<start>)", one "profiles left" line and no other error
    And once it had returned, neither pid had its printed start
    And the run without "-overlay" exits 0 with "--- PASS: TestDeafBrowserIsStopped"

  Scenario: The sandbox test runs with one-minute limits and passes
    Given a clean checkout of this stage's PR head on the Windows lane host
    When (r2) runs there
    And component_windows_test.go is read there
    Then (r2) exits 0 with three "--- PASS: TestComponentGrantsWithDatabaseProvidedAfterLoad" lines and no "--- SKIP:"
    And the test passes "local.Config" with "ProbeTimeout: time.Minute" and "LaunchTimeout: time.Minute"

  Scenario: Two test files change and the proof is quoted for both hosts
    Given this stage's PR, read live, whose head X is the one the other scenarios check out, with origin/main fetched
    And its Start limit repair (P-257) block, which names C2
    When "git merge-base --is-ancestor <C2> <X>" runs
    And "git diff --numstat origin/main...<X>" runs, leaving out this stage's e2e files
    Then C2 is X or an ancestor of it
    And the only paths are deaf_test.go of browsercdp and component_windows_test.go of the sandbox, and the numstat equals the one the block quotes for C2
    And no added line holds "t.Skip"
    And every assertion of both files at the merge base is still there, under the same conditions
    And the block quotes (r1) and (r3) with exit code 0 on Windows and in WSL, and (r2) with exit code 0 on Windows
    And it quotes (r4): the merge base's copy with exit code 1 and "the browser did not start", C2's copy with exit code 0 and a pass
    And it quotes (r5) with exit code 1, two "still runs" lines and one "profiles left" line, and for each of the two processes a cleanup answer that is not "left"
    And its table gives the same eight exit codes, and it names no commit but C2 and the merge base
