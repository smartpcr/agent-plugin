@story-harness:DSH-M5 @phase-rehearsal-finding-repair-recovery @stage-built-program-cleanup-wait-repair-on-main @setup-inline
Feature: Built program cleanup wait repair on main
  Stage 23.4 (P-278): dshbin's clean-up waits for a dsh.exe that Windows releases late.
  X is this stage's PR head, M its merge base with origin/main, C the commit the ten runs were made at.
  After a review fix (P-276 (5)) the newest commit under src/harness is the new C and the
  whole proof is made again: scenario 3 fails while the block still names an older one.

  # proof: service:tempfs, service:windows-host
  Scenario: A program file released late does not fail its test binary
    Given on Windows a build directory of "dshbin" that the test made under its "t.TempDir()", with a "build-" directory whose "dsh.exe" the test holds open
    When the clean-up runs with exit code 0 and the file is released after three seconds
    And it runs again with a limit of 200 ms and the file held past it, once with exit code 0 and once with 3
    Then the first returns 0 after at least three seconds, the directory is gone, and stderr holds "was removed after"
    And the second returns 1 and the third 3, both with one line "dshbin: removing" that names the "dsh.exe"
    And the directory is still there until the test releases the file and removes it
    And the stage's own two clean-up tests pass with "-race"

  # proof: service:repo-files
  Scenario: The clean-up repair changes one package and weakens nothing
    Given this stage's PR head X with "origin/main" fetched and M its merge base with "origin/main"
    When "git diff --name-only <M> <X>" runs, leaving out this stage's e2e files, and "dshbin.go" is read at both
    Then the diff lists "dshbin.go" and "dshbin_windows_test.go", both under "src/harness/internal/testkit/dshbin/", and nothing else but, when the branch made P-280's repair, its three files together, each with exactly the one added line of P-280 (2) and no removed line
    And "Run" at X still removes the directory after "m.Run()", passes a limit of one minute, and still turns 0 into 1 when the removal fails
    And no added line holds "t.Skip" or "time.Sleep"
    And no line of an existing test is removed

  # proof: service:github-test-repo, service:repo-files
  Scenario: Ten catalogue runs end clean on the pushed commit
    Given this stage's PR head X with "origin/main" fetched and the PR's Built program clean-up (P-278) block with C
    When the block is read, and "git merge-base --is-ancestor <C> <X>" and "git log --first-parent --no-merges --format=%H <C>..<X> -- src/harness" run
    Then the first command exits 0 and the second lists only this stage's e2e commits and, when there is one, a commit that changes nothing but P-280 (2)'s lines
    And the block quotes ten runs of P-222 (3)'s command at C, one after the other, each with exit 0, its time, a count of three "--- PASS" lines for each of the two tests by name, and no "dshbin: removing" line
    And it names every run that did not count, with its commit, exit code, time, the count for each of the two tests and its reason, or says "none"
    And it quotes the first test of "dshbin_windows_test.go" failing without the wait
    And it holds no value after "?token=" other than the marker
