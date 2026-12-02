@story-harness:DSH-VET-BASE @phase-test-wait-and-release-repair @stage-end-to-end-test-sleeps-and-releases @setup-inline
Feature: End-to-end test sleeps and releases
  Stage 2.3 of harness:DSH-VET-BASE clears every QG-4 (nosleep) and QG-5
  (cleanup) finding in slice S5, the _test.go files under src/harness/test/e2e/
  except s510_capture_windows_test.go (Stage 1.2), without touching the harness
  gate: each time.Sleep becomes an explicit signal or a bounded poll, and the
  live-tail handler goroutine is released by a t.Cleanup that cancels and waits.
  The vet runs below are gates 1 and 2 of the harness gate only (--through vet),
  never the full gate or a lane; the e2e bodies are proved by compile and link.

  Scenario: S5 slice vet-clean under the e2e tag set
    Given the stage branch rebased on current main and hg.exe built from the tree
    When the 18 vet runs execute from src/go, src/sdk and src/harness
    Then all 9 standard runs exit 0
    And no vettool run reports a QG-4 or QG-5 finding under src/harness/test/e2e/ other than in files owned by Stage 1.2

  Scenario: e2e files still compile and link under race
    Given the converted S5 files on this tree and a C compiler for -race
    When go test -race -tags=e2e -run '^$' ./test/e2e/... runs in src/harness
    Then every e2e package builds and links and the run exits 0
    And the default-tag go test -race ./test/e2e/... passes or finds only e2e-tagged files

  Scenario: live-tail goroutine has a waiting cleanup
    Given the live-tail streaming test file of harness-DSH-M3
    When the vettool run with -tags=e2e analyses its package
    Then no QG-5 finding is reported for that file
    And the registered t.Cleanup both cancels the goroutine's context and waits on its done channel with a deadline

  Scenario: no assertion or window weakened
    Given the stage base commit and the stage commit
    When the diff of the S5 files is compared
    Then the changed files are exactly the committed S5 file list
    And no Test function or assertion is removed and no t.Skip is added
    And no //go:build line changes
    And every replaced sleep and existing deadline keeps a bound at least as long
    And every new bound is at least the replaced sleep plus the existing deadline

  Scenario: ledger unchanged
    Given exceptionsBefore recorded in the Stage Report and reproduced on the stage base tree
    When the gate prints its exceptions: line on the stage head
    Then the line is identical to exceptionsBefore
