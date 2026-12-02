@story-harness:DSH-VET-BASE @phase-scenario-file-repair @stage-scenario-sleeps-and-releases-in-r3-files @setup-inline
Feature: Scenario sleeps and releases in R3 files
  Stage 3.2 of harness:DSH-VET-BASE (slice S7) replaces the time.Sleep calls and
  the unreleased listener in the 7 R3 scenario files that carried QG-4/QG-5
  findings with scenario.Poll, explicit signals and a t.Cleanup release, adding
  no import but internal/testkit/scenario and no //lint:ignore. The vet runs
  below are gates 1 and 2 of the harness gate only (--through vet), never the
  full gate or a lane.

  Scenario: R3 files free of sleeps and unreleased starts
    Given the stage branch as Forge prepared it, carrying the stage commit, and hg.exe built from the tree
    When the vettool runs with -tags=replay,scenario,bench and -tags= execute
    Then no QG-4 or QG-5 finding is reported in any of the 12 R3 files
    And a direct vettool run over the R3 packages under -tags=replay,scenario,bench type-checks every R3 file and reports no QG-4 or QG-5 finding in them

  Scenario: no new scenario import
    Given the per-file scenarioimport counts recorded by the vettool on the stage base
    When the census is repeated on the stage head
    Then each R3 file's scenarioimport count is less than or equal to its start count
    And no non-R3 file has a scenarioimport finding in any vettool run
    And the only harness-internal import the stage commit adds to an R3 file is internal/testkit/scenario

  Scenario: R3 packages build and pass under race
    Given the stage head and the six packages the stage commit touched
    When the default-tag -race run and the -tags=replay,scenario,bench -run '^$' compile proof run over the six packages
    Then both exit 0 and report ok for every package

  Scenario: no assertion or window weakened
    Given the base commit, and the 7 files at the stage commit and at branch HEAD
    When the diff of the 7 files is compared against the committed bounds golden
    Then no Test function or failure assertion is removed
    And no t.Skip is added and no //go:build line changes
    And every replaced sleep is gone and every new bound is at least the replaced sleep plus the existing deadline

  Scenario: ledger unchanged
    Given exceptionsBefore: the stage base's ledger equals the committed golden, and the main Forge merged in is probed without the stage's diff
    When the gate prints exceptions: on the stage head
    Then the exceptions line is identical to exceptionsBefore
