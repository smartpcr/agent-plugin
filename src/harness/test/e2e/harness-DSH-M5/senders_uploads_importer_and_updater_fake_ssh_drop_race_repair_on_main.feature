@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-fake-ssh-drop-race-repair-on-main @setup-inline
Feature: Fake SSH Drop Race Repair on Main (Stage 3.16, P-94 (B), P-179, P-181)
  Stage 3.16 makes the fake ssh client answer nothing once it has recorded a cut, so
  TestRemoteWatchPollResyncsAfterADropBetweenPolls (M5-TC-05) cannot pass a call on a dropped
  connection. "This stage's PR head" (HEAD) is the stage PR's head, found by its branch with
  gh pr list and fetched as refs/pull/<n>/head; its description is read with gh pr view after a
  gh auth status preflight (service:github-test-repo, a failure is "fail (preflight)", never a
  skip). The go test runs build and start testkit/fakessh in one fresh clean git worktree of HEAD
  (service:fake-ssh). Every other fact is read from git in this full-history checkout.

  Scenario: The fake answers nothing once it has recorded a cut (M5-TC-05, remote watch reconnect resync)
    Given this stage's PR head in a full-history checkout with origin/main fetched and the Main repairs (P-94) block of its PR description read with gh pr view
    When the first-parent non-merge commits under src from the head's merge base with origin/main are listed, each with its changed files
    And the branch's src and tools diff from that merge base and the three-dot -U0 diff of main.go and coverage.go against origin/main are read
    And the soffice entry is searched in the head's coverage.go and the P-94 (C) case the block names is checked in git
    And P-181's integration merge M is looked up as P-181 (2) finds it
    And the drop test runs 100 times in a fresh clean worktree of the head
    Then each such commit lists only src/harness/internal/testkit/fakessh/cmd/ssh/main.go
    And the branch list names main.go and at most coverage.go, or neither once M is on the branch, and any coverage.go diff only deletes the soffice line
    And the head's coverage.go holds no testkit/fakesoffice/cmd/soffice entry
    And the block names exactly one P-94 (C) case and that case's git checks hold
    And without M the main.go diff only adds serving.Lock() in dropOn before record("cut") and the gated wrap before helper.Serve, and with M the repair's own diff does, M's main.go is main's and the head's out.shut() line is directly followed by record("cut")
    And the run prints 100 "--- PASS" lines, no "--- FAIL" line and "ok"

  Scenario: No world/ssh test moves and every world/ssh package passes (M5-TC-05, remote watch reconnect resync)
    Given this stage's PR head with origin/main fetched
    When the three-dot diff of src/harness/internal/world against origin/main is read
    And the world/ssh packages' tests run once in a fresh clean worktree of the head
    Then the world diff is empty
    And each of world/ssh, world/ssh/helper, world/ssh/install, world/ssh/remoteexec and world/ssh/remotefs reports "ok"

  Scenario: Both lanes stand on the repair's final evidence commit
    Given this stage's PR head with full history and origin/main fetched and its PR description read with gh pr view
    And E as the Lanes block names it, or G as the Lanes end (P-179) block names it when the description holds that block
    When E's ancestry from S2, its author and own diff, the commits after it and its records under runs/ are read
    Then a description holding the Lanes end (P-179) block has no Lanes block, and the scenario "Stage 3.16's lanes end on G at Windows attempt 3 with nothing accepted (P-179)" replaces this one and passes
    And E is never bccc32c2, which the description names as "`bccc32c2` ((m), superseded by P-116)" with record commit b6126bfb and no file of it after that commit
    And S2 is an ancestor of E and E meets P-106 (1)
    And no record of E under runs/ or runs/interrupted/ holds a "--- FAIL: TestRemoteWatchPollResyncsAfterADropBetweenPolls" line
    And without a Lanes end (P-179) block every commit after E is admitted, each lane's latest complete record of E passes all 14 gates or is accepted, every earlier record is named, and lanediag --check exits 0 as the Lanes block names it

  Scenario: Every lane try after Stage 19.1 is a standing launch; on G its end is read by span 2, on a later E it is R (P-172)
    Given this stage's PR head with full history and origin/main fetched and its PR description read with gh pr view
    And S191 found by content as the first first-parent commit of origin/main whose lanerun.go adds "stand"
    And the set L of this stage's outer, lockbusy, lockturn and busy lane logs that the first-parent commits after 0405a172 added
    When 0405a172's ancestry and the "stand" flag at S191 and at its parent are read
    And every log of L is read with the ancestry of its build from S191
    Then S191 is a hash, 0405a172 is an ancestor of the head, the flag is at S191 and not before it, and the Standing launches (P-172) block quotes S191 with both outputs
    And every log of L has a build line descending from S191, "lanerun: stand 24h0m0s" and no --wait above 0
    And each refusal log of L ends its stand as P-172 (4) gives it and has the one Lock refusals (P-64) entry P-172 (7) gives it, and on G with no refusal log in L no entry names a standing launch end of G
    And the lane logs of one commit and lane have distinct name stamps, none named -r1 or -retry, in the order of the commits that added them
    And the Standing launches (P-172) block lists every outer log of L with its commit, build, stand, ticket, declaration evidence and ending

  Scenario: Stage 3.16's lanes end on G at Windows attempt 3 with nothing accepted (P-179)
    Given this stage's PR head with full history and origin/main fetched and its PR description read with gh pr view, holding the Lanes end (P-179) block
    When the name-status diff of each of b34722ea, 09360b49, 213f9b6c, 8f17bf07, 0405a172 and 4ffeb1c1 is read
    And the files the first-parent commits after 4ffeb1c1 added under runs/ are listed
    And G's records are searched for a drop-test failure line and G's Windows attempt 3 record is read at the head
    Then each of the six commits lists only "A" lines, exactly the files P-179 Facts gives it
    And the listing after 4ffeb1c1 holds no lane file of aa05b1d and the search prints nothing and exits 1
    And the record's line 1764 is the "failed 3: test coverage budget" line, it ends with "exit: 1" and a "sha256:" line, and its line 1289 is the world/ssh cover binary's
    And the Lanes end (P-179) block names G, the attempts line, line 1764 whole, the three failure lines with their record lines, Accepted failures None and P-179 (4)'s closing sentence
    And the Drop gate (P-94) block shows 100 "--- PASS", 0 "--- FAIL" and an "ok" line on both the Windows lane host and WSL
    And every commit after 4ffeb1c1 on the first-parent chain is a clean Forge merge of main, a lanes-end fix of main.go only, or P-181's M

  Scenario: The integration merge takes main's output gate whole (P-181)
    Given this stage's PR head with full history and origin/main fetched, its PR description read with gh pr view, and M found as P-181 (2) finds it
    When M's parents, merge-tree and resolution are read
    And the head's merge-tree with origin/main, the gated head H and the commits after H are read
    And the net diff of main.go from M to the head and the branch's src and tools diff are read
    And the drop test runs 100 times in a fresh clean worktree of the head
    Then exactly one M is found with two parents, its merge-tree exits 1 and its resolution lists exactly main.go, which the Agent merge (P-66 (3)) block names with P-181 (1)'s statement
    And M's main.go is main's, M changes nothing under src or tools against main, and M's main.go holds no "serving"
    And the head's merge-tree with origin/main exits 0
    And H is M or a fix after it, and each commit after H is a clean Forge merge that keeps H's main.go
    And the branch's src and tools diff is empty when the net main.go diff is, else exactly main.go
    And the run prints 100 "--- PASS" lines, no "--- FAIL" line and "ok"
    And the Gate history lists each H in order with its P, every line but the last superseded by a later H, at most three red, the last "build pass, test pass, repeat proof pass"
    And the Drop gate (P-94) block's integration merge entry names that H and its P, only clean Forge merges follow P, and it shows 100 "--- PASS", 0 "--- FAIL" and each world/ssh package's "ok" line on both hosts
