@story-harness:DSH-M5 @phase-cloud-platform-model-credentials @stage-default-build-cloud-module-check-on-main @setup-inline
Feature: Default Build Cloud Module Check on Main (Stage 4.3, P-127)
  Stage 4.3 adds Stage 4.2's two modcheck files to main byte for byte from a88ed931:
  tools/harness-gate/modcheck/default_build_test.go and its golden
  tools/harness-gate/modcheck/testdata/default_cloud_modules.golden (M5-TC-14, INV-M5-6).
  "This stage's PR head" is the stage PR's head (refs/pull/<n>/head, found by its branch with
  gh pr list), fetched with full history beside origin/main. The go commands run in fresh clean
  checkouts of it: a git worktree on this Windows host and a shallow ext4 checkout in the lane
  machine's WSL distribution. Forge's clean merges of main (P-57) are checked from git, every one
  of them, and each commit of L..HEAD must have its own row in the PR description's block.

  Scenario: The branch adds exactly Stage 4.2's two modcheck files, byte for byte (P-127)
    Given this stage's PR head in a full-history checkout with origin/main fetched
    When the stage's name-status diff from its merge base with origin/main is listed with Forge's clean merges of main excluded
    And git rev-parse reads the PR head's blobs of the two modcheck files
    Then the list is exactly the "A" lines of default_build_test.go and default_cloud_modules.golden
    And the two blobs are a88ed931's, 6113de5ac1a59831151371828b24a5f0cfaabad4 and e5b267421247e0db7199c82d908c543722c7036f

  Scenario: The default build's cloud-module list equals its committed golden on main's tree (M5-TC-14)
    Given a fresh clean checkout of this stage's PR head on the Windows lane host and in the lane machine's WSL distribution
    When on each host git rev-parse reads the golden's blob and the golden is read from the checkout
    And on each host the two default-build tests run without -update
    Then on both hosts the golden's blob is e5b267421247e0db7199c82d908c543722c7036f and its one line is "# cloud vendor modules in the default build"
    And on both hosts the run exits 0 and prints both tests' "--- PASS" lines and the modcheck "ok" line
    And on both hosts the run prints no "--- FAIL" or "--- SKIP" line
    And on both hosts git status --porcelain --untracked-files=all prints nothing afterwards

  Scenario: Forge's result on the last gated commit stands for the head across clean merges of main (P-127 (1a))
    Given this stage's PR head in a full-history checkout with origin/main fetched and its PR description read with gh pr view
    When L is computed as the head's last first-parent commit that is not a merge
    And each commit of the first-parent chain from L to the head is inspected
    Then the Default-build cloud check (P-127) block names L with Forge's build and test gates on L passed, a tools/harness-gate module header covering ./modcheck and the modcheck "ok" line
    And the diff from L's merge base with origin/main to L names exactly the two modcheck files
    And every commit after L is a clean Forge merge of main (P-57), each one listed in the block with its values as "clean Forge merge (P-57), ungated"
    And the two modcheck files are unchanged from L to the head
    And the block's two host runs name a commit H from L to the head, with the two files unchanged from H to the head
    And no single-parent commit after the head's merge base with origin/main has an empty diff
