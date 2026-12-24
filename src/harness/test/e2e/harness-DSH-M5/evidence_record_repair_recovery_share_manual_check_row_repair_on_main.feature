@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-share-manual-check-row-repair-on-main @setup-inline
Feature: Share Manual Check Row Repair on Main (Stage 22.1, P-216)
  Stage 22.1 writes the two unescaped "|" of the 57.1 manual-check row of DH-S-57.md as "\|" and changes
  nothing else. "This stage's PR head" is the head of the stage's merged pull request. C is the commit of the
  edit, which the PR's Row repair (P-216) block names; C^ is its parent. "origin/main...C" starts at their
  merge base, so the diff is the same before and after the PR's merge.
  Scenarios 1 and 3 need the repository's own objects and the Go toolchain, and no gh. Scenario 2 also reads
  the PR live as P-87 (3) (a) to (d) says; there a missing gh fails, it never skips.
  Scenario 3 is the second case of the plan's second scenario, P-216 (1a). The PR is not in that case, so the
  scenario makes its commit in a repository of its own, on a main that holds the real repair, and judges it
  with the same steps. Its block is written by the test and is no evidence about the PR.

  Scenario: The committed M5 evidence records hold their shape again
    Given a clean checkout of this stage's PR head
    When "GOWORK=off go -C tools/harness-gate run . records --story harness:DSH-M5 --root ../.." runs there
    And "GOWORK=off go -C tools/harness-gate test -count=1 -v ./closure/ ./acceptance/" runs there
    Then the records command exits 0 and prints "11 stage records hold their shape"
    And the test command exits 0 with one "--- PASS: TestCommittedM5SkeletonRecords" line and an "ok" line for each of the two packages

  Scenario: The repair adds two backslashes and nothing else, and the PR proves the pushed commit
    Given this stage's PR head with origin/main fetched
    And the PR's Row repair (P-216) block, which names C
    When "git merge-base --is-ancestor <C> <PR head>" is run
    And "git diff --numstat origin/main...<C>" and "git diff origin/main...<C>" are run, leaving out this stage's e2e files
    And the records command runs in a clean checkout of C^ and in one of C
    Then C is an ancestor of the PR head and the one commit of the branch that edits the record
    And the only path is "docs/stories/harness-DSH-M5/evidence/DH-S-57.md" with 1 added and 1 deleted line
    And the deleted line is the 57.1 manual-check row of 70811a2e, and the added line with its two "\|" written "|" equals it byte for byte
    And the record at C^ still holds that row, and the records command exits 1 there naming only it, and exits 0 at C
    And the block quotes that numstat output, the records command with exit code 1 at C^ and 0 at C as they ran here, and the test run at C with exit code 0

  Scenario: When main already holds the repair, the edit only names it (P-216 (1a))
    Given a constructed repository whose origin/main already holds the repair, commit R
    And a commit C there that names R as P-216 (1a) says, and the Row repair (P-216) block of its PR
    When "git merge-base --is-ancestor <C> <PR head>" is run
    And "git diff --numstat origin/main...<C>" and "git diff origin/main...<C>" are run, leaving out this stage's e2e files
    And the records command runs in a clean checkout of C^ and in one of C
    And the test command runs in that checkout of C
    Then C is an ancestor of the PR head and the one commit of the branch that edits the record
    And the only path is "docs/stories/harness-DSH-M5/evidence/DH-S-57.md" with 2 added lines and none deleted
    And the added lines are "Row 57.1's command was repaired by `<R>` (P-216)." with R's full hash and a blank line, directly under "## Manual checks register" and its blank line
    And R is the commit that P-216 (1a)'s git log command prints for origin/main, and an ancestor of origin/main
    And the record at C^ already holds the repaired row, the records command exits 0 at C^ and at C, and the test command passes at C
    And the block names R and quotes that numstat output, the records command with exit code 0 at C^ and at C as they ran here, and the test run at C with exit code 0
