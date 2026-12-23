@story-harness:DSH-M5 @phase-external-children-client-tools-connectors-and-authored-plugins @stage-background-workflow-jobs-lane-proof @setup-inline
Feature: Background Workflow Jobs Lane Proof (Stage 5.11, P-59, read under P-185)
  Stage 5.11's PR is the lane proof of Stage 5.8's integrated code (squash cf710b3c). P-185 ends
  its lanes at Windows attempt 2 on G2 ed7e2ae6 with nothing accepted. Every scenario reads this
  clone: the merged PR's head (refs/pull/<n>/head) and origin/main are fetched, the committed
  records are read with git, and the PR description and its evidence comments are read with gh.
  The Git part runs under service:repo-files; the gh reads under service:github-test-repo, whose
  preflight is "gh auth status" and which fails "fail (preflight: gh)", never skips.

  Background:
    Given git is on PATH and this clone has full history
    And origin/main is fetched fresh with "git fetch origin main"
    And Stage 5.11's merged PR "Background Workflow Jobs Lane Proof" and its head are fetched from origin
    And E is the commit named by the latest-stamped lane record the PR head adds under runs/

  Scenario: Final evidence commit holds main's five notes before the run-start line
    When persisted.notes is read at E and at "4894a60b"
    Then after "schedule/seen 0->1" E's file holds, in order, each line exactly as at "4894a60b":
      | type                  | digest   |
      | subagent/started 1->1 | 4c62226a |
      | subagent/started 1->1 | 362eb8eb |
      | approval/asked 2->2   | c4742aca |
      | grant/created 1->1    | 567af466 |
      | browser/state 0->1    | 9304a1a9 |
    And the next line is "workflow/run-start 1->1" with digest "32cb1c65"
    And P-158 (2) holds: every line of the file at "git merge-base origin/main E" is present at E
    And P-158 (3) holds: every line of the file at "git merge-base origin/main HEAD" is present at the PR head

  Scenario: Inventory accounts for every persisted type at the final evidence commit
    Given E is checked out in a temporary worktree
    When "GOWORK=off go -C src/harness test -count=1 -run 'TestInventory$' ./internal/session/store/allevents" runs in it
    Then it exits 0 with no "has no line in persisted.notes" problem

  Scenario: Both lanes prove the integrated Stage 5.8 code
    Given gh is authenticated and the PR description and its evidence comments are read
    And the PR description holds a "**Lanes end (P-185).**" block naming E's full hash as G2
    When the integration merge M and E are checked with git
    Then M is "e6e2c95d", the first commit of "git rev-list --first-parent --reverse origin/main..HEAD" that holds Stage 3.12's squash "[impl] Operator Test Gate Commit on Main", and a clean Forge merge of main
    And E is a single-parent "forge-engineer@local" commit whose own diff is not empty, never M nor a merge
    And "git grep -F testkit/fakesoffice/cmd/soffice E -- tools/harness-gate/coverage.go" prints nothing
    And M, "cf710b3c" and Stage 3.12's squash are ancestors of E
    And E's DH-S-52.md holds ", S16 <S16>, S18 <S18>" once, and S16, S18 and "dc722122" are ancestors of E
    And S2 and S17 of E's "Lane evidence base (P-112):" line are ancestors of E, and the line names no R
    And the "Preview hold (P-112 (8))" block holds a passing H on G2 for E, and its (i) and (ii) hold on E
    And the "Stage 5.8 lane proof (P-59)" block lists G2's Forge gates as passed under P-169 (1), never carried and never with P-106 (4)'s label, and E's own diff names only docs evidence paths
    And the "Main repairs (P-98)" block names (m) "785902c3", whose own diff deletes only the soffice line of coverage.go
    And the superseded (m) "785902c3" attempt and its three tries are listed and count for nothing on G
    When the lane records of E are listed per lane by stamp
    Then E has exactly the Windows records "win-ed7e2ae-20261221T2333Z.txt" and "win-ed7e2ae-20261222T0922Z.txt" and no WSL record
    And each record of E is complete: E's full hash, "tree: clean", an "exit:" line and a sealed "sha256:" line
    And the "Earlier records (P-84)" block enters "win-ed7e2ae-20261221T2333Z.txt" in its own item as a covered attempt, Windows attempt 1 of 3 on G2, not qualifying, its budget gate passing
    And the "Earlier records (P-84)" block enters "win-ed7e2ae-20261222T0922Z.txt" in its own item with attempt number 2 and the case "budget not covered (P-162 (3)); lanes end (P-185 (1))"
    And no lane record or lanerun, lockbusy or lockturn log of E is stamped after "20261222T0922Z"
    And each outer lanerun log of E holds the lane lock, one "acquired after" line, one queue line, one "lane lock free" state line, no wait, and a build hash that passes P-90 (C4)'s ancestry checks, its "acquired after" quoted on a line of the "Stage 5.8 lane proof (P-59)" block naming that run
    And every lockbusy log the PR adds holds "lanerun: not acquired within 0s", and every lockbusy and lockturn log it adds is sealed and entered in the "Lock refusals (P-64)" block with its P-90 (C2) classification (a turn refusal, exit 124, or queue busy, exit 125), lookup and build
    And E's held refusals, counted by P-90 (C2), are at most 6 and span at most 1440 minutes
    And the "Earlier records (P-84)" block lists "interrupted/win-e6e2c95-20261215T1841Z.txt" and "interrupted/win-e6e2c95-20261216T1255Z.txt" as attempts 1 and 2 on M, each gate record without an "exit:" or "sha256:" line
    And M's two interrupted lanerun logs hold no build line and have at the PR head the blob of the commit that added or moved them
    And the "Superseded runs (P-69)" block lists the six "c66ec89" run files, each present at the PR head
    And "wsl-c66ec89-20261214T0606Z.txt" and "wsl-c66ec89-20261214T0606Z-rehearse.txt" are under runs/
    When lanediag --check runs by P-90 (C3)'s rule for the launcher on a checkout of the PR head
    Then it exits 0
    And the "Stage 5.8 lane proof (P-59)" block names the built lanediag --check command, an origin/main build hash and exit 0

  Scenario: Proof PR changes only what P-59 allows
    Given gh is authenticated and the PR description and its evidence comments are read
    When "git diff --name-only $(git merge-base origin/main HEAD) HEAD" is listed on the PR head
    Then each merge commit of the range is a clean Forge merge of main
    And it names only "docs/stories/harness-DSH-M5/evidence/DH-S-52.md", lane records and lanerun, lockbusy and lockturn logs under runs/, and step 2's fix set of "cf710b3c"
    And it names no path under tools/ other than "tools/harness-gate/coverage.go"
    And coverage.go's "-U0" diff adds no line and deletes only its soffice and preview pin lines, its numstat matching
    And the "Preview hold (P-112 (8))" block names no R, so "src/harness/internal/ui/preview/preview_cover_test.go" is not named
    And the "Main repairs (P-98)" block names (m) "785902c3", whose own diff deletes only the soffice line of coverage.go

  Scenario: The ed7e2ae6 compiler crash is a covered attempt only after three clean rebuilds (P-173)
    Given gh is authenticated and the PR description and its evidence comments are read
    When the lines of "win-ed7e2ae-20261221T2333Z.txt" and its outer log "lanerun-win-ed7e2ae-20261221T2333Z.txt" are read
    Then the record names "commit: ed7e2ae6fb2e6f8f91cee0c5851e6bd068f8a243", "tree: clean", "harness-gate: --keep-going: ran 14 of 14 gates, failed 2: test cross-compile", "exit: 1" and a sealed "sha256:" line
    And its cross-compile section's only FAIL line names "dsh-windows-arm64.exe ./cmd/dsh" and is followed by "# github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite" and a line beginning "C:\Program Files\Go\src\sync\atomic\type.go:47:6: internal compiler error:"
    And every other build and listing line of that section begins "ok"
    When "git diff --name-only $(git merge-base origin/main ed7e2ae6) ed7e2ae6" and "git diff --name-only cf710b3c~1 cf710b3c" are listed
    Then neither listing names a path under "src/harness/internal/session/store/sqlite/"
    When the compile-session launches for windows/arm64 on ed7e2ae6 are read in launch order across the "Earlier records (P-84)" and "Lock refusals (P-64)" blocks
    Then every launch carries its "session started:" line, UTC yyyy-MM-ddTHH:mm:ssZ, directly before its "invocation:" line
    And no launch is quoted in both blocks, and each session is quoted in "Earlier records (P-84)" with the invocation "lanerun --lock C:\ProgramData\dsh-lanes\lanes.lock --ticket ed7e2ae-win --wait 0s --hold 60m"
    And every launch before the first session with a result is a refusal P-173 (4) permits, quoted only in "Lock refusals (P-64)", or a session with no result it permits
    And the first session with a result passes under P-173 (4)
    And the "Earlier records (P-84)" block enters "win-ed7e2ae-20261221T2333Z.txt" in its own item as a covered attempt, Windows attempt 1 of 3 on G2, not qualifying, its budget gate passing
    And the "Earlier records (P-84)" block names "TestAPinChangeRedrawsTheRowMenu" and "TestHostUnloadDuringAStartEndsTheAttachment" with their P-33 (2) evidence
    And the paragraph "Windows `cross-compile` of E not covered (P-84 (3) (f), case (b))" is followed by "Settled by P-173: covered attempt."
    And "win-ed7e2ae-20261222T0922Z.txt" started after the session's launcher returned and prints "harness-gate: PASS cross-compile" at its line 1728

  Scenario: The Earlier records (P-84) parts stay bounded and in place (P-177)
    Given gh is authenticated and the PR description and its evidence comments are read
    When the body's pointer lines whose heading begins "### Earlier records (P-84), part " are listed and each comment is read with gh api
    Then those pointer lines are consecutive and numbered 1 to n in order with one n
    And comment "7923987747" is part 1 and comment "7923988605" is part 2
    And each part's issue_url ends in "/issues/761", its body begins with its "### Earlier records (P-84), part <k> of <n>" heading and holds at most 60000 characters
    And part 1's "####" headings are exactly "ed7e2ae6 (G2, E; P-162 (2), P-169 (1))" then "dc722122 (P-162)"
    And part 2 holds the "####" headings "`785902c3` ((m), superseded by P-112)", "`e6e2c95d` (M, superseded by P-98)" and "ed7e2ae6 (G2), continued: compile session for windows/arm64 (P-173 (4))" in that order
    And every record of G2 other than "win-ed7e2ae-20261221T2333Z.txt" is entered only under a "#### ed7e2ae6 (G2), continued: " heading after the compile-session section, never in part 1

  Scenario: Windows attempt 2 on ed7e2ae6 ends Stage 5.11's lanes (P-185)
    Given gh is authenticated and the PR description and its evidence comments are read
    When "win-ed7e2ae-20261222T0922Z.txt" is read at the PR head
    Then it names "commit: ed7e2ae6fb2e6f8f91cee0c5851e6bd068f8a243" and "tree: clean" and holds "harness-gate: --keep-going: ran 14 of 14 gates, failed 1: budget"
    And its only top-level "--- FAIL:" line names "TestBudgetDirSourceFirstMatches"
    When "git ls-tree -r --name-only <h> -- docs/stories/harness-DSH-M1/evidence/runs" is listed
    Then it holds exactly the two "win-ed7e2ae-" records "20261221T2333Z" and "20261222T0922Z" and no "wsl-ed7e2ae-" file
    When the first-parent non-merge commits of "5dc4516c307874b50cf9615dba0efb2046d35fbe..<h>" are listed with their own diffs
    Then none of them changes a path under "docs/stories/harness-DSH-M1/evidence/runs"
    And every line of "git ls-tree -r 5dc4516c307874b50cf9615dba0efb2046d35fbe" under runs/ appears unchanged at the PR head
    And each of them changes only paths P-59 admits
    And the step table's 52.10 evidence (Notes) cell of DH-S-52.md at the PR head ends, after the DH-S-52 step's sentence, with "Lanes end (P-185): Stage 5.11 ran no qualifying lane; the two-lane proof of the integrated code is Stage 17.1's qualifying records." held once, and no other line or cell holds it
    And the "Earlier records (P-84)" block quotes the session "2026-12-22T17:00:11Z" with three "--- FAIL: TestBudgetDirSourceFirstMatches" runs and "lanerun: exit 1", marked "session failed under the lane lock (P-162 (3)); lanes end (P-185 (1))" on a Mark line of the section that quotes it
    And the "**Lanes end (P-185).**" block names G2's full hash, "5dc4516c", both records with their gate lines and the session "2026-12-22T17:00:11Z"
    And the "**Lanes end (P-185).**" block holds "Windows 2 of 3", "WSL 0 of 3" and "held refusals 4 of 6"
    And the "**Lanes end (P-185).**" block holds "ed7e2ae6 ends at Windows attempt 2 (P-185 (1)); nothing accepted."
    And the "**Lanes end (P-185).**" block holds "The two-lane proof of Stage 5.8's integrated code is Stage 17.1's qualifying records on its E (P-185 (2))."
