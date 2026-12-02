@story-harness:DSH-VET-BASE @phase-test-wait-and-release-repair @stage-back-end-test-sleeps-and-releases @setup-inline
Feature: Back-end test sleeps and releases
  Stage 2.1 of harness:DSH-VET-BASE clears every QG-4 (nosleep) and QG-5
  (cleanup) finding in the _test.go files of src/go and of
  src/harness/internal/{boot,delegate,tools,session,storage,world,util}
  without touching the harness gate: sleeps become virtual time
  (testing/synctest through internal/testkit/clock), explicit signals or
  bounded polls, and every goroutine a test starts is released by a waiting
  t.Cleanup. The vet runs below are gates 1 and 2 of the harness gate only
  (--through vet), never the full gate or a lane.

  Scenario: S3 slice vet-clean
    Given the stage branch rebased on current main and hg.exe built from the tree
    When the 18 vet runs execute from src/go, src/sdk and src/harness
    Then all 9 standard runs exit 0
    And no vettool run reports a QG-4 or QG-5 finding in a _test.go file under src/go/ or src/harness/internal/{boot,delegate,tools,session,storage,world,util}/
    And no vettool run reports any finding in a file the stage changed, so the stage adds none outside the S3 slice

  Scenario: jobs/local tests on virtual time
    Given the converted internal/delegate/jobs/local tests running in clock.Run bubbles
    When go test -race -count=3 ./internal/delegate/jobs/local/ runs
    Then every test passes on each of the 3 repetitions
    And the jobs/local tests keep every assertion of the base commit

  Scenario: pure jobs/local goroutines are observably released
    Given the 4 converted goroutine sites in internal/delegate/jobs/local, each released by a waiting t.Cleanup
    When go test -race -count=1 -v ./internal/delegate/jobs/local/ runs
    Then the tests holding those sites pass
    And no test reports goroutine not released

  Scenario: I/O-backed goroutines are observably released
    Given the 5 converted goroutine sites in endpoint, attachments and search, each cancelled and awaited by t.Cleanup
    When go test -race -count=1 -v ./internal/tools/endpoint/ ./internal/storage/attachments/ ./internal/util/search/ runs
    Then the tests holding those sites pass
    And no test reports goroutine not released

  Scenario: storage and boot waits keep their meaning
    Given boot/builtin/storage_test.go and the two boot release tests converted to bounded polls
    When go test -race -count=1 -v ./internal/boot/... runs
    Then every test of the converted files passes rather than skips, with no data race, and any other failure is in a file the stage did not touch
    And every assertion message of those files on the base commit is still on HEAD

  Scenario: no assertion or window weakened
    Given the stage base commit and the stage head
    When the diff of the S3 files is compared
    Then no Test function and no assertion call is removed
    And no t.Skip or build tag is added
    And every wait bound in the golden wait-bounds table, one row per time.Sleep of the base commit, is at least its replaced sleep plus the test's existing deadline, and every negative window is unchanged

  Scenario: every touched package passes -race
    Given the packages of every file the stage changed
    When go test -race -count=1 runs ./loader/ from src/go and every other touched package from src/harness
    Then every run exits 0 with no data race

  Scenario: ledger unchanged
    Given exceptionsBefore from the golden, printed by the gate's exception counter on the stage base commit
    When the gate prints its exceptions: line on the stage head
    Then the stage commit's line is identical to exceptionsBefore, and on the gate's stage head the files the stage changed print the line they print on the base
    And the stage's diff adds no //lint:ignore directive
