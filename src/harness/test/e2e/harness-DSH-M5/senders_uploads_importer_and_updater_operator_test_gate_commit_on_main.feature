@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-operator-test-gate-commit-on-main @setup-inline
Feature: Operator Test Gate Commit on Main
  Stage 3.12 carries the operator's commit 52cbb5cc onto main minus its lane-test files, with the
  repairs P-61, P-62, P-67 to P-70, P-75 and P-77 name, and proves its UI on the browser lane.
  "This stage's branch head" is the head of the stage's PR, found through gh and fetched as
  refs/pull/<n>/head; every git diff below reads it as HEAD, except the re-proof of P-80 (2), which is read on
  the e2e branch alone, fetched as refs/remotes/origin/<e2e branch> and never taken from the checkout's HEAD.

  Scenario: The branch holds the operator's commit minus its lane-test files
    Given this stage's branch head with origin/main fetched and 52cbb5cc and 7f7840a4 reachable
    When the stage's diff from origin/main and the operator's diff from 7f7840a4 are listed
    Then the stage's diff lists every path of the operator's diff except the three under src/harness/internal/testkit/web/
    And the stage's diff under src/harness/internal/testkit/web and src/harness/internal/host/routes/workspaces is empty
    And src/harness/internal/ui/feedbackui/testdata/form.golden is in the tree
    And the stage's diff of tools/harness-gate/coverage.go only removes entries: the two delegate/workflow entries, the connect/mcp/fleet and testkit/stubmcp/cmd/stub-mcp entries, and otherwise only entries of P-61's six packages
    And every other path of the stage's diff is a lane record, a listed conflict file, a file of the P-61, lanediag, P-67, P-68, P-69, P-70, P-75 or P-77 commits, or review fix 1610387b's interrupted_test.go

  Scenario: A completed session's page open takes no write lease
    Given the session tests' newEnv over memstore with a store wrapper counting OpenWrite calls
    When the TestCloseInterrupted tests of internal/session run
    Then TestCloseInterruptedSkipsASettledSession and TestCloseInterruptedClosesOnlyAFreeSession pass

  Scenario: The changed packages' tests pass
    Given this stage's branch head and its committed feedbackui goldens
    When the session, sessions route and UI packages' tests run
    And the harness gate's Budget and Guarded tests run
    And the M3 e2e suites are vetted with the e2e tag
    Then each reported ok or exited 0, a Windows TestBudgetStoreAppend failure only on its open or append p95 budget passing its -count=3 run in a fresh worktree of 3c1706b6
    And feedbackui's form.golden and control.golden compared equal without -update

  Scenario: The stage's UI passes the browser lane before it merges
    Given this stage's PR and the browser-lane run dispatched on its branch for its proof commit
    When the run's attempts, jobs and lane.json artifacts are read through gh
    Then every attempt of the run lists exactly its ubuntu-latest and windows-latest jobs, each read from its own platform's artifact
    And the run's head SHA is the proof commit or a clean Forge merge of main on top of it
    And the proof commit's diff lists exactly the five fixture paths and its three testkit/web hunks match the operator's
    And each job concluded success in some attempt no later than the third with every TestLane test passing, or has a P-76 proving attempt
    And the stage's diff lists none of the five fixture paths
    And every commit after the proof commit is one of P-62 (A2)'s four cases or, for PR #746, one of the four review fixes, with exactly one revert of the fixture paths
    And the PR's Browser lane (P-47) block lists the run, each attempt with each job's conclusion and failed tests, each later commit with its case, each accepted main failure with its control job, and for PR #746 the PR head's pull_request run with its failed tests
    And the block's Re-proof on 228ddd58 (P-80) names a re-proof commit R on the e2e branch's first-parent history, whose diff equals the proof commit's, and its workflow_dispatch run on the e2e branch
    And R~1 holds 3c1706b6 and its paths since are under src/harness/test/e2e/ or docs/ or came from main
    And the re-proof run's attempts, jobs and lane.json artifacts are read through gh
    And every attempt of the re-proof run lists exactly its ubuntu-latest and windows-latest jobs, each read from its own platform's artifact
    And the re-proof run's head SHA is R or a clean Forge merge of main on top of it
    And each re-proof job concluded success in some attempt no later than the third with every TestLane test passing, or has a P-76 proving attempt
    And every commit after R is its one revert, a clean Forge merge or a suite-only commit, and the e2e branch's diff lists none of the five fixture paths
    And the re-proof block names R, its revert, the run with its head SHA, each job's proving attempt with its conclusion and LibreOffice --version line, every attempt with its failed tests, and each accepted main failure with its control job

  Scenario: The review list names every sensitive file
    Given this stage's PR description read through gh pr view
    When the stage's .github diff and the PR's For the review crew block are read
    Then the .github diff adds no secrets., no pull_request_target and no wider permissions beyond what 52cbb5cc has
    And the block names the five CI files, the M3 secret test, closeInterrupted, budgetGate and the browsermcp component.go, and for PR #746 the four review-fix commits

  Scenario: Every built-in profile composes with the browser MCP bundle on
    Given this stage's branch head, which holds 1ede2346, with origin/main fetched
    When TestBuiltinProfilesCompose and the browsermcp, sharing and catalog tests run
    Then each reports ok with no "injects host.sharing, which has no declared provider" line
    And the stage's diff under x/browsermcp touches only component.go and component_test.go and builtins_test.go is unchanged
    And component.go reads and injects sharing.ConfiguredKey and no longer sharing.Key
    And the P-67 commit touches only those two files and changes no assertion line

  Scenario: The loader tests survive a concurrent rename on Windows
    Given this stage's branch head on the Windows lane host with origin/main fetched
    When the loader tests run and twelve copies of the race-built loader test binary run at once
    Then the loader tests report ok
    And each of the twelve prints PASS and no "The process cannot access the file" line, or a round failing only with readFile's missing-file line is followed by one more round of twelve that does
    And the stage's diff under src/go touches only loader_test.go, adding the retry to readFile and changing no assertion line

  Scenario: Every scenario file names its scenario again
    Given this stage's branch head, which holds 8f6d14f6, with origin/main fetched
    When TestPreflightSubcommand, the variants and acceptance tests and the scenario-tag vet run
    Then each reports ok or exits 0 with no "no //dsh:scenario directive names the scenario this file authors" line
    And the stage's diff under testkit/scenarios is exactly the two R100 renames and nothing under tools/harness-gate/acceptance

  Scenario: Main's staticcheck findings are waived at the site and the catalogues equal the registries
    Given this stage's branch head with origin/main fetched
    When the catalogue, logupload and stubmcp tests run and the pinned staticcheck runs with both tag sets
    Then the tests report ok with TestCataloguesEqualCommittedFiles and TestRunWritesTheCataloguesIntoOut passing
    And both staticcheck runs exit 0
    And each P-75 commit has one parent and adds only lint:ignore lines with a reason: one SA1012 above contribute.go's PermitFor(nil, ...) call, one ST1005 above each of browser.go's three flagged fmt.Errorf lines, and each other one as the block lists it
    And the git log of lint:ignore additions on the stage head prints exactly the P-75 commits the block lists
    And the stage's diff leaves tools/harness-gate/linters.go unchanged

  Scenario: A diagnosis never waits for the lane lock
    Given this stage's branch head
    When TestDiagnosisNeverWaitsForTheLaneLock runs
    Then it passes
    And exactly three commits of the stage change tools/harness-gate/lanediag.go
    And the diagnosis commit changes only diagLockWait and the move of the argument list into diagLanerunArgs
    And the second commit changes only laneAttempts, check and the helpers they call
    And the third changes only interruptedAttempts and the directory read it calls, and in lanediag_test.go only TestLanediagChecksItsWorktrees's glob and the added TestLaneAttemptsCountARunWithATruncatedClassFile

  Scenario: An interrupted run moved whole passes the check and still counts
    Given this stage's branch head
    When the six interrupted-run tests of the harness gate run
    Then all six pass
