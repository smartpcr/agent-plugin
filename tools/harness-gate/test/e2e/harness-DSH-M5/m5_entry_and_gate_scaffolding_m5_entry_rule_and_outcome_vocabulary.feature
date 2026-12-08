@story-harness:DSH-M5 @phase-m5-entry-and-gate-scaffolding @stage-m5-entry-rule-and-outcome-vocabulary @setup-inline
Feature: M5 entry rule and outcome vocabulary
  Rule D-M5-1 admits harness:DSH-M5 build starts while M4 (DH-S-48) is open but refuses
  stage closures, counted guarded batches and DH-S-58 runs until DH-S-48 closes; a
  rehearsed guarded batch never counts; the M5 outcome vocabulary (D-M5-3 credential
  policy list, dropped with a preflight link, no skip, macOS return stage) is enforced;
  and the harness-gate CLI reads the committed M5 fixtures.

  Scenario: Closure refused while M4 is open
    Given in-memory stage records where DH-S-48 has "Closure status: open" and DH-S-49 has every step built
    When the checker evaluates a DH-S-49 build start, a DH-S-49 closure record and a DH-S-58 run
    Then the DH-S-49 build start is admitted
    And the DH-S-49 closure record is refused with a message naming DH-S-48 and D-M5-1
    And the DH-S-58 run is refused with a message naming DH-S-48 and D-M5-1
    And once DH-S-48 closes the DH-S-49 closure record is admitted

  Scenario: Rehearsal never counts
    Given in-memory guarded records for batch 52.14 marked "rehearsal" with every row "passed"
    When the batch-complete rule runs
    Then the batch is reported "rehearsed, not counted"
    And DH-S-52 stays unclosable
    And the same rows marked "counted" complete the batch once DH-S-48 is closed

  Scenario: Outcome vocabulary enforced
    Given in-memory DH-S-58 rows:
      | Scenario               | Variant     | Result                                      |
      | DH-E-STORE-4           | Windows     | open (credential policy)                    |
      | DH-E-XCUA-1            | Windows     | open (credential policy)                    |
      | DH-E-OAR-1             | Linux (WSL) | dropped (environment unavailable: oar-node) |
      | DH-E-HOST-3            | Windows     | skip                                        |
      | DH-E-ELECTRONUPDATER-2 | macOS       | passed                                      |
    When the closure check runs
    Then only the DH-E-STORE-4 row is accepted
    And each other row is reported with its rule:
      | Scenario               | Rule     | Reason                  |
      | DH-E-XCUA-1            | D-M5-3   | not on the D-M5-3 list  |
      | DH-E-OAR-1             | D-M5-5   | preflight record linked |
      | DH-E-HOST-3            | M2-DEC-3 | skipped is not passed   |
      | DH-E-ELECTRONUPDATER-2 | D-M5-2   | macOS or Safari row     |

  Scenario: Entry CLI reads committed records
    Given the committed fixtures under "tools/harness-gate/closure/testdata/m5/"
    When "harness-gate entry --story harness:DSH-M5 --stage DH-S-58" runs against the open and the closed DH-S-48 fixture
    Then it exits 1 naming DH-S-48 for the open fixture
    And it exits 0 for the closed fixture
    And the committed fixtures are unchanged

  Scenario: Existing subcommands accept the M5 story
    Given the closed DH-S-48 fixture and the eleven M5 skeleton records under "tools/harness-gate/closure/testdata/m5/"
    When "harness-gate records --story harness:DSH-M5" and "harness-gate ready --story harness:DSH-M5 --stage DH-S-49 --built" run
    Then records exits 0 reporting 11 stage records
    And ready exits 1 naming the unbuilt steps 49.1 to 49.15 of DH-S-49
    And neither output says "unknown story"
