@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-dispatch-only-test-signing-workflow-on-main @setup-inline
Feature: Dispatch Only Test Signing Workflow on Main
  Stage 3.10 puts .github/workflows/harness-testsign.yml on main as a dispatch-only workflow and
  closes its lanes on E under P-139 and P-148. "This stage's branch head" (H) is the head of the
  stage's PR, found through gh and fetched as refs/pull/<n>/head; every git command reads it by
  hash. "The PR description" is read as P-87 (3) reads it: the body from gh pr view, with each
  evidence-comment pointer line replaced by that comment, checked against GitHub only.

  Scenario: Workflow is dispatch-only and holds no secret
    Given this stage's branch head
    When .github/workflows/harness-testsign.yml is parsed as YAML
    Then its on: map has exactly the key workflow_dispatch with the job choice input offering testsign and updater2-windows
    And its permissions map is exactly contents: read
    And its text holds no "secrets." and no "environment:"
    And the testsign job's if: reads inputs.job == 'testsign'

  Scenario: Only the trigger differs from Stage 3.6's file
    Given this stage's branch head with a66f5f94 and origin/main fetched
    When the workflow's diff from a66f5f94 and the stage's diff from origin/main are listed
    Then the workflow's changed lines are only the removed pull_request trigger and its paths, the testsign job's if:, its checkout ref and header comment lines
    And the stage's diff lists only that file, lane records with their lockbusy- and lockturn- logs, P-126's gatetest- and p125- logs, coverage.go as P-100 (2) admits it and the lanebase notes of P-106 (3) and P-108 (7)
    And no other file under .github/ is listed

  Scenario: The lanes run on a head that holds Stage 3.12's repair
    Given Stage 3.10's PR head H with origin/main fetched and its PR description read through gh pr view
    When that commit is taken from the Lanes end (P-139) block when the PR holds one, else from the latest win- and wsl- records
    Then that commit holds Stage 3.12's squash commit, 805a750a and S9, Stage 3.9's squash commit
    And that commit is the one P-108 (5c) selects, never 805a750a, (m) 25fc9086 or a clean Forge merge
    And git grep of testkit/fakesoffice/cmd/soffice in that commit's coverage.go prints nothing
    And the Gate failures outside the diff (P-108) block names both red runs on 25fc9086 as not accepted
    And the Main repairs (P-100) block names (m) or MR
    And each gatetest- and p125- log the Main repairs (P-100) block names for that commit is committed with its full hash, tree: clean and a passing end
    And the WSL and Windows records of that commit pass as P-45 and P-91 (4) read them, unless the Lanes end (P-139) block hands them to the P-139 or P-148 scenario
    And the PR description names the six 9364d1e files as superseded by P-61
    And the Diagnostic baseline block quotes E:\work\lanes\dhs310m5-diag-0ae2470.log in P-83's condensed form with its pinned header and fence digest
    And no file of the stage's diff holds that log or a part of it
    And every first-parent commit after that commit up to the records commit is a clean Forge merge of main or a refusal, record or gate-run log commit of that commit

  Scenario: Stage 3.10's lane tries are captured over two spans and, without P-148, end at the second span's bound under P-139
    Given Stage 3.10's PR head H with origin/main fetched and its PR description read through gh pr view
    And E as the Main repairs (P-100) block names it and P0 as the first commit of H whose plan adds the Lane tries on E (P-139) block
    And every committed lockbusy-, lockturn- and outer lanerun- log of E
    When each committed refusal log's adding commit is tested against P0 and the Lane tries on E (P-139), Lock refusals (P-64) and Lanes end (P-139) blocks are read
    Then P0 exists and the Lane tries on E (P-139) block names it
    And every committed refusal log and outer lanerun- log of E is named by exactly one entry, the entries' log name stamps never decreasing
    And each captured entry holds one launcher started: line, one pid: line and one invocation: line running E's lanerun ticket with --wait 0s --hold 240m, their start times rising
    And each refusal entry whose log was added before P0 reads not captured (before P-139) with no pid: line, and no other entry says not captured
    And each refusal entry holds one result: exit line and each outer lanerun- entry holds the one result P-139 (5) reads from its committed log
    And each outer lanerun- log of E that acquired the lock is one attempt, numbered 1, 2, 3 per lane over both spans
    And every entry holds one span: line, span 1 up to T1 and span 2 after it, and every captured invocation names its lane's ticket of E
    And T1, when it exists, is the one log marked span 1 bound reached (P-139 (1)), span 1's sixth held refusal or its first refusal stamped more than 1440 minutes after F1, and no refusal log stamped up to T1 lies after its entry
    And when T exists the Lanes end (P-139) block closes the lanes at T, else no log is marked bound reached (P-64 (4)) and a Lanes end (P-139) block is present only with T2: none (P-148)

  Scenario: Stage 3.10's lanes end on E under P-148 at Windows attempt 2
    Given Stage 3.10's PR head H with origin/main fetched and its PR description read through gh pr view
    And E 0228ed97d41ee6806662d208c067cf5e77efcb5a, the five lane-file pathspecs of 0228ed9 and C1, the commit that adds T1's log
    When the Lanes end (P-139) block holding T2: none (P-148), the Lane tries on E (P-139) and Lock refusals (P-64) blocks, the git log of H and the committed files of E are read
    Then the Lanes end (P-139) block names E's full hash, F1 and T1 with span 1's counts 4, 0 and 0, and F2: none; T2: none (P-148) with span 2's counts 0, 0 and 0
    And the Lock refusals (P-64) block marks only T1 span 1 bound reached (P-139 (1)) and no log bound reached (P-64 (4)), and H holds no refusal log of 0228ed9 stamped after 20261220T1115Z
    And the last Lane tries entry is lanerun-win-0228ed9-20261220T1428Z.txt at attempt 2 of 3 (win) in span 2 with ticket 0228ed9-win and result exit 1, and no entry is a third Windows or any WSL attempt
    And the git log of H from C1 adds lane files of 0228ed9 only in the one-parent records commit K, which adds exactly the two 20261220T1428Z files outside interrupted/
    And the Lanes end (P-139) block lists exactly the four lane files of E, each not accepted, two of attempt 1 committed earlier and the two K adds, and H holds all four
    And K's Windows record names E, ends ran 14 of 14 gates, failed 3: coverage budget self as the block quotes it, fails exactly coverage, budget and self, and holds every raw fragment of P-148 (2)
    And the block quotes P-148 (2)'s four summary lines each followed by grep -nF output that matches the record line by line and holds that line's fragments
    And the block's record blob: and record commit: lines name K's record blob and K
    And K's outer lanerun- log names build a189da4ff2f99b8f23e215c588b1fdd9a0dd79f8 and is sealed after lanerun: exit 1
    And the block holds P-148's closing sentence and not P-139 (3)'s, and no Accepted failures block names a file of E
    And every first-parent non-merge commit after K changes nothing or only .github/workflows/harness-testsign.yml
