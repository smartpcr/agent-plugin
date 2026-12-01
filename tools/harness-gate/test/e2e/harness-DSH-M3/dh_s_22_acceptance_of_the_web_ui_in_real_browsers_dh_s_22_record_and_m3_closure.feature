@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-dh-s-22-record-and-m3-closure @setup-inline
Feature: DH-S-22 record and M3 closure
  Stage 5.12 commits the DH-S-22 record and the M3 closure record. While step 22.12
  is open (its Firefox legs a manual walk, never passed, M3-C-7; its Safari legs not
  run) the record's status line stays "Closure status: open", close refuses
  not-yet-closed, closure.md declares "M3 reached: no" (valid shape, so records exits
  0) and milestone refuses naming 22.12 and DH-E-UICONV-1 (M3-DEC-4): milestone
  attainment is never claimed. The acceptance index's built-through is raised only
  when a stage closes, so it is never ahead of the records.

  # Both scenarios run the built gate binary on every host; no service, no browser,
  # no model key, never skipped. The committed s22_open fixture (laid over the closed
  # M2 tree, so the M3 entry holds) is the record with 22.12 open and its golden
  # transcript is the oracle. The live repository is checked state-relative: while
  # the live DH-S-22 record is absent the M3 entry must still refuse and milestone
  # must refuse; once present, the same verdicts as the fixture must hold.

  # proof: golden (committed s22_open record and index, s22_open.golden); state-relative over the live record
  Scenario: Closure line follows the record
    Given the DH-S-22 fixture tree "testdata/closure/m3/s22_open" entered over the closed M2 tree
    And its DH-S-22 record reads "Closure status: open" with steps 22.1..22.11 carrying commits and step 22.12 without one
    And its closure record declares "M3 reached: no"
    When "harness-gate ready --story harness:DSH-M3 --stage DH-S-22" runs on the tree
    Then ready exits 1 naming exactly the open 22.12 rows of the record, DH-E-UICONV-1 among them
    And the DH-S-22 status line still reads "Closure status: open"
    When "harness-gate close --story harness:DSH-M3 --stage DH-S-22" runs on the tree
    Then close exits 1 refusing "not-yet-closed"
    When "harness-gate records --story harness:DSH-M3" runs on the tree
    Then records exits 0
    When "harness-gate milestone --story harness:DSH-M3" runs on the tree
    Then milestone exits 1 printing "M3: REFUSED" with step 22.12 and DH-E-UICONV-1 among its blockers and no other open step
    And the transcript of the four runs equals "testdata/closure/m3/s22_open.golden"
    And over the live repository the closure commands follow the committed record and milestone attainment is not claimed
    And the committed S22 fixture trees are unchanged

  # proof: golden (committed index and records)
  Scenario: Index not ahead of evidence
    Given the committed acceptance index "test/harness/acceptance-index.yaml" of the repository
    When the index check compares built-through with the M3 stage records
    Then no step past the last passed one is marked built
    And over the fixture tree "s22_open" the index check holds
    And over the fixture tree "s22_open" with built-through raised to "DH-S-19" the index check names "DH-S-19"
    And over the fixture tree "s22_open" with built-through raised to "DH-S-22" the index check names "DH-S-19, DH-S-20, DH-S-21, DH-S-22"
    And the committed S22 fixture trees are unchanged
