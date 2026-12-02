@story-harness:DSH-VET-BASE @phase-scenario-file-repair @stage-scenario-product-import-repair-in-r3-files @setup-inline
Feature: Scenario product import repair in R3 files
  Stage 3.4 of harness:DSH-VET-BASE clears the DH-D-UTIL-8 findings of the 60
  product-package imports left in the 12 R3 files (architecture.md sec. 6.5)
  after Stage 3.3 moved their test-kit imports onto the facade. Under operator
  pin 4 (amendment P-1a) the repair is one reasoned //lint:ignore scenarioimport
  directive per flagged import spec, on those 12 files only: no
  //lint:file-ignore, no build-tag change, no move or rename. The gate's
  exceptions line grows by exactly those directives in the scenarioimport
  bucket. The vet runs below are gates 1 and 2 of the harness gate only
  (--through vet), never the full gate or a lane.

  Scenario: zero scenarioimport findings in R3 files
    Given the stage branch as Forge prepared it, carrying the stage commit, and hg.exe built from the tree
    And the stage base's R3 files import exactly the 60 product packages of the committed census golden
    When the vettool runs with -tags=, -tags=replay,scenario,bench and -tags=e2e execute from src/harness
    Then no DH-D-UTIL-8 finding is reported in any of the 12 R3 files
    And no DH-D-UTIL-8 finding is reported in any other file
    And a direct vettool run over the R3 packages under -tags=replay,scenario,bench type-checks every R3 file and reports no DH-D-UTIL-8 finding

  Scenario: no file-ignore, retag or move; only reasoned scenarioimport directives on the 12 files
    Given git diff -M of the stage commit against its base commit
    When the added lines are searched for //lint:ignore, //lint:file-ignore and //go:build, and the diff is checked for renames or deletions of the 12 files
    Then no //lint:file-ignore or //go:build line is added and no file is renamed, deleted or added
    And the stage changes exactly the 12 R3 files and every added //lint:ignore is a reasoned scenarioimport directive in one of them
    And on the stage head each census import spec carries its own directive, directly above it, whose reason names that product package
    And no R3 file on the stage head imports internal/testkit or internal/testkit/* other than scenario and launcher

  Scenario: no assertion weakened
    Given the base commit and the stage head
    When the diff of the 12 files is compared
    Then no Test* function or assertion is removed and no t.Skip is added
    And the stage commit removes no line from the 12 files and adds only //lint:ignore scenarioimport lines
    And every R3 file's //go:build line on the stage head equals its line on the base

  Scenario: ledger grows only by the stage's scenarioimport directives
    Given exceptionsBefore with scenarioimport 41: the stage base's ledger equals the committed golden, and the main Forge merged in is probed without the stage's diff
    When the gate prints exceptions: on the stage head
    Then the line equals exceptionsBefore except that scenarioimport and the total each grow by exactly the 60 directives the stage adds

  Scenario: repaired packages pass under race
    Given the stage head and the touched R3 packages
    When the default-tag -race run and the scenario tag compile proof run over them
    Then both exit 0 with no import cycle and no data race
    And every touched package builds in the compile proof and passes or has no default-tag tests in the -race run
