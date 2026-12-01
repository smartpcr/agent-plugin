@story-harness:DSH-M4 @phase-m4-entry-and-gate-scaffolding @stage-entry-verification-and-evidence-scaffolding @setup-compose
Feature: M4 entry verification and evidence scaffolding
  The harness:DSH-M4 entry check refuses a scored acceptance run while M3 is open
  (D-1, M4-C-1), the closure check holds macOS rows to the D-2 label (INV-15) and
  refuses skip (TEC-5 rule 3), the committed acceptance index carries every M4 stage,
  and the held-open register names its opening and closing steps (M4-DOD-6).

  Scenario: Acceptance run refused before M3 closes
    Given an in-memory closure fixture in which DH-S-22 has step 22.12 open and DH-S-16 is built
    When the entry check evaluates a scored DH-S-32 run and a DH-S-23 build start
    Then DH-S-32 is refused with a message naming DH-S-22 and step 22.12
    And DH-S-23 is admitted
    And the same answers come from evidence records on disk

  Scenario: macOS row label enforced
    Given in-memory records for a stage with one macOS row "pass", one macOS row "not run (macos-return-stage)" and one Linux row "skip"
    When the closure check runs
    Then it reports the macOS "pass" as an INV-15 violation
    And it reports the Linux "skip" as a TEC-5 rule 3 violation
    And the "not run (macos-return-stage)" row alone does not hold the stage open

  Scenario: Index carries every M4 stage
    Given the committed "test/harness/acceptance-index.yaml"
    When the acceptance package loads it
    Then exactly 26 entries DH-S-23..DH-S-48 exist with status "open"
    And the DH-S-32, DH-S-39 and DH-S-48 lists hold 17, 44 and 40 scenario ids
    And "built-through" still reads "DH-S-11"

  Scenario: Held-open register is complete
    Given the obligations table
    When the register test enumerates it
    Then H-1..H-6, H-8..H-12 and H-22 each name exactly one closing step
    And H-15..H-18 and H-20 each name an opening step and the closing M5 step 50.8 or 52.13
