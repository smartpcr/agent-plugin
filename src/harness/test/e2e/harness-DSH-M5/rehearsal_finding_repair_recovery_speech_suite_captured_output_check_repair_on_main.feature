@story-harness:DSH-M5 @phase-rehearsal-finding-repair-recovery @stage-speech-suite-captured-output-check-repair-on-main @setup-inline
Feature: Speech Suite Captured Output Check Repair on Main (Stage 23.5, P-278)
  The P-275 row of the speech suite reads its own output and looks for its title. It accepted the title only after
  a line break, so the row failed when it ran alone. The stage makes it accept the title at the start of the output too.
  "The two files" are the speech suite's _lanes_test.go and _judges_test.go. B, C and the quoted runs are those of the
  block on the stage's PR, X is that PR's head, and M is the merge base of X and origin/main.
  Only the implementation agent runs the row (P-278 (6)). This suite judges its quoted output and never runs it.

  Scenario: The row that reads its own output passes when it runs alone
    Given this stage's PR, its head X and origin/main in a full-history checkout
    And the PR's "Speech suite output check (P-278)" block, whose C is the last commit of the branch that changes either of the two files
    When "git merge-base <C> origin/main" and "git rev-parse <C>:<path>" for the two files are run
    Then B is that merge base, and the block's two file hashes are the ones git gives at C
    And each of the two runs has exactly the row command of P-278 (6), its commit, start time, elapsed time and exit code, and the SHA-256 of its log
    And the run at B, marked "baseline (expected to fail)", has a non-zero exit code and fails only with "this run's output was not captured"
    And the run at C has exit code 0, one "--- PASS" line of the row, no other row, no failure or skip, an "ok" line with tests run, and not that message
    And neither output holds a launch token that is not redacted
    And this suite has started no "TestE2E_" function but its own

  Scenario: The title counts at the start of the output or of a line, and nowhere else
    Given the row's title and the six texts that TestSpeechOwnTitleIsFound gives the function of P-278 (3)
    When TestSpeechOwnTitleIsFound runs in this process
    Then it passes
    And the text that starts with the title and the one that has it directly after a line break are accepted
    And the empty text, the one without the title and the two with it only in the middle of the first or of a later line are refused

  Scenario: The suite repair changes two files and leaves Stage 6.5's record alone
    Given this stage's PR, its head X and origin/main in a full-history checkout
    And the PR's "Speech suite output check (P-278)" block, whose C is the last commit of the branch that changes either of the two files
    When "git diff --name-only <M> <X>" is run, leaving out this stage's e2e files, and the changed files are compared
    And "git merge-base --is-ancestor <C> <X>" and "git diff --quiet <C> <X>" for the two files are run
    And comment 8219345545 on #913 is read
    Then the only paths are the two files and, all three or none, P-280's files, each of these with its one added line and none removed
    And nonePrinted at X still fails with "this run's output was not captured" when the title is not found, and still calls spdSilent on the whole text
    And every other declaration of the two files at M is unchanged at X, and no added line holds "t.Skip" or "time.Sleep"
    And both git commands exit 0
    And the block quotes the row failing with that message at B and passing at C, both judge tests passing at C, and the two hashes at C
    And the comment has the "updated_at" and the SHA-256 that the block says it had before the stage's first change
