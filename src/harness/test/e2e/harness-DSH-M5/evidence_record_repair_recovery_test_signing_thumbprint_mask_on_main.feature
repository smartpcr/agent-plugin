@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-test-signing-thumbprint-mask-on-main @setup-inline
Feature: Test Signing Thumbprint Mask on Main (Stage 22.8, P-252 (7), P-257, P-260)
  Stage 22.8 adds one line to harness-testsign.yml, which masks the test certificate's thumbprint before it is written.
  "This stage's PR" is its merged pull request #993 and X its head. C is the commit of the edit, as git log names it on
  the branch. The first note is gatebase-94c3dc9.txt, and the second note is the one named after H2. The first scenario
  needs git alone; the other two read the PR live, and without a signed-in gh they fail, they never skip.

  Scenario: The mask is one added line before the thumbprint is written
    Given this stage's PR head X, with origin/main fetched
    When "git diff --numstat origin/main...<X>" runs, leaving out this stage's e2e files, and the workflow is parsed as YAML
    Then the only paths are the workflow, the first note and the second note, each with 1 added and 0 removed lines
    And the second note is named after the first 7 digits of H2, the parent of the commit that adds it
    And in the testsign job's certificate step the line with "::add-mask::$($cert.Thumbprint)" comes directly before the one with "DSH_TEST_SIGN_THUMBPRINT="
    And the on: map has only workflow_dispatch, and permissions is contents: read
    And the squash commit on origin/main makes the same change to its parent

  Scenario: A signing run no longer prints the thumbprint
    Given this stage's PR, read live, whose head is X, with origin/main fetched
    And the run that its Thumbprint mask (P-252) block names by its run id
    And exactly one row of its Dispatches table has that run, and neither that row nor an earlier one lists it from before its dispatch
    When "gh run view <run id> --json headSha,conclusion" and "gh run view <run id> --log" run
    Then the conclusion is success, of the first attempt of a dispatch on this stage's branch
    And the workflow file at headSha is byte-identical to the one at C
    And the log holds "DSH_TEST_SIGN_THUMBPRINT: ***"
    And no line of the log holds that name followed by 40 hexadecimal digits, or a word of 40 characters from 0-9A-F that has a letter

  Scenario: Forge's gate passed on a commit of this stage that holds the four repairs (P-260)
    Given this stage's PR, read live, whose head is X, with origin/main fetched
    And its Gate on the second repaired head (P-260) block, which names H2, N2, R260 and a result, and its older Gate on the repaired head (P-257) block
    When git is asked for the ancestry, author, parent and change of N2, for the second note, and for the workflow and the first note as blobs
    Then N2 is an ancestor of X, and #948, #996, #1001 and R260 are ancestors of N2
    And N2's author is forge-engineer@local and its one parent is H2
    And N2's change is the one added second note, whose text is P-260 (3)'s line with H2 and the four hashes
    And the workflow at N2 is the one at C, and the first note at X is the one at 79e09489
    And R260 is the merge commit of Stage 22.14's PR
    And the P-260 block says "build: passed" and "test: passed", and quotes Forge's own logs of N2's iteration for both
    And it gives no run of the agent's own and no GitHub ci run as the result
    And the P-257 block still says "test: failed" for 79e09489 and is not given as the green result
