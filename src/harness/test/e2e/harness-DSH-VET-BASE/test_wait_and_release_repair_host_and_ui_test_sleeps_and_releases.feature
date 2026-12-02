@story-harness:DSH-VET-BASE @phase-test-wait-and-release-repair @stage-host-and-ui-test-sleeps-and-releases @setup-inline
Feature: Host and UI test sleeps and releases
  Stage 2.2 of harness:DSH-VET-BASE clears every QG-4 (nosleep) and QG-5
  (cleanup) finding in the non-scenario test files under
  src/harness/internal/host/, internal/ui/ and internal/testkit/browser/ (slice
  S4) without touching the harness gate: sleeps become tickers under the same
  deadline, explicit signals or full-length negative windows, and the
  goroutines and listener the tests start are released by a t.Cleanup. The vet
  runs below are gates 1 and 2 of the harness gate only (--through vet), never
  the full gate or a lane.

  Scenario: S4 slice vet-clean
    Given the stage branch carrying the S4 commit and hg.exe built from the tree
    When the 18 vet runs execute through gate 2
    Then all 9 standard runs exit 0
    And no vettool run reports a QG-4 or QG-5 finding in a non-scenario _test.go under internal/host/, internal/ui/ or internal/testkit/browser/
    And the S4 commit left the shell island and stream scenario files untouched

  Scenario: browser test listener is released
    Given the converted browser_test.go listener
    When TestAttachFailsWithoutARunningBrowser runs under -race -count=1 and the same listener pattern runs in-process
    Then its t.Cleanup closes the listener
    And the serving goroutine's Accept returns an error satisfying errors.Is(err, net.ErrClosed) within the deadline
    And a later net.Dial to its address fails
    And browser.Attach to that address fails without a browser

  Scenario: transcript and stream goroutines released
    Given the goroutines at live_test.go:472, nodes_test.go:287 and routes_test.go:210 each awaited by a t.Cleanup
    When their tests run under -race -count=1
    Then each of those tests passes
    And no test reports goroutine not released

  Scenario: touched host and UI packages pass under race
    Given the stage head with a C compiler for -race
    When the stage's go test -race -count=1 package list runs
    Then every package passes with no data race, any failing test passing alone on the head or also failing with the stage's diff reverted

  Scenario: no assertion or window weakened
    Given the base commit and the stage head
    When the diff of the S4 files is compared
    Then no Test function or assertion is removed
    And no t.Skip or build tag is added
    And every replaced sleep matches the committed bounds golden
    And every new bound is at least the replaced sleep plus the existing deadline

  Scenario: ledger unchanged
    Given exceptionsBefore read from the committed baseline golden
    When the gate prints exceptions: on the stage head
    Then the gate's line equals exceptionsBefore or, if main moved it, the C2 probe reproduces the gate's line on the head
    And the line on the stage commit is identical to exceptionsBefore
