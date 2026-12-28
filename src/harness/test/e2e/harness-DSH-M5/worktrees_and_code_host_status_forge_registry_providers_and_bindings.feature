@story-harness:DSH-M5 @phase-worktrees-and-code-host-status @stage-forge-registry-providers-and-bindings @setup-inline
Feature: Forge Registry Providers and Bindings
  The first three scenarios mount the forge registry, its providers and the bindings
  service over a temp home store, with stub "gh" and "glab" on PATH. The last three read
  this stage's merged pull request and the history it left.

  @proof:service:stubforge @venue:gate
  Scenario: Status read through the stub CLI
    Given stub "gh" and "glab" first on PATH, and credentials in the harness's environment
    And the stub "gh" answers "pr view" of "https://github.com/o/r/pull/7" with an open pull request whose checks pass
    And a forge registry with the "github" provider over a temp home store
    When change request 7 is refreshed
    Then Latest returns the state "open" with the checks "passing"
    And "gh" ran once, for "pr view", and was given none of the credentials
    And no credential's value is in what "gh" was asked, in what Latest returns or in the home store
    And the harness itself read none of the credentials from its environment

  @proof:service:stubforge @venue:gate @edge
  Scenario: Output cap enforced
    Given stub "gh" and "glab" first on PATH, and credentials in the harness's environment
    And the stub "glab" answers "mr view" with 9 MiB and stays running
    And a forge registry with the "gitlab" provider over a temp home store
    When change request 7 is refreshed
    Then the refresh fails with "forge/output-too-large"
    And Latest returns that failure and no status
    And the one "glab" child is gone

  @proof:service:sqlite-embedded @venue:gate
  Scenario: Bindings survive resume and fork
    Given a session in a temp home store, bound to "https://github.com/o/r/pull/7" by its settled "gh pr create" call
    And that session and its host are closed
    When a second host on the same store resumes the session and then forks it
    Then "forge.bindings" of the resumed session and of the fork hold that one binding, with the same evidence call id

  @proof:service:github-test-repo @venue:gate
  Scenario: The proof head holds the repair and the repaired main (P-245 (2))
    Given this stage's pull request #948, read with gh, with origin/main and the PR head fetched
    And its latest "No-lane proof (P-245)" block, which names H
    When the commits after H and the block's "TestModulesGatePassesOnRepository" run are read
    Then "git merge-base --is-ancestor <c> <H>" exits 0 for each of these commits:
      | 238ca36ff948b16a132aff4822eb5f72b19aef1a |
      | 522c0fee88f9f80e61c988f96d18026d73a5f1d9 |
      | c6b506fd                                 |
      | 1d2c98a5c0c0c4a1475e9f23e6d63dad846afb46 |
    And every commit after H is a clean merge of main or changes only files under docs/
    And that run has exit code 0 and its PASS line, on H, "8ea3fe46" or an earlier H
    And no Go file of src/harness other than tests differs between that run's commit and H

  @proof:service:github-test-repo @venue:gate
  Scenario: The forge packages are proved on Windows and in WSL (P-245)
    Given this stage's pull request #948, read with gh, with origin/main and the PR head fetched
    And its latest "No-lane proof (P-245)" block, which names H
    When the packages H changes are read from git
    Then each test that Defender blocked on Windows is settled by its event and, after a third run, by its package's own run or fallback run
    And the block names H's merge base, tests the packages H changes and takes nothing from the lane record of "b5a496cb"
    And no run on H, on either host, has a failure of the stage's own, and each started after H was committed
    And the last Tests run on H exits 0 on each host, with an ok line for every changed package that has tests
    And the last Tests run on H shows, on each host, a PASS line for each of these tests:
      | TestStatusReadThroughTheStubCLI   |
      | TestOutputCapEnforced             |
      | TestABindingSurvivesResumeAndFork |
      | TestFailuresHaveTheirReason       |
      | TestRunsOfAllKindsShareOneBound   |
    And the last Coverage run on H shows, on each host, no failed rule, no paid-off pin and no failed test binary of a changed package
    And each of these packages has, on each host, a figure of 85 or more in that run or a fallback run whose counts reach 85%:
      | archtest                         |
      | cli/output                       |
      | testkit/forgetest                |
      | testkit/stubforge                |
      | testkit/stubforge/cmd/stub-forge |
      | x/forge                          |
      | x/forge/bind                     |
      | x/forge/cli                      |
      | x/forge/github                   |
      | x/forge/gitlab                   |

  @proof:service:repo-files @venue:gate
  Scenario: The failed lane record stays filed and no lane file follows it (P-245 (1))
    Given this stage's pull request #948, read with gh, with origin/main and the PR head fetched
    When the PR's own commits after "238ca36ff948b16a132aff4822eb5f72b19aef1a" and rows 54.3 to 54.5 of its evidence record are read from git
    Then "win-b5a496c-20261226T2035Z.txt" is still the blob "f4bed17ca70e6aea0f4008bba7018909d520f0e4" at the PR head
    And none of those commits changes a file under "docs/stories/harness-DSH-M1/evidence/runs/"
    And each row names Stage 7.5's records as the two-lane proof, and none calls the record of "b5a496cb" a pass
