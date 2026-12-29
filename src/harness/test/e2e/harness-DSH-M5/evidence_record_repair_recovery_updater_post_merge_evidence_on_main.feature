@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-updater-post-merge-evidence-on-main @setup-inline
Feature: Updater Post-Merge Evidence on Main (Stage 22.10, P-252, P-264)
  Stage 22.10 files the evidence that #906 left open when it merged. "This stage's PR" is its merged pull request #1020
  and X its head. <s> is #906's squash commit 9e943710e462739281055c6a18c7656d78b0c138, <m> the squash commit of the
  thumbprint mask, and <o> the PR's opening commit. D is the commit of the signed run that counts and W the origin/main
  of its dispatch, both as the PR names them. Every scenario reads the PR live, and without a signed-in gh it fails, it
  never skips.

  Scenario: The signed run after the merge is of a commit of this stage's own branch (P-252 (2), (3))
    Given this stage's PR, read live, whose head is X, with origin/main fetched
    And the D, <s>, <m> and <o> of its Commits (P-252) block, and the run id, W and blob of its workflow file line for D
    When the PR's commits, the four ancestor checks, "git ls-tree -r <D>" and P-201 (7)'s four later-reading commands are read
    And "gh run view <run id> --json headSha,conclusion", "gh run view <run id> --log" and the branch's paginated harness-testsign.yml runs are read
    Then D and <o> are commits of the PR
    And <s>, <m> and <o> are ancestors of D, and D is an ancestor of X
    And no line of D's tree starts with "160000"
    And the workflow file has the recorded blob at W and at D, and both ancestor checks of W exit 0
    And exactly one row of the Dispatches table has the run, no two rows have the same run, and neither that row nor an earlier one lists it from before its dispatch
    And the run's headSha is D and its conclusion success, of the first attempt of a dispatch on this stage's branch
    And the log holds "DSH_TEST_SIGN_THUMBPRINT: ***" and never that name followed by 40 hexadecimal digits
    And every other testsign dispatch of the branch is listed with its run id, headSha and cause, and no 50.7 row, no record and not the current review cites one

  Scenario: One record and two rows carry the evidence, and nothing else changes (P-252 (1), (3))
    Given this stage's PR, read live, whose head is X, with origin/main fetched
    And the D, <s>, <m> and <o> of its Commits (P-252) block, and the run id, W and blob of its workflow file line for D
    When "git diff --name-only $(git merge-base origin/main <X>) <X>" runs, leaving out this stage's e2e files, and the testsign-win- file it lists is read
    And the "| 50.7 |" rows of DH-S-50.md are read at X and at <s>
    And "GOWORK=off go -C tools/harness-gate run . records --story harness:DSH-M5 --root ../.." runs in a clean checkout of X
    Then the paths are DH-S-50.md and that one record under evidence/runs/
    And the record names D with "tree: clean" and "exit: 0"
    And the record is byte-identical to the file of its name in the run's artifact
    And the signed Windows row cites D and the run, the WSL row cites D, and no 50.7 row cites effb26b5
    And the fed0beb7 and 0328a3d9 rows are byte-identical at both commits
    And the records command exits 0

  Scenario: The runs on D and on the merged code are quoted and settled (P-252 (3), (6), (8), (9), P-264)
    Given this stage's PR, read live, whose head is X, with origin/main fetched
    And the D, <s>, <m> and <o> of its Commits (P-252) block, and the run id, W and blob of its workflow file line for D
    When its Runs on D (P-252) and Gate check after the merge (P-252) blocks are read
    And "git diff --name-only <s>~1 <s> -- tools/harness-gate" runs
    Then the Runs on D block names D and quotes P-201 (4)'s two commands with their exit codes, the second with 0
    And the first exits 0 and the block has no failure, or P-252 (8) or (9) settles each test that failed in it
    And the Gate check block names T and <s> and quotes P-252 (6)'s two commands, the first with exit code 0 and the second with exit code 1 and P-264's log name and SHA-256
    And it quotes exactly two top-level "--- FAIL:" lines, TestAckProbeJoinsTheSender and TestLaneQueueLapsesUnclaimedWindows, and the "FAIL" line of tools/harness-gate
    And it gives P-264's alone result for each of the two tests, with that log's SHA-256
    And it says that P-264 settles the run, never calls it passed, and calls the two gate runs this stage's agent's own
    And the git diff prints only "tools/harness-gate/lanes/win.ps1"

  Scenario: An independent review of the merged code stands on this stage's PR (P-252 (4), (5))
    Given this stage's PR, read live, whose head is X, with origin/main fetched
    And the D, <s>, <m> and <o> of its Commits (P-252) block, and the run id, W and blob of its workflow file line for D
    When the PR's paginated reviews and "git diff --name-only <s> <D>" over P-252 (4)'s files are read
    Then exactly one review with the first line "P-250 review of 9e943710e462739281055c6a18c7656d78b0c138" is of D, has state COMMENTED and says that an independent reviewer agent made it
    And it was posted while the PR was a draft
    And it has one line "P-250 item (k): pass" for each k of 1 to 6, and no "fail" or "fails item" line
    And it has one line "P-252 at D: <path>: holds" for each listed path, the testsign workflow among them
    And the Security review after the merge (P-250) block links it with outcome approved and lists the same paths
    And every other review with that first line is of a replaced D, and the block has its "superseded:" line with its finding and the review that replaced it
    And neither the review nor the PR description calls the review a person's
