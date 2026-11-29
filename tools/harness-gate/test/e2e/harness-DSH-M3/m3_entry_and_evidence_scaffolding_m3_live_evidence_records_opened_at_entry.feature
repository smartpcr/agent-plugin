@story-harness:DSH-M3 @phase-m3-entry-and-evidence-scaffolding @stage-m3-live-evidence-records-opened-at-entry @setup-inline
Feature: M3 live evidence records opened at entry
  Stage 1.4 opens docs/stories/harness-DSH-M3/evidence/ (DH-S-19..DH-S-22 and closure.md)
  only after `harness-gate entry --story harness:DSH-M3` exits 0 (M3-DEC-1). Each record
  starts "Closure status: open" with exactly the rows m3Obligations owes, and closure.md
  declares "M3 reached: no". No record may precede the entry.

  # The live scenarios are state-relative. When the repository commits M3 records, the
  # live tree is the input. While it commits none (the entry is unmet, so Stage 1.4 may
  # create none), the step first proves that blocked state against the live gate, then
  # takes the committed tree testdata/closure/m3/opened_at_entry -- the records Stage 1.4
  # opens -- laid over testdata/entry/m3/m2_closed so the entry holds. Either way every
  # When/Then runs and asserts; nothing is skipped.

  Scenario: Live records match the obligations
    Given the committed M3 evidence records
    When "harness-gate records --story harness:DSH-M3" runs on them
    Then it exits 0
    And its stdout reports "4 stage records and docs/stories/harness-DSH-M3/evidence/closure.md hold their shape"
    And no stage record misses a row m3Obligations owes
    And no stage record has a shape problem
    And every stage record reads "Closure status: open"

  Scenario: Declaration shape valid while M3 is unattained
    Given the committed M3 evidence records
    And the M3 closure record reads "M3 reached: no"
    When "harness-gate records --story harness:DSH-M3" runs on them
    Then it exits 0
    And the closure record has no declaration problem
    And its stdout equals the committed "testdata/closure/m3/unattained_records.golden"
    When "harness-gate milestone --story harness:DSH-M3" runs on them
    Then it exits 1
    And its first line is "harness-gate milestone: harness:DSH-M3 M3: REFUSED, 4 blockers:"
    And its blockers are exactly 4
    And a blocker names "M3 refused: DH-S-22 is not closed"
    And a blocker names "M3 refused: guarded scenarios of DH-S-19: DH-E-STORAGE-1 [Linux (WSL)]"
    And a blocker names "M3 refused: guarded scenarios of DH-S-21: DH-E-HUMAN-2 [Linux (WSL)]"
    And a blocker names "M3 refused: guarded scenarios of DH-S-21: DH-E-BOOT-2 [Linux (WSL)]"
    And its stdout equals the committed "testdata/closure/m3/unattained_milestone.golden"

  Scenario: Premature yes declaration refused
    Given the committed fixture tree "testdata/closure/m3/premature_yes" laid over "testdata/entry/m3/m2_closed"
    And the M3 closure record reads "M3 reached: yes"
    And the M3 record "DH-S-22" reads "Closure status: open"
    When "harness-gate records --story harness:DSH-M3 --root <tree>" runs
    Then it exits 1
    And its blockers are exactly 1
    And a blocker names "docs/stories/harness-DSH-M3/evidence/closure.md:3: declares M3 reached"
    And line 3 of the M3 closure record reads "M3 reached: yes."
    When "harness-gate milestone --story harness:DSH-M3 --root <tree>" runs
    Then it exits 1
    And its first line is "harness-gate milestone: harness:DSH-M3 M3: REFUSED, 1 blocker:"
    And the transcript equals the committed "testdata/closure/m3/premature_yes/expected.golden"
    And the committed fixture tree is unchanged

  Scenario: No live record before entry
    Given a copy of the committed fixture tree "testdata/entry/m3/m2_open" plus the M3 record "testdata/closure/m3/opened_at_entry/docs/stories/harness-DSH-M3/evidence/DH-S-19.md"
    When "harness-gate records --story harness:DSH-M3 --root <tree>" runs
    Then it exits 1
    And a blocker names "records may not precede entry (M3-DEC-1): docs/stories/harness-DSH-M3/evidence/DH-S-19.md exists"
    And a blocker names "entry: DH-S-17: docs/stories/harness-DSH-M2/evidence/DH-S-17.md reads \"Closure status: open\""
    And its stdout equals the "$ harness-gate records --story harness:DSH-M3" section of "testdata/entry/m3/m2_open.golden"
    And the committed fixture tree is unchanged
