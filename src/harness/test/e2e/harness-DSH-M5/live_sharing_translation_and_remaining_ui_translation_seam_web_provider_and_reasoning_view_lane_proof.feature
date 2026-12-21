@e2e @harness-DSH-M5 @stage-10.2 @lane-proof
Feature: Stage 10.2 repo evidence: review repairs and the ui/transcript pin
  Stage 10.2's repo-evidence scenarios read the merged PR's head H, its description (gh pr view) and
  the committed files under docs/stories/harness-DSH-M1/evidence/runs/ against git. The stage's own
  diff (P-108 (5)) is the 52 paths git diff --name-only 84694929 87ffcfb2 prints outside runs/ and
  any new file under src/harness/internal/x/translate/; tools/harness-gate/coverage.go counts only
  through its soffice line and, for R2, its ui/transcript entry line.
  Every commit, kind and file a step checks is read from git or derived from the description's text;
  no label is taken on trust.

  Background:
    Given git and gh are available and this clone has full history
    And origin/main holds exactly one squash commit "[impl] Translation Seam Web Provider and Reasoning View (#<n>)"
    And that PR's head H and description are read with gh pr view
    And the stage's own diff is the 52 paths git diff --name-only "84694929" "87ffcfb2" prints outside runs/, and new files under "src/harness/internal/x/translate/"
    And "src/harness/internal/testkit/launcher/launcher_test.go" is not in the stage's own diff
    And "src/harness/internal/tools/endpoint/endpoint_test.go" is not in the stage's own diff
    And E is the commit the "Main repairs (P-100)" block names last as E, and the "Stage 10.2 lanes (P-73)" block names it as the current E

  Scenario: Review findings are fixed in repair commits before any lane (P-129)
    When each R the "Review fixes (P-129)" block names is read against git
    Then item 8 names the full hash of an R, and items 4 to 7 each name an R or a closing entry with its reason
    And each named R has one parent, is authored "forge-engineer@local" and changes only own-diff paths, none under runs/
    And "ff8ac423" is an ancestor of each named R, and each named R is an ancestor of E
    And "lanebase-6c3a8cb.txt" is the same at "ff8ac423" and at each named R
    And E is not "ff8ac423"
    And item 8's R changes both "paragraphs.go" and "paragraphs_fence_test.go" in "src/harness/internal/x/translate/" since "ff8ac423"
    And E's "src/harness/internal/x/translate/paragraphs_fence_test.go" declares "func TestParagraphsCloseAFenceOnlyAtItsLength(" exactly once
    When "GOWORK=off go -C src/harness test -count=1 -v -run '^TestParagraphsCloseAFenceOnlyAtItsLength$' ./internal/x/translate/" runs in a fresh detached worktree of E
    Then it exits 0 with "--- PASS: TestParagraphsCloseAFenceOnlyAtItsLength" and the package's ok line
    When the same command runs in a fresh detached worktree of "ff8ac423" into which only E's "src/harness/internal/x/translate/paragraphs_fence_test.go" is written
    Then it exits 1 with "--- FAIL: TestParagraphsCloseAFenceOnlyAtItsLength" and no build failure
    And H's runs/ holds no win, wsl, lanerun, lockbusy or lockturn file of "ff8ac42", at most one "gatetest-ff8ac42-" log, exactly one "p125-ff8ac42-" log and no "p129-" file
    And the commit adding each "-ff8ac42-" file is an ancestor of the oldest named R
    And every runs/ file carrying the sha7 of a superseded R is at H byte for byte as its commit added it, and the description names it under that superseded R

  # Read under P-141 (4): the last clause (each qualifying lane record of E prints the ui/transcript and
  # x/translate/view coverage figures) is replaced by the scenario "Windows attempt 1 on 26ce9971 ends
  # Stage 10.2's lanes, and changed-coverage proves its packages (P-141)".
  Scenario: The ui/transcript pin leaves only through R2 (P-136)
    When R2 is the one commit both the "Stage 10.2 lanes (P-73)" and "Main repairs (P-100)" blocks name with kind "repair (P-108 (5b), P-136)" and neither names with kind "repair (P-108 (5b))"
    Then R2 has one parent, is authored "forge-engineer@local", holds "7a96e675" and changes only own-diff paths
    And R2 deletes only the "src/harness/internal/ui/transcript" entry line of "tools/harness-gate/coverage.go", or its parent no longer holds it, the "Main repairs (P-100)" block says a merge of main brought the deletion, and R2 changes nothing under "tools/harness-gate"
    And H's "tools/harness-gate/coverage.go" holds no bare or platform-qualified "src/harness/internal/ui/transcript" key
    And from H's merge base with origin/main to H, "tools/harness-gate/coverage.go" adds no line and deletes at most its "testkit/fakesoffice/cmd/soffice" line and its "src/harness/internal/ui/transcript" entry line, each once, matching its numstat, and nothing else under tools/harness-gate changes
    And the "Stage 10.2 lanes (P-73)" block lists "win-7a96e67-20261219T1811Z.txt" as attempt 1 of the superseded E "7a96e675", and H's runs/ holds that record
    And H's runs/ holds no "wsl-7a96e67-" record or "lanerun-wsl-7a96e67-" log

  # Read under P-141 (4) with E 26ce9971: the clauses on S, M and E hold as written; the clauses from
  # "every commit of git rev-list --first-parent E..HEAD" to the end are replaced by the scenario
  # "Windows attempt 1 on 26ce9971 ends Stage 10.2's lanes, and changed-coverage proves its packages (P-141)".
  Scenario: Both lanes prove the stage on the head holding Stage 3.12's repairs (P-73)
    When S is the one commit git log origin/main --fixed-strings --grep "[impl] Operator Test Gate Commit on Main" prints, and the "Stage 10.2 lanes (P-73)" block names it and M
    Then M differs from S, S is an ancestor of M and not of M^1
    And git merge-tree --write-tree M^1 M^2 exits 0 and prints M's tree, M is authored "forge-merger@local" and M^2 is on origin/main, or exits 1 and M differs from its result in exactly the files the "Agent merge (P-66 (3))" block lists
    And M, "3fd55869", "5486eb59" and S9, the one commit git log origin/main --fixed-strings --grep "[impl] Harness Gate Tests Within the Per Iteration Limit" prints, are ancestors of E
    And in the "Main repairs (P-100)" block every G or R named with its kind is on H's first-parent chain, one base note G is the oldest and the rest are repairs, the candidates oldest first are "G, R, R2, R3", E is "26ce9971", the newest, every older one is stated superseded and E is not, and E is neither "3fd55869" nor "5486eb59", no Forge merge, and has one parent
    And exactly one first-parent non-merge commit of "3fd55869"..H adds a lanebase- file under runs/: G, with one parent, authored "forge-engineer@local", whose name-status is only that add
    And that file is at H the single line "lane base (P-108): S9 <S9>, (m) <5486eb59>, B <3fd55869>" and unchanged since G
    And G is that block's base note, and E is G, or G is an ancestor of E and E has one parent, is authored "forge-engineer@local" and changes only own-diff paths
    And E's "tools/harness-gate/coverage.go" does not hold "testkit/fakesoffice/cmd/soffice"
    And E is authored "forge-engineer@local"
    And the "Main repairs (P-100)" block names Forge's passing build log on E, its src/harness test gate green under P-129 (A2) or covered (P-125) by E's one committed passing p125- log, and P-52's tools/harness-gate root ok line or E's committed passing gatetest- log

  # P-90 (C6), (C7) and P-141 (1): the rollout revision is "8f52b424", the last commit adding -3fd5586- files.
  Scenario: Queue rollout resets refusals but preserves the interrupted attempt
    When the files carrying "-3fd5586-" under runs/ at "8f52b424" are compared by blob hash with the same paths at H
    Then there are 8, each at H with the same blob, and H holds no other "-3fd5586-" path
    And the "Lock refusals (P-64)" block lists the "lockbusy-win-3fd5586-" refusals with P-90 (C6)'s stamps and holder pids, each held and each file the three-line refusal with no build line, as historical holds on "3fd55869" excluded from both P-64 (4) counts
    And the two "20261216T1240Z" files in runs/interrupted/ are one unsealed acquired Windows attempt of "3fd55869f79328c184a09e24cb931d0dea21db87", its only one, which the "Stage 10.2 lanes (P-73)" block lists as its attempt 1 under that E alone
    And no runs/ file H's own commits add after the rollout carries "-3fd5586-" in its name or the line "commit: 3fd55869f79328c184a09e24cb931d0dea21db87", and every launch the "Stage 10.2 lanes (P-73)" block lists runs under a ticket of its own E, none naming it
    And each outer lanerun- log H's own commits add after the rollout is the one launch the "Stage 10.2 lanes (P-73)" block lists for it, under its E and ticket "<sha7>-<lane>", with P-44 (3a)'s detached start, runner and outer pids, worktree, launcher build, absolute -File and --evidence paths, sealed log and record, and result, its record's started: line standing in for the process creation time no file records
    And no lane has a fourth attempt on a commit, and the first Windows attempt of "26ce9971145cd11bc8c3612201dcc8346a20c3e8" acquired the lock in under 1 s under ticket "26ce997-win", attempt 1 of 3 in the "Stage 10.2 lanes (P-73)" block
    And H's runs/ holds no path whose last element starts "wsl-26ce997-" or "lanerun-wsl-26ce997-", and the "Stage 10.2 lanes (P-73)" block reads "WSL: not run (lanes end, P-141)"
    And every outer lanerun- or lockturn- log H's own commits add after the rollout holds the lock line and a build hash on origin/main descending from Stage 3.15's squash "975f3c46", or is an interrupted attempt named "build: missing (interrupted, P-90 (C4))"
    And H's own commits add no lockbusy- or lockturn- log after the rollout, and the "Lock refusals (P-64)" block counts 0 held refusals for E "26ce9971145cd11bc8c3612201dcc8346a20c3e8"

  # The record clauses of "Windows attempt 1 on 26ce9971 ends Stage 10.2's lanes, and changed-coverage
  # proves its packages (P-141)". Under P-150 (5) its chain after H' = 7aaeaf1b is the eight commits the
  # next scenario admits, and its #764 clauses are the read-back scenario's.
  Scenario: Windows attempt 1 on 26ce9971 ends Stage 10.2's lanes, and changed-coverage passes on H' on both hosts (P-141)
    When H's runs/ names carrying "-26ce997-" are read with the record commit "122d037d"
    Then they are exactly "lanerun-win-26ce997-20261219T2208Z.txt" and "win-26ce997-20261219T2208Z.txt", each the same blob at H and at the record commit
    And the record's line 2 is "commit: 26ce9971145cd11bc8c3612201dcc8346a20c3e8", its line 1418 is "harness-gate: --keep-going: ran 14 of 14 gates, failed 3: test coverage budget" and its last line is "sha256: c101c4906c6a7de51f484c7e900a64b2e7da967b2c069d34acc14aeb6574c6e9"
    And git log --first-parent --no-merges --diff-filter=A "122d037d"..H prints nothing under runs/
    And the "Lanes end (P-141)" block names E "26ce9971145cd11bc8c3612201dcc8346a20c3e8", the record and the record commit, the counts H's runs/ gives for E, and the line "Stage 10.2's lanes end on E under P-141 (1); no lane record of E qualifies; the two-lane proof of Stage 10.2's integrated code is Stage 10.3's records."
    And for each of "Windows, WSL" the newest run the "Changed coverage (P-141)" block lists derives to "(i) pass" on H' "7aaeaf1b", on H's first-parent chain, with exit 0, no FAILED: line and a floor 85 line at 85 or over for each of the five packages

  # The git clauses of "Windows attempt 1 on 26ce9971 ends Stage 10.2's lanes, and changed-coverage
  # proves its packages (P-141)", read under P-150 (5) with H0 = H' = 7aaeaf1b. Its #764 comment clauses
  # are read by the scenario "The crew-fix evidence on #764 reads back by P-144 (3) ...".
  Scenario: The lanes-end fixes and the eight commits after H' are each admitted (P-141, P-150 (1), (1b))
    When git log --first-parent --no-merges --author="forge-engineer@local" "122d037d"..H prints, oldest first, exactly the fixes the "Lanes-end fixes (P-141)" block lists, after one clean Forge merge of main, each with one parent, the author, M or A lines on own-diff paths outside tools/harness-gate and runs/ that its entry quotes with its parent and author, and Forge's results on their full hashes reading "passed, passed, failed, failed, passed", the newest passed
    And git rev-list --first-parent "7aaeaf1b"..H prints exactly "11f508d2, ccf3f468, 2c2b6b95, 216e5022, e0fd84a1, 565623b7, 9bd6e168, 1a14008f"
    Then "2c2b6b95" and "11f508d2" are clean Forge merges of main
    And "1a14008f" is Forge's merge of "7aaeaf1b" and a commit on origin/main whose merge-tree exits 1 with tree "20f80b48104d4dc51a366c88286645bc9504d45e" and conflicts only in "src/harness/internal/ui/msg/msg.go", and differs from that tree only there
    And the squash's "src/harness/internal/ui/msg/msg.go" is "20f80b48104d4dc51a366c88286645bc9504d45e"'s with its conflict marker lines removed
    And the other 5 are crew fixes: one parent, authored "forge-architect@local", subject "fix(ws-harness-dsh-m5-phase-live-sharing-translation-and-remaining-ui-stage-translation-seam-web-provider-and-reasoning-view): address review comment", only M or A lines under src/harness/ or docs/, none under runs/ or tools/harness-gate and none "src/harness/internal/connect/mcp/fleet/fleet_branches_test.go"

  # P-144 (3) and P-150 (4), (5), read from #764's comments and never from the agent's files. Run 2 is
  # (g) on ui/transcript's 84.1% < 85, so P-150 (5)'s coverage clause fails as the plan gap the summary
  # names (P-93 (3), a later stage's raise): this scenario asserts that rejection, not a pass.
  Scenario: The crew-fix evidence on #764 reads back by P-144 (3), and run 2 leaves ui/transcript unaccepted (P-150 (4), (5))
    When the comments of that PR are read with gh api
    Then exactly one comment begins "Crew fixes index (P-150)", each comment it lists is on that PR and begins with its unique heading, and each output's parts run 1 to n and rebuild to the sha256sum and count of its first part's header
    And each command line of the summary names one output by its command, exit, sha256sum, count and parts, each run line has its ordinal, its command on the squash's parent B with its limit, its exit, read set and the outcome and accepted packages its output derives by P-150 (3ii), each failed binary of an (n) run has its passing standalone check listed before the next run, and at most two abandoned launches have outputs with exit none and no changed-coverage: line
    And the summary's squash line names the squash, H, H' and the host, and its commit list is git rev-list --first-parent from the records commit "122d037d", the newest first-parent commit adding a runs/ file, to H, oldest first, each entry's parents, tree, author, subject and name-status as git prints them, the lanes-end fixes in the "Lanes-end fixes (P-141)" block's order ending at H', and each crew fix's finding paired by P-135 (3c): the finding of the first #764 reply made at or after the fix and before the merge, at a file it changes or ":0" and made before it, or "unpaired" when there is no such reply
    And the merger-resolved merge's output is exactly what its six checks print when rerun: its forge-merger@local author and parents, its second parent on origin/main, merge-tree exit 1, the diff against that tree only in the conflicted files, and each conflicted file at the squash equal to that tree's with its conflict marker lines removed
    And every output is on the squash and host, the package checks are the list, scenario list and go test -json commands of each package the crew fixes change, in order with exit 0, the cover command names exactly those packages, no other output is outside the merge and changed-coverage ones, and each changed file's selection and verdict and each test's final Action line are those the outputs derive by P-134 (5e) (e1), (e4)
    And each package's cover line reads its figure in the six-package cover output and its F(p) from the squash's tools/harness-gate/coverage.go, in the read set exactly when under F(p) and otherwise accepted by its own-test figure
    And "ui/transcript" is the one package neither P-150 (3i) nor a run accepts, after the terminal run 2 "(g)" accepting none, so P-150 (5)'s coverage clause fails on it, and the summary's one plan gap line names the run's command, output, exit 1, B, read set at F(p), and the package's line and diagnostic under the FAILED: line its output holds

  # E 26ce9971's entry carries no "cover read under P-133" line, so the scenario "E's gate cover read
  # under P-133 holds" reads E only as its P-133 (5a) green candidate (the (5a) step below); this is
  # the green branch (P-129 (A2b)) of "E's gate evidence meets P-125". A kill message under the green
  # run is placed by the green step and judged by the (5a) step.
  Scenario: E's gate evidence meets P-125 on its green branch (P-129 (A2b))
    When E's entry in the "Main repairs (P-100)" block and H's committed p125- and gatetest- logs of E are read
    Then E is not "ff8ac423"
    And E's src/harness test gate is green under P-129 (A2b): no cover read under P-133 line, covered (P-125) claim, quoted --- FAIL: line, Forge kill message outside the green run's lines or p125- log of E, and one raw test log named as the run with "green under P-125 (1) (P-129 (A2))" under it, beside at most one information only line naming the first run of a retry
    And E is green as P-133 (5a) defines it: not "7a96e675", no cover read under P-133 line or p125- log, and any kill message its green run quotes stands under that run's name with its line, the (1c) attestation and "killed part: no failure (P-133 (5a))"
    And P-52 holds by the root ok line quoted under the green run, or, where the entry says Forge's log holds no tools/harness-gate section, by the newest of at most two committed gatetest- logs of E passing P-124 (3)
    And no test is in the cover tables of two candidates the block lists as covered (P-125)
    And the description names <mb>, E's merge base with origin/main, and from <mb> to E only "tools/harness-gate/coverage.go" changes under tools/harness-gate, adding no line and deleting at most its "testkit/fakesoffice/cmd/soffice" line and its "src/harness/internal/ui/transcript" entry line, each once

  Scenario: A mixed changed-coverage run gets one outcome by P-141 (3b) (v)'s precedence and (vi)'s count
    When the "Changed coverage (P-141)" block lists each run with its host, H, start, exit code, quoted changed-coverage: lines and outcome
    Then each run's recorded outcome is its own outcome by (v)'s order and (vi)'s count, no host and head runs after its (iii) 3 of 3, and only a (iii) run lists a go test output, one per failed binary outside the five
    And the next run on a (ii) run's host is on a later head holding a lanes-end fix the "Lanes-end fixes (P-141)" block lists under that package

  Scenario: P-141 (3b) (v)'s example outputs derive as the plan says
    When this output with exit 0 is derived by (v)'s order:
      """
      changed-coverage: github.com/smartpcr/agent-plugin/src/harness/internal/x/translate >= 91.2% floor 85 partial (40 of 212 test binaries)
      changed-coverage: github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/model >= 88.4% floor 85 partial (41 of 212 test binaries)
      changed-coverage: github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/web not judged (test binary github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/web.test failed)
      changed-coverage: github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/view not judged (test binary github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/web.test failed)
      changed-coverage: github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript not judged (test binary github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/web.test failed)
      """
    Then its own outcome is "(ii)" for "x/translate/web"
    When this output with exit 0 is derived by (v)'s order:
      """
      changed-coverage: github.com/smartpcr/agent-plugin/src/harness/internal/x/translate >= 91.2% floor 85 partial (40 of 212 test binaries)
      changed-coverage: github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/model >= 88.4% floor 85 partial (41 of 212 test binaries)
      changed-coverage: github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/web not judged (test binary github.com/smartpcr/agent-plugin/src/harness/internal/testkit/web.test failed)
      changed-coverage: github.com/smartpcr/agent-plugin/src/harness/internal/x/translate/view not judged (test binary github.com/smartpcr/agent-plugin/src/harness/internal/testkit/web.test failed)
      changed-coverage: github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript not judged (test binary github.com/smartpcr/agent-plugin/src/harness/internal/testkit/web.test failed)
      """
    Then it is (iii) with one go test output for each of "testkit/web"
    When this output with exit 0 is derived by (v)'s order:
      """
      changed-coverage: not judged (limit during discovery)
      """
    Then it is (iii) with one go test output for each of ""
