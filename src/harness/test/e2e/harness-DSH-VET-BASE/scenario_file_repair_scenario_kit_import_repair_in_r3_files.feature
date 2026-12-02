@story-harness:DSH-VET-BASE @phase-scenario-file-repair @stage-scenario-kit-import-repair-in-r3-files @setup-inline
Feature: Scenario kit import repair in R3 files
  Stage 3.3 of harness:DSH-VET-BASE (slice S8a) adds scenario.Tree and
  scenario.Home to internal/testkit/scenario and moves the 12 test-kit imports
  of the R3 files (internal/testkit, testkit/browser, testkit/dshbin,
  testkit/temphome) onto the facade. Product-package imports stay for Stage 3.4.
  It adds no //lint:ignore, no //lint:file-ignore and no build-tag change. The
  vet runs below are gates 1 and 2 of the harness gate only (--through vet),
  never the full gate or a lane.

  Scenario: zero kit-import findings in R3 files
    Given the stage branch as Forge prepared it, carrying the stage commit, and hg.exe built from the tree
    And the stage base's R3 files import exactly the 12 test-kit packages of the committed census golden
    When the vettool runs with -tags=, -tags=replay,scenario,bench and -tags=e2e execute
    Then no DH-D-UTIL-8 finding in the 12 R3 files names internal/testkit or any internal/testkit/* path
    And a direct vettool run over the R3 packages under -tags=replay,scenario,bench type-checks every R3 file and reports no kit-import finding
    And no R3 file on the stage head imports internal/testkit or internal/testkit/* other than scenario and launcher

  Scenario: scenario.Tree disposes the tree at test end
    Given a sub-test that calls scenario.Tree(t) and registers root.Effect("probe", ...) whose Disposer closes a disposed channel
    When the sub-test returns
    Then the probe was not disposed while the sub-test ran
    And a non-blocking receive on disposed succeeds in the outer test

  Scenario: scenario.Home yields an initialized, checked-cleanup home
    Given a sub-test that calls scenario.Home(t) and keeps the returned root
    When it inspects the root and then ends
    Then inside the sub-test the root was a populated directory under the sub-test's TempDir
    And after the sub-test os.Stat(root) reports fs.ErrNotExist
    And with a testing.TB wrapper whose TempDir returns a fixed parent, the root lies under that parent and is removed at test end
    And home_test.go proves every home.Layout directory exists and home.Ensure passes under -race

  Scenario: no suppression added
    Given git diff -U0 of the stage commit against its base commit
    When the added lines are searched for //lint:ignore, //lint:file-ignore and //go:build
    Then none is found
    And the diff touches the 7 R3 files of the slice and the new tree.go and home.go facade files
    And every R3 file's //go:build line on the stage head equals its line on the base

  Scenario: ledger unchanged
    Given exceptionsBefore with scenarioimport 41: the stage base's ledger equals the committed golden, and the main Forge merged in is probed without the stage's diff
    When the gate prints exceptions: on the stage head
    Then the exceptions line is identical to exceptionsBefore

  Scenario: R3 packages build and pass under race
    Given the stage head and the seven touched packages
    When the default-tag -race run and the scenario tag compile proof run over them
    Then both exit 0 with no import cycle and no data race
    And TestTree, TestHome and TestHomeUsesTheCallersTempDir pass in the -race run of internal/testkit/scenario
    And lane_test.go keeps its //go:build scenario line and builds in the compile proof
