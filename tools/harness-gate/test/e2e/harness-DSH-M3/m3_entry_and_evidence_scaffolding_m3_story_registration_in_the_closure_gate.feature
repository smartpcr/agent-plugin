@story-harness:DSH-M3 @phase-m3-entry-and-evidence-scaffolding @stage-m3-story-registration-in-the-closure-gate @setup-inline
Feature: M3 story registration in the closure gate
  The closure gate knows the M3 story "harness:DSH-M3": its stages DH-S-19 to DH-S-22
  are judged against the evidence kind of each index entry, manual and per-browser rows
  block, the M2 story stays the default, and the ready, close and milestone subcommands
  read the M3 records under --story harness:DSH-M3.

  Scenario: Replay row never passes a real-model entry
    Given an in-memory index listing "DH-E-HUMAN-1" under "DH-S-22" with evidence "real-model"
    And an in-memory "DH-S-22" record whose only "DH-E-HUMAN-1" row reads evidence "replay" and result "passed"
    When the "harness:DSH-M3" story's Ready evaluates "DH-S-22" without built
    Then the blockers for "DH-E-HUMAN-1" are exactly one, reading "replay evidence cannot close a real-model row (M3-C-6)"
    When a second "DH-E-HUMAN-1" row reading evidence "real-model" and result "passed" is added
    And the "harness:DSH-M3" story's Ready evaluates "DH-S-22" without built
    Then there are no blockers for "DH-E-HUMAN-1"

  Scenario: Manual and per-browser rows block
    Given an in-memory index listing "DH-E-UICONV-1" under "DH-S-22" with evidence "replay"
    And an in-memory "DH-S-22" record with the rows:
      | scenario      | variant  | evidence | result |
      | DH-E-UIKIT-5  | firefox  | manual   | manual |
      | DH-E-UICONV-1 | chromium | replay   | passed |
    When the "harness:DSH-M3" story's Ready evaluates "DH-S-22" without built
    Then a blocker reports "DH-E-UIKIT-5 [firefox]" not passed, naming "M3-C-7"
    And a blocker reports "DH-E-UICONV-1 [firefox]" as an owed row with no row
    And a blocker reports "DH-E-UICONV-1 [safari]" as an owed row with no row
    And no blocker names "DH-E-UICONV-1 [chromium]"

  Scenario: M2 behaviour preserved
    Given the existing suites "closure/closure_test.go", "closure/milestone_test.go" and "stageclose_test.go"
    When they run after the change
    Then every test they declare passes
    And the M2 story is still the closure gate's default story
    When "harness-gate ready --stage DH-S-16 --built" runs with no --story on the committed tree "testdata/closure/open_ready"
    Then it exits 0 and reads the M2 record "docs/stories/harness-DSH-M2/evidence/DH-S-16.md"

  Scenario: Subcommands over the M3 fixtures
    Given the committed trees under "testdata/closure/m3/"
    When the M3 ready, close and milestone subcommands run on each tree
    Then the exit codes and stdout equal "testdata/closure/m3/expected.golden"
    And the committed fixture trees are unchanged
    And on "guarded_missing" "milestone --story harness:DSH-M3" exits 1 naming "DH-E-STORAGE-1 [Linux (WSL)]"
    And on "guarded_bad_leg" "ready --story harness:DSH-M3 --stage DH-S-19 --built" exits 1 naming "leg \"linux\" is neither required nor recorded"
    And on "real_model_replay" "ready --story harness:DSH-M3 --stage DH-S-22" exits 1 naming "replay evidence cannot close a real-model row (M3-C-6)"
    And on "ready_open" "milestone --story harness:DSH-M3" exits 0 naming "harness:DSH-M3 M3: reached"
