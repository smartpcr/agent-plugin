@story-harness:DSH-M5 @phase-hooks-review-webhooks-loops-oar-and-agent-terminals @stage-automatic-tool-call-review @setup-inline
Feature: Automatic Tool Call Review (Stage 8.2)
  The shipped x.autoreview bundle offers the permission preset "auto": full access, with
  every tool call reviewed by the session's model before it runs. The first two scenarios
  boot dsh web with that bundle turned on and a scripted model. A session logs tool/call
  when the model asks for a call, before any review; the tool starts when its body starts,
  so a probe tool records the log at that moment.

  The other three prove the stage's pull request, #942, by the settled rules P-236 and
  P-240: the repair of the worktree recovery test, the lane records of the final evidence
  commit E, and the refusals of the lane lock on E.

  @proof:in-process @venue:gate
  Scenario: Review recorded before the call
    Given a dsh web host with the x.autoreview bundle turned on, a scripted model and a probe tool
    And a session switched to the permission preset "auto"
    When the model calls the probe tool and its review answers "allow" at risk "low"
    Then the probe tool starts once, and its result reaches the model
    And the log at that start ends with "autoreview/requested" and then "autoreview/decided"
    And the decision allows that call at risk "low", answers that request and records no failure

  @proof:in-process @venue:gate
  Scenario: Review failure denies
    Given a dsh web host with the x.autoreview bundle turned on, a scripted model and a probe tool
    And a session switched to the permission preset "auto"
    When the model calls the probe tool and the review's request ends in a transport error
    Then the call's result is an error with the code "autoreview/failed"
    And the decision denies that call with the failure "provider" after one request, and gives no risk
    And the probe tool never starts

  @proof:service:go-toolchain @venue:gate
  Scenario: A slow sandbox start does not fail the worktree recovery test (P-236)
    Given a clean checkout of Stage 8.2's final evidence commit "89b24976e54094c133973ba8eecbde643508c17f"
    And outside it, a copy of its sandbox stage that sleeps 6 seconds directly before it proves its plan
    And the worktree recovery test as it was at "1ed239c72e1949912576a30c837727fb2a66c3c7"
    And overlay A, which replaces the stage by the copy, and overlay B, which also restores the old test, both with absolute long paths
    When TestKillMidCreateIsRepairable runs once with overlay A and once with overlay B
    Then the run with overlay A exits 0 with one PASS line of that test and no SKIP
    And the run with overlay B exits 1 with "sandbox/launch-failed: wait for the stage: context deadline exceeded"

  @proof:service:github-test-repo @venue:gate
  Scenario: The lanes ran on a commit that holds the repair, and 4e5638d7 stays ended (P-236)
    Given this stage's pull request #942, read with gh, with origin/main and the PR head fetched
    And E, the final evidence commit that its "Lanes" block names
    When the lane files at the PR head and those changed since "46ac0c24" are read from git
    Then E is not "4e5638d794ed26a4bbab6da2c84dfe9f3e73b813", and git answers for E as P-236 (5) states:
      | command                                                                                          | exit | lines |
      | git grep -nF 'launchTimeout: 60000000000' <E> -- src/harness/internal/x/worktree/process_test.go | 0    | 1     |
      | git grep -nF 'bg, 10*time.Minute' <E> -- src/harness/internal/x/worktree/process_test.go         | 0    | 1     |
      | git grep -nE 'internal/(delegate/plan\|ui/modelpicker)"' <E> -- tools/harness-gate/coverage.go   | 1    | 0     |
      | git merge-base --is-ancestor 1d2c98a5c0c0c4a1475e9f23e6d63dad846afb46 <E>                        | 0    | 0     |
      | git merge-base --is-ancestor f8012e3e7e3b1f8d0ef51a14857478c38f895573 <E>                        | 0    | 0     |
      | git merge-base --is-ancestor <E> <PR head>                                                       | 0    | 0     |
    And the only win- and alone- files named after "4e5638d" are these, no wsl- file is, and none was added since:
      | win-4e5638d-20261225T1807Z.txt       |
      | alone-win-4e5638d-20261225T1807Z.txt |
    And E has a qualifying Windows record and a qualifying WSL record, and the WSL one starts after the Windows one ended
    And the "Lanes" block quotes E's shapes log, with a clean tree and exit 0, which ended before the Windows record started
    And the blocks count E's attempts and held refusals from zero
    And they give the record "win-4e5638d-20261225T1807Z.txt" as "not qualifying"
    And they give "TestKillMidCreateIsRepairable" as "not set aside: failed alone (P-194 (6))" with 1 failure and 2 passes, and its early read as "accepted by P-236 (3)"
    And the description has the heading "### Settled plan gap (iteration 22): settled by P-236"

  @proof:service:github-test-repo @venue:gate
  Scenario: A hold without a try costs E nothing, and its refusals stay within the bound (P-240)
    Given this stage's pull request #942, read with gh, with origin/main and the PR head fetched
    And E, the final evidence commit that its "Lanes" block names
    When E's refusal files and launch files at the PR head, and E's entries in the "Lock refusals (P-64)" block, are read
    Then E's refusal entries and its refusal files are the same logs, each exactly once on both sides
    And each entry's disposition fits the kind of its log, and a first refusal with no holder names its immediate retry's file
    And the held refusals counted for E are the iterations whose entries read held, and are at most 6
    And E's span runs from its first counted refusal to its latest one
    And nothing was tried on E after a refusal that reached the bound of 6 held refusals or of 1440 minutes
    And every hold without a try and every iteration without a try is recorded as P-240 (3) writes it, names no refusal log and is in no count
    And the paragraph on iteration 33 ends with "Settled by P-240" and a pull request number
