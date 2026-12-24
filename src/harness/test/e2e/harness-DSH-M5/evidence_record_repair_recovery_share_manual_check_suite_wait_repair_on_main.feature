@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-share-manual-check-suite-wait-repair-on-main @setup-inline
Feature: Share Manual Check Suite Wait Repair on Main (Stage 22.2, P-219)
  Stage 22.2 takes the time.Sleep out of mcrRepair.fetched in Stage 22.1's e2e suite and lets git wait for a
  held ref lock instead. <suite file> is
  src/harness/test/e2e/harness-DSH-M5/evidence_record_repair_recovery_share_manual_check_row_repair_on_main_test.go.
  "This stage's PR" is the stage's merged pull request, C the commit of the edit, which the PR's Wait repair
  (P-219) block names, and C^ its parent. "origin/main...C" starts at their merge base, so the diff is the same
  before and after the PR's merge.
  Scenarios 1 and 2 read the PR live as P-87 (3) (a) to (d) says; there a missing gh fails, it never skips.
  Stage 22.1's suite is not run here (P-195 (1)): scenario 1 checks the record of its run against C.
  Scenario 3 is the comment-line case of the plan's second scenario. The PR is not in that case, so the scenario
  makes its commit in a repository of its own, on a main that holds the real repair. It is no evidence about the
  PR and has no PR block.

  Scenario: The build gate accepts the repaired suite and the suite still passes
    Given this stage's PR with its Wait repair (P-219) block, which names C and holds the Suite run record its implementation agent made
    And a clean checkout of C with origin/main fetched
    When "GOWORK=off go -C tools/harness-gate run . --root ../.. --through staticcheck" runs on that checkout
    And "git rev-parse <C>:<suite file>", "git rev-parse <PR head>:<suite file>" and "git grep -n '^func TestMcr' <C> -- <suite file>" are run
    And the Suite run record is read, the suite itself not being run here
    Then the gate exits 0 with "PASS vet" and "PASS staticcheck"
    And the two blobs are equal
    And the record's command is "GOWORK=off go -C src/harness test -tags=e2e -count=1 -v -timeout 30m -run '^(TestE2E_evidence_record_repair_recovery_share_manual_check_row_repair_on_main|TestMcr.*)$' ./test/e2e/harness-DSH-M5"
    And its "git rev-parse HEAD" is C and its "git hash-object" equals those blobs
    And its output has an "ok" line for the package test/e2e/harness-DSH-M5 without "[no tests to run]"
    And exactly one column-0 "--- PASS: <test> (" line for TestE2E_evidence_record_repair_recovery_share_manual_check_row_repair_on_main and for each of the four TestMcr tests the git grep prints
    And no "--- FAIL" or "--- SKIP" line at any indentation and no line that starts with "FAIL" or "panic:"
    And "exit: 0" as its last line

  Scenario: The repair changes the wait and nothing else, and the PR proves the pushed commit
    Given this stage's PR head with origin/main fetched
    And the PR's Wait repair (P-219) block, which names C
    When "git merge-base --is-ancestor <C> <PR head>" is run
    And "git rev-parse <C>:<suite file>", "git diff --numstat origin/main...<C>", "git diff origin/main...<C>" and "git grep -n 'time\.Sleep' <C>^ -- <suite file>" are run, leaving out this stage's own e2e files
    Then the first exits 0
    And each of the last four prints what the block's Git outputs quote for it
    And the block also quotes both proof commands with exit code 0 and Forge's build result on C
    And the git grep on C^ prints one line, so this is the direct repair
    And the blob at C is "5acb36530cf8190697ec234fa8819d2337d5faa9"
    And the only path is <suite file> with 3 added and 3 deleted lines
    And one deleted line is the "time.Sleep(time.Second)" call and an added line holds "core.filesRefLockTimeout=5000"
    And no assertion, "func Test" or try count changes

  Scenario: When main already holds a repair, the edit only names it (comment-line case)
    Given a constructed repository whose origin/main already holds the repair, commit R
    And a commit C there that names R as P-219 (2) says
    When "git merge-base --is-ancestor <C> <PR head>" is run
    And "git rev-parse <C>:<suite file>", "git diff --numstat origin/main...<C>", "git diff origin/main...<C>" and "git grep -n 'time\.Sleep' <C>^ -- <suite file>" are run, leaving out this stage's own e2e files
    Then the first exits 0
    And the git grep on C^ prints nothing, so the parent is already repaired
    And "git diff --numstat origin/main...<C>" and "git diff --numstat <C>^ <C>" each name <suite file> alone with 1 added and 0 deleted lines
    And the added line is "// The wait in fetched was repaired by <R> (P-219).", directly after "// in a constructed repository."
    And "git merge-base --is-ancestor <R> origin/main" exits 0
    And the git grep for time.Sleep prints nothing on R and on C
