@story-harness:DSH-M5 @phase-lane-diagnosis-and-upload-test-recovery @stage-lane-diagnosis-and-withdrawn-consent-test-repairs-on-main @setup-inline
Feature: Lane Diagnosis and Withdrawn Consent Test Repairs on Main (Stage 20.1, P-178 (2), P-183)
  Stage 20.1 repairs TestLanediagCheckBoundsQueueBusy and TestWithdrawnConsentDropsTheField on main.
  "This stage's branch head" (HEAD) is the stage PR's head, found by its branch with gh pr list and
  fetched as refs/pull/<n>/head; its description is read with gh pr view after a gh auth status
  preflight (service:github-test-repo; a failure is "fail (preflight)", never a skip). No go test
  command runs live (P-187): each command's run on each host the scenario names is read from its
  sealed record of 25c3db6a, testdata/m5ld/run-25c3db6-<win|wsl>-<hash of the command>.txt, made once
  per host in its own fresh clean git worktree of 25c3db6a by the recorder (M5LD_RECORD=1, see the
  README); a missing record, a broken seal or a record of another commit, command or host fails the
  scenario. The lanediag command carries its own -timeout 60m (P-188 (1)); its records under the
  default limit stay committed, superseded and unread (P-188 (3)). The Repairs (P-178) block quotes every proof run with its host, head, last lines and exit
  code. Every other fact is read from git in this full-history checkout.

  Scenario: Each proof self run starts after the branch's last gate run with no lock wait, is judged only on complete evidence and is settled as P-183 (3) says (P-183)
    Given this stage's branch head with origin/main fetched and its PR description read with gh pr view
    When the Repairs (P-178) block's (a) part and every proof self run it quotes on each host are read
    And the branch's log from origin/main, its first-parent chain and each run's own diff from its quoted base are read
    Then the (a) part holds the P-183 (1) line with its one start lookup and quotes no second reproduction self run and no holder log or ordering evidence for it
    And every run's head is a branch commit on the first-parent chain, its origin/main an ancestor of origin/main and its base exactly their merge base
    And every run's gated commit is a forge iteration commit at or before its head, with the gated line exactly when it is not the head
    And the block holds no held line, no waiting.json declaration, no "no holder during the run" line, and no run states that its head passed Forge's gates
    And the two original runs of 7d936d6b are the batch's Windows and WSL runs, each with one assessed line that its evidence bears out, no 10:21:16Z start stamp, and a superseded line exactly when P-183 (4) gives one, and no other run carries either line
    And every other run is judged exactly when its evidence checks hold, with "no holder sampled during the run" and each holder's class as its stamps give them
    And every judged run is listed with its exit code and the one P-183 (3) outcome its lines give, followed as P-183 (3) says within the per-host limits
    And each host has a judged exit 0 run on a head at or after the last commit under the three paths, both hosts' runs on one proof tree, and every carried line names one tree
    And the branch's diff adds no lane record, no lockbusy- or lockturn- log and no change under tools/harness-gate/lanes/

  Scenario: The lanediag subtest names a failed attempt and holds under repetition
    Given this stage's branch head with origin/main fetched and its PR description read with gh pr view
    When the sealed run records (P-187) of the lanediag command with its own 60m limit (P-188 (1)) on the head on the Windows lane host and in WSL are read
    And the Repairs (P-178) block's (i) runs on the Windows lane host and in WSL are read
    And the three-dot diff of tools/harness-gate/lanediag_test.go against origin/main and the head's TestLanediagCheckBoundsQueueBusy are read
    Then each host's recorded lanediag run exits 0 with an "ok" line and no "--- FAIL" line
    And the block's (i) run on each host exits 0 with an "ok" line and no "--- FAIL" line on the head's proof tree
    And every subtest of TestLanediagCheckBoundsQueueBusy that reads a diag file checks diagAttempt's exit code first and fails with that code and message
    And the lanediag diff removes no line holding t.Fatal or t.Error and adds no t.Skip

  Scenario: The withdrawn consent test passes 200 of 200 with and without the race detector
    Given this stage's branch head with origin/main fetched and its PR description read with gh pr view
    When the sealed run records (P-187) of the withdrawn consent commands with and without -race on the head on the Windows lane host and in WSL are read
    And the Repairs (P-178) block's (iii) and (iv) runs on the Windows lane host and in WSL are read
    And the head's TestWithdrawnConsentDropsTheField is read
    Then each host's two recorded runs exit 0 with an "ok" line for internal/session/logupload and no "--- FAIL" line
    And the block's (iii) and (iv) runs on each host exit 0 with an "ok" line for internal/session/logupload and no "--- FAIL" line on the head's proof tree
    And the in flight subtest still fails with its "want the cut one with the field and its replacement without" line unless it sees exactly two requests, the cut one with the field and its replacement without

  Scenario: The repairs stay inside their limits and pass Forge's test command
    Given this stage's branch head with origin/main fetched and its PR description read with gh pr view
    When the name-only and full three-dot diffs of the head against origin/main are read
    And the sealed run records (P-187) of Forge's per-iteration test commands on the head on the Windows lane host are read, with the packages each command tests read from git
    Then the diff lists only _test.go files of tools/harness-gate and logupload, vendorlog files, and production files of those packages the Repairs (P-178) block names with a cause and a regression test
    And the diff lists no file under tools/harness-gate/lanes/, no gates.go or coverage.go, no lane record and no golden file
    And the diff adds no t.Skip and removes no func Test line and no line holding t.Fatal or t.Error
    And both test commands exit 0 with an "ok" line for each package with tests, "[no test files]" for each without, and no "--- FAIL" line
    And the Repairs (P-178) block quotes the four Proof commands, the self gate's among them, each with exit 0 on the Windows lane host and in WSL, every run naming its head
    And the eight runs' heads are one proof tree, git rev-parse printing one hash twice for each pair
