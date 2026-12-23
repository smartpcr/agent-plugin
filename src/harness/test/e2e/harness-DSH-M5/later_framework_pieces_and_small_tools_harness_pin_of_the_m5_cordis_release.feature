@story-harness:DSH-M5 @phase-later-framework-pieces-and-small-tools @stage-harness-pin-of-the-m5-cordis-release @setup-inline
Feature: Harness Pin of the M5 Cordis Release
  Stage 2.6 of harness:DSH-M5 (DH-S-49, P-9) re-pins src/harness to
  github.com/smartpcr/agent-plugin/src/go v0.1.5, the tag src/go/v0.1.5 that peels
  to M 4bac1bb7, and records RM-1. #775 merged as e8757d14 from head 34927881
  with Windows attempt 1 on (b') a772ab28 only, so scenarios 3 and 4 read the
  merged history as P-138 (3) reads it. Every check reads this clone: origin/main,
  its tags and the merged PR's head (refs/pull/<n>/head) are fetched with git,
  the PR description is read with gh, and nothing is skipped when a service is
  missing.

  Scenario: The pin names a base-branch revision
    Given git is on PATH and this clone has full history
    And origin/main and its tags are fetched
    And Stage 2.6's merged PR "Harness Pin of the M5 Cordis Release" and its head are fetched from origin
    And this checkout holds the PR's squash commit and the PR head's src/harness/go.mod pin line
    And the Go toolchain of src/harness is "go1.27.5"
    When "GOWORK=off go -C tools/harness-gate test -count=1 -run 'TestPinsResolveToCommittedModules' ./modcheck" runs
    And "GOWORK=off go -C src/harness list -m github.com/smartpcr/agent-plugin/src/go" runs
    Then "GOWORK=off go -C tools/harness-gate test -count=1 -run 'TestPinsResolveToCommittedModules' ./modcheck" exits 0 and ran a test
    And "GOWORK=off go -C src/harness list -m github.com/smartpcr/agent-plugin/src/go" prints exactly "github.com/smartpcr/agent-plugin/src/go v0.1.5"

  Scenario: A release build sees the new API
    Given git is on PATH and this clone has full history
    And the Go toolchain of src/harness is "go1.27.5"
    And src/harness/go.mod requires "github.com/smartpcr/agent-plugin/src/go v0.1.5" and replaces nothing
    When "GOWORK=off go -C src/harness build ./..." runs
    And "GOWORK=off go -C src/harness mod tidy -diff" runs
    And "GOWORK=off go -C src/harness doc github.com/smartpcr/agent-plugin/src/go/cordis Context.OnFiber" runs
    Then "GOWORK=off go -C src/harness build ./..." exits 0
    And "GOWORK=off go -C src/harness mod tidy -diff" exits 0 and prints nothing
    And "GOWORK=off go -C src/harness doc github.com/smartpcr/agent-plugin/src/go/cordis Context.OnFiber" prints the method "func (c *Context) OnFiber("
    And the module "github.com/smartpcr/agent-plugin/src/go" resolves to "v0.1.5" in the module cache, whose cordis package declares Context.OnFiber

  Scenario: Re-pin PR is three scoped commits plus the rerun on the repair, and the tag peels to M
    Given git is on PATH and this clone has full history
    And origin/main and its tags are fetched
    And Stage 2.6's merged PR "Harness Pin of the M5 Cordis Release" and its head are fetched from origin
    And the PR merged as squash "e8757d14" from head "34927881", the merged history P-138 (3) reads
    And gh is signed in, and the PR description and each evidence comment it points to are read
    When the PR head's first-parent commits are classed by the roles the "Commits" block names
    And (b') is chosen by "git log --first-parent --no-merges --format=%H a772ab28..34927881 -- docs/stories/harness-DSH-M5/evidence/DH-S-49.md"
    And "git rev-parse e8757d14^{tree}", "git rev-parse 34927881^{tree}" and "git log -1 --format=%ae %P 628d632e" run
    Then (a) lists exactly "src/harness/go.mod" and "src/harness/go.sum"
    And (b) lists exactly "docs/stories/harness-DSH-M5/evidence/DH-S-49.md"
    And (c) lists only records under "docs/stories/harness-DSH-M1/evidence/runs/" naming (b), named in the PR description as superseded by P-68
    And (s) adds exactly the seven files of P-88 (1) naming "f96998b4", each with its whole-file SHA-256 and trailer hex, named as superseded by P-88
    And (m) deletes exactly the soffice line of "tools/harness-gate/coverage.go" and adds none, or the "Main repairs (P-88)" block says main removed it first
    And each (r) reorders DH-S-49.md block for block under P-81 (4) and is named in the PR description
    And each superseded records commit, superseded-target refusal commit and refusal or record commit of (b') has its P-81 (2), P-88 (3a) or P-71 (5) shape
    And every other commit between (b) and the PR head, apart from the review fix, is a clean Forge merge of main under P-57
    And the selector prints only the review fix "628d632e5726c62b879b4a69783ee1be19257c90", which is no (r), so no base-note commit (n) exists and (b') is "a772ab2813454428b83d935347af19a967c1e3c9"
    And (b') meets P-88 (3a) and the "Main repairs (P-88)" block names it with its kind and Forge's result on its SHA, read as the block records it
    And the review fix prints "forge-architect@local" and the one parent "f02507a5", and changes only line 5 of DH-S-49.md, the header paragraph "Evidence record of [impl.md DH-S-49]"
    And there is no (c'), and the records of (b') are judged only by the scenario "The rerun on the entry removal is settled as P-88 settles it"
    And both tree hashes print "1304d3f744a356bd72faf44faecaed6a6587f225"
    And "git rev-parse --verify --quiet refs/tags/src/go/v0.1.5^{commit}" prints M "4bac1bb7c676d6642b539af8a3f760f730b077ef"

  Scenario: The rerun on the entry removal is settled as P-88 settles it
    Given git is on PATH and this clone has full history
    And origin/main and its tags are fetched
    And Stage 2.6's merged PR "Harness Pin of the M5 Cordis Release" and its head are fetched from origin
    And the PR merged as squash "e8757d14" from head "34927881", the merged history P-138 (3) reads
    And gh is signed in, and the PR description and each evidence comment it points to are read
    And (b') is the commit the "Main repairs (P-88)" block names
    When the PR head is checked out in a temporary worktree
    And "git ls-tree -r --name-only 34927881 -- docs/stories/harness-DSH-M1/evidence/runs/" runs in it
    And harness-gate built from it runs "lanediag --check --out docs/stories/harness-DSH-M1/evidence/runs" in it
    And for each listed file whose name carries "-a772ab2-", the commit that added it and "git diff --quiet <A> 34927881 -- <path>" are read
    And the header and summary lines of "win-a772ab2-20261219T0949Z.txt" are read
    Then lanediag --check exits 0
    And the listed files carrying "-a772ab2-" are exactly "lockbusy-win-a772ab2-20261219T0653Z.txt" added by "e41f9811", and "lanerun-win-a772ab2-20261219T0949Z.txt" and "win-a772ab2-20261219T0949Z.txt" added by "eb482be5", each unchanged since
    And no "wsl-a772ab2-", "lanerun-wsl-a772ab2-" or "runs/interrupted/" file carries "-a772ab2-"
    And the record reads "commit: a772ab2813454428b83d935347af19a967c1e3c9", "tree: clean" with its parenthesis, "harness-gate: --keep-going: ran 14 of 14 gates, failed 2: coverage budget" and "exit: 1"
    And the record and the PR description show coverage failing only through the "boot/builtin" binary in "TestReleaseResumeDoesNotRestoreAnAttachedPlugin" and budget failing only in "TestBudgetDirSourceFirstMatches"
    And the PR description lists the record as Windows attempt 1 of 3 on (b'), its one session try as iteration 26, "BudgetEnv", exit 121, held refusal 2 of 6 and no result, and WSL as 0 of 3
    And under P-138 (1) the record is not qualifying and neither covered nor accepted, and the "Accepted failures (P-45)" block reads "None"
    And the "Superseded runs (P-88)" block names the seven "f96998b4" files with their whole-file SHA-256 and trailer hex
    And the "Main repairs (P-88)" block names (m) with its diff, the soffice lines "90.3%" on WSL and "90.9%" on Windows, and the go test output with its exit code
