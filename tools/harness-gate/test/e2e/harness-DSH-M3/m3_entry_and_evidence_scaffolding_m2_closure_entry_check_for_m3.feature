@story-harness:DSH-M3 @phase-m3-entry-and-evidence-scaffolding @stage-m2-closure-entry-check-for-m3 @setup-inline
Feature: M2 closure entry check for M3
  harness:DSH-M3 may be entered only once harness:DSH-M2 has closed (M3-DEC-1): the M2
  entry itself holds (M1 closed), all seven M2 stage records read closed, the M2
  closure record lists every M2 deliverable, the M2 milestone predicate holds and the
  closure record declares "M2 reached: yes", and built-through is at least DH-S-18.
  Closed status lines alone are not enough. DH-S-22 additionally needs DH-S-21 built
  with its step 21.13 rows passed, and no M3 record may precede the entry.

  # In-process: the record texts are string fixtures (the committed m2_closed texts read
  # into memory and edited there), parsed with closure.ParseDocument and
  # acceptance.ParseIndex, and judged by Entries["harness:DSH-M3"].Check.
  Scenario: Entry refused while an M2 record is open
    Given in-memory M2 entry texts in which every condition holds
    And the in-memory M2 record "DH-S-17" reads "Closure status: open"
    When the M3 entry predicate runs
    Then it fails with exactly 2 unmet conditions
    And every unmet condition names "DH-S-17"
    And an unmet condition names "DH-S-17: docs/stories/harness-DSH-M2/evidence/DH-S-17.md reads \"Closure status: open\""

  Scenario: Entry holds only when every condition is met
    Given in-memory M2 entry texts in which every condition holds
    When the M3 entry predicate runs
    Then it returns no unmet condition
    And the in-process result equals the gate's reading of the committed tree "testdata/entry/m3/m2_closed"

  Scenario Outline: One unmet condition is named alone
    Given in-memory M2 entry texts in which every condition holds
    And the in-memory text is changed: <change>
    When the M3 entry predicate runs
    Then it fails with exactly 1 unmet condition
    And an unmet condition names "<names>"

    Examples:
      | change                                                  | names                                                                             |
      | M1 record DH-S-4 reads "Closure status: open"           | harness:DSH-M2 entry: DH-S-4: docs/stories/harness-DSH-M1/evidence/DH-S-4.md       |
      | M2 closure declares "M2 reached: no."                   | reads \"M2 reached: no\"; want \"M2 reached: yes\"                                |
      | DH-S-16 guarded row DH-E-STORE-1 [Linux (WSL)] not run  | M2 refused: guarded scenarios of DH-S-16: DH-E-STORE-1 [Linux (WSL)]              |
      | built-through reads DH-S-17                             | built-through in test/harness/acceptance-index.yaml reads DH-S-17; want DH-S-18   |
      | M2 closure drops the DH-D-VIEW-4 row                    | deliverable DH-D-VIEW-4 has no row                                                |

  Scenario: Closed status lines do not satisfy entry
    Given the committed fixture tree "testdata/entry/m3/m2_status_only"
    When "harness-gate entry --story harness:DSH-M3 --root <tree>" runs
    Then it exits 1
    And its stdout equals the committed "testdata/entry/m3/m2_status_only.golden"
    And its blockers are exactly 3
    And a blocker names "harness:DSH-M2 entry: DH-S-4: docs/stories/harness-DSH-M1/evidence/DH-S-4.md reads \"Closure status: open\""
    And a blocker names "M2 refused: guarded scenarios of DH-S-16: DH-E-STORE-1 [Linux (WSL)]"
    And a blocker names "reads \"M2 reached: no\""
    And no blocker is an M2 status-line condition
    And the committed fixture tree is unchanged

  Scenario: S22 entry needs DH-S-21 built with 21.13 passed
    Given the committed fixture tree "testdata/entry/m3/m2_closed_s21_open"
    When "harness-gate entry --story harness:DSH-M3 --stage DH-S-22 --root <tree>" runs
    Then it exits non-zero
    And its stdout equals the committed "testdata/entry/m3/m2_closed_s21_open.golden"
    And a blocker names "DH-E-HUMAN-2"
    And a blocker names "DH-E-BOOT-2"
    And the committed fixture tree is unchanged
    Given the committed fixture tree "testdata/entry/m3/m2_closed"
    When "harness-gate entry --story harness:DSH-M3 --root <tree>" runs
    Then it exits 0
    And its stdout reports "harness:DSH-M2 is closed"
    And the committed fixture tree is unchanged

  Scenario: Records refused while entry is unmet
    Given a copy of the committed fixture tree "testdata/entry/m3/m2_open" plus the M3 record "testdata/closure/m3/ready_open/docs/stories/harness-DSH-M3/evidence/DH-S-19.md"
    When "harness-gate ready --story harness:DSH-M3 --stage DH-S-19 --built --root <tree>" runs
    Then it exits non-zero
    And a blocker names "records may not precede entry (M3-DEC-1): docs/stories/harness-DSH-M3/evidence/DH-S-19.md"
    And a blocker names "entry: DH-S-17: docs/stories/harness-DSH-M2/evidence/DH-S-17.md reads \"Closure status: open\""
    And its stdout equals the "$ harness-gate ready --story harness:DSH-M3 --stage DH-S-19 --built" section of "testdata/entry/m3/m2_open.golden"
    When "harness-gate ready --stage DH-S-16 --built" runs on each M2 closure tree "open_not_ready, open_ready, closed_ready, closed_not_ready"
    Then each run equals its "ready --built" section of "testdata/closure/expected.golden"

  Scenario: Live entry result agrees with live records
    Given the repository's live M1 and M2 evidence records, closure records and acceptance index
    When "harness-gate entry --story harness:DSH-M3" runs against the repository root
    Then it exits 0 if and only if every entry condition read independently from the live files holds
    And its blockers name exactly the unmet live conditions
    And its blockers equal the in-process Check over the live inputs

  Scenario Outline: The live oracle discriminates over the committed entry trees
    Given the committed fixture tree "testdata/entry/m3/<tree>"
    When "harness-gate entry --story harness:DSH-M3 --root <tree>" runs
    Then it exits <code>
    And it exits 0 if and only if every entry condition read independently from the tree holds
    And its blockers name exactly the unmet conditions of the tree

    Examples:
      | tree               | code |
      | m2_open            | 1    |
      | m2_status_only     | 1    |
      | m2_closed          | 0    |
      | m2_closed_s21_open | 0    |
