@story-harness:DSH-M5 @phase-later-framework-pieces-and-small-tools @stage-vendor-search-range-image-and-typescript-client-lane-proof @setup-inline
Feature: Vendor search, range image and TypeScript client lane proof (harness:DSH-M5 Stage 2.7)
  Stage 2.7 proves Stage 2.4's integrated code (b3b6c71c) at its final evidence
  commit E. Under P-128 option A (the operator's answer A to
  stage-2-7-g-lane-failures) its lanes end at Windows attempt 1 on G, kept and
  not qualifying; G becomes E through a passing gatetest log (P-128 (1)); the
  DH-S-49 pointer commit names Stage 3.13's records as the two-lane proof; and
  the PR changes only what P-72 allows. Every check reads this clone: the merged
  PR's head is fetched from origin, its description is read with gh pr view, and
  E's own tests and tsgen run in a temporary git worktree of E.

  # proof: golden; deps: committed limit pages, allevents/testdata and generated TypeScript client at E, Go toolchain from go.mod
  Scenario: Integrated Stage 2.4 code passes its own tests at the final evidence commit
    Given git is on PATH and this clone has full history
    And origin/main is fetched fresh with "git fetch origin main"
    And Stage 2.7's merged PR "Vendor Search Range Image and TypeScript Client Lane Proof" and its head are fetched from origin
    And E is the commit the passing gatetest log of the PR head names, and E holds "b3b6c71c" and S
    And E is checked out in a temporary worktree
    When "GOWORK=off go -C tools/harness-trace test ./..." and "GOWORK=off go -C src/harness test -count=1 ./internal/session/store/allevents ./internal/connect/web/deepseeksearch/... ./internal/media/office/... ./internal/testkit/fakesoffice/... ./internal/wire/tsgen/..." run on E
    And tsgen built from E renders E's protocol schema into a temporary root
    Then both commands exit 0
    And the generated files equal E's src/harness/clients/typescript/ byte for byte
    And E's limitPlanned holds none of the marks "web.web-search-deepseek.", "lsp.", "browser-use." and "computer-use."
    And E's persisted.notes holds both "subagent/started 1->1" lines and the "search/request 0->1" line

  # proof: service:repo-files; deps: full-history checkout of the PR head with origin/main, the committed records and lockbusy logs, PR description read with gh pr view
  Scenario: Both lanes prove the integrated Stage 2.4 code
    Given git is on PATH and this clone has full history
    And origin/main is fetched fresh with "git fetch origin main"
    And Stage 2.7's merged PR "Vendor Search Range Image and TypeScript Client Lane Proof" and its head are fetched from origin
    And E is the commit the passing gatetest log of the PR head names, and E holds "b3b6c71c" and S
    When the PR description is read with gh pr view
    And the commits of "git rev-list --first-parent E..HEAD" are read
    Then "b3b6c71c", S and "caacb02" are ancestors of E
    And E is G, the single-parent base-note commit P-108 (5c) selects, never "caacb02", "0b581eaf" or a clean Forge merge
    And the "Stage 2.4 lane proof (P-72)" block names E's full hash as E
    And S9, the squash commit "[impl] Harness Gate Tests Within the Per Iteration Limit" on origin/main, is an ancestor of E
    And the "Gate failures outside the diff (P-108)" block names both red runs on "0b581eaf" as not accepted
    And "git grep -F testkit/fakesoffice/cmd/soffice E -- tools/harness-gate/coverage.go" prints nothing
    And every commit after E is a clean Forge merge of main, a record, refusal or gate-run log commit of E, or the pointer commit of P-128 (A5)
    And every lockbusy log the PR adds is listed with its holder in the "Lock refusals (P-64)" block

  # proof: service:repo-files; deps: full-history checkout of the PR head
  Scenario: Proof PR changes only what P-72 allows
    Given git is on PATH and this clone has full history
    And origin/main is fetched fresh with "git fetch origin main"
    And Stage 2.7's merged PR "Vendor Search Range Image and TypeScript Client Lane Proof" and its head are fetched from origin
    And E is the commit the passing gatetest log of the PR head names, and E holds "b3b6c71c" and S
    And the PR description is read with gh pr view
    When "git diff --name-only $(git merge-base origin/main HEAD) HEAD" is listed on the PR head
    Then it names only "docs/stories/harness-DSH-M5/evidence/DH-S-49.md", lane records, lanerun, lockbusy and lockturn logs, gatetest logs, lanebase notes, coverage.go and the files a fix of "b3b6c71c" changed
    And each gatetest log is added alone in a single-parent commit and names G's sha7
    And each lanebase note is P-108 (7)'s single line, added alone in G authored "forge-engineer@local" that the "Main repairs (P-100)" block names
    And tools/harness-gate/coverage.go is unchanged or only loses its "testkit/fakesoffice/cmd/soffice" line
    And no file "b3b6c71c" changed is listed unless the "Stage 2.4 lane proof (P-72)" block names a fix

  # proof: service:repo-files; deps: full-history checkout of the PR head with origin/main, the committed records and gatetest log, PR description read with gh pr view
  Scenario: Stage 2.7's lanes end under P-128 option A with attempt 1 on G kept
    Given git is on PATH and this clone has full history
    And origin/main is fetched fresh with "git fetch origin main"
    And Stage 2.7's merged PR "Vendor Search Range Image and TypeScript Client Lane Proof" and its head are fetched from origin
    And E is the commit the passing gatetest log of the PR head names, and E holds "b3b6c71c" and S
    When "git ls-tree -r --name-only HEAD -- docs/stories/harness-DSH-M1/evidence/runs/" and "git diff --name-status 21e6a78b~1 21e6a78b" are read on the PR head
    And the PR description is read with gh pr view
    Then "21e6a78b" adds only "win-1f96f96-20261219T0647Z.txt" and "lanerun-win-1f96f96-20261219T0647Z.txt" under runs/
    And both files are at the PR head byte for byte as "21e6a78b" added them
    And runs/ holds a "gatetest-1f96f96" log whose commit line is G's full hash, whose tree line reads clean and which shows P-124 (3)'s one passing test
    And no lane record, lanerun, lockbusy or lockturn file names G's or a later commit's sha7 other than attempt 1's two files
    And no file of the branch's diff under runs/interrupted/ names G's or a later commit's sha7
    And the "Lanes end (P-128)" block names G's full hash and attempt 1's two files with "attempt 1 of 3 on G; not qualifying (P-128 (2))"
    And the "Lanes end (P-128)" block holds the sentence "Stage 2.7 runs no further lane; the two-lane proof of Stage 2.4's integrated code is Stage 3.13's records (P-128 (4), option A)"
    And the "Lanes end (P-128)" block holds lanediag --check output ending in "exit: 0"
    And the "Lanes end (P-128)" block holds a "waiting capture (P-128 (4) A4)" block that names no lanerun pid
    And the P-128 (A5) pointer search over "21e6a78b..HEAD" prints exactly one commit c, after the newest gatetest log commit of E
    And c has one parent, changes only "docs/stories/harness-DSH-M5/evidence/DH-S-49.md" and removes and adds only its rows "49.12", "49.13" and "49.14"
    And the "Lanes end (P-128)" block names c's full hash
    And rows "49.12", "49.13" and "49.14" at the PR head hold P-128 (A5)'s sentence and not "its PR names the lane records"
    And no "Accepted failures" block names attempt 1
