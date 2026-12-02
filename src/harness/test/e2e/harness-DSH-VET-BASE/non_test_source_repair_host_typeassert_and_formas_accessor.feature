@story-harness:DSH-VET-BASE @phase-non-test-source-repair @stage-host-typeassert-and-formas-accessor @setup-inline
Feature: Host typeassert and FormAs accessor
  Stage 1.1 of harness:DSH-VET-BASE clears every DH-ADR-TOOLCHAIN-8 typeassert
  finding in the non-test files under src/harness/internal/host/ without
  touching the harness gate: route handlers read their decoded form through
  web.FormAs, dirbrowse keeps its window in a typed heap, and stream builds its
  hub through newHub. The vet runs below are gates 1 and 2 of the harness gate
  only (--through vet), never the full gate or a lane.

  Scenario: S1 slice vet-clean
    Given the stage branch rebased on current main and hg.exe built from the tree
    When the 18 vet runs execute from src/go, src/sdk and src/harness
    Then all 9 standard runs exit 0
    And no vettool run reports a DH-ADR-TOOLCHAIN-8 finding in a non-test file under src/harness/internal/host/

  Scenario: gofmt clean
    Given the two final-newline edits
    When gofmt -l src/go src/sdk src/harness runs
    Then it prints nothing
    And the gate passes gate 1 and prints its own exceptions: line

  Scenario: FormAs match
    Given a web.Request whose decoded form is a *createForm
    When web.FormAs[*createForm](rq) is called
    Then it returns that same pointer and a nil *Problem

  Scenario: FormAs mismatch
    Given a web.Request whose decoded form is a different type
    When web.FormAs[*createForm](rq) is called
    Then it returns the zero value and a *Problem with status 500, code CodeInternal and the request's id
    And nothing panics

  Scenario: dirbrowse typed heap keeps the same window
    Given more than keep candidates in shuffled order
    When they pass through push and fixTop exactly as the scan loop does
    Then the kept set equals the sorted first-keep slice

  Scenario: newHub keeps New's defaults
    Given newHub(Options{})
    When its options are read through the export_test.go alias
    Then Now, Log and Access are all non-nil

  Scenario: touched host packages pass under race
    Given the converted routes, conversation, stream and dirbrowse code
    When go test -race -count=1 runs over ./internal/host/... ./internal/delegate/steer/... ./internal/util/egress/...
    Then every package passes with no data race

  Scenario: exception ledger unchanged
    Given exceptionsBefore equal to the 101 baseline
    When the gate prints its exceptions: line on the stage head
    Then the line equals the baseline byte for byte with no typeassert growth
    And it equals the C2 probe's line

  Scenario: gate untouched
    Given the stage base commit
    When git diff --quiet <base> -- tools/harness-gate runs
    Then it exits 0
