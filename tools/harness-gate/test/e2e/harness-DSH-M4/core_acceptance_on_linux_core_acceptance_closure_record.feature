@story-harness:DSH-M4 @phase-core-acceptance-on-linux @stage-core-acceptance-closure-record @setup-inline
Feature: DH-S-32 ClosureRecord closes only on 17 real passes
  The DH-S-32 ClosureRecord (Stage 5.4, M4-DOD-3) is closed only when every one of its
  17 required rows reads pass from a real run; a replay run never counts (M4-C-20).

  Scenario: Closure needs all 17 passes
    Given the committed golden DH-S-32 record with 17 "pass" rows
    When tools/harness-gate/closure checks the DH-S-32 record
    Then DH-S-32 is "closed"
    And the stage states of a scratch repository holding the record read DH-S-32 closed
    When the row "DH-E-UICONV-5" is changed to "fail (preflight: chromium)" in a copy in a temp dir
    And tools/harness-gate/closure checks the DH-S-32 record
    Then DH-S-32 is "open"
    And the one blocker names "DH-E-UICONV-5", "chromium" and "M4-DOD-3"
    And the stage states of a scratch repository holding the record read DH-S-32 not closed

  Scenario: The committed DH-S-32 record reads closed exactly when its ClosureRecord holds
    Given the committed DH-S-32 evidence record of the repository
    When tools/harness-gate/closure checks the DH-S-32 record
    Then its ClosureRecord table holds 18 rows
    And the record reads closed exactly when it has no blocker

  Scenario Outline: Replay result never counts
    Given the committed golden DH-S-32 record with 17 "pass" rows
    And the row "<row>" records run id "<run>" with credential "<credential>"
    When tools/harness-gate/closure checks the DH-S-32 record
    Then DH-S-32 is "open"
    And the one blocker names "<row>", "replay pass rejected" and "M4-C-20"
    And the stage states of a scratch repository holding the record read DH-S-32 not closed

    Examples:
      | row         | run                 | credential     |
      | DH-E-PTC-1  | llm/replay-0123abcd | claude-session |
      | DH-E-LLM-2  | s32-replay-1        | owner-runtime-key |
      | DH-E-VIEW-3 | s32-wsl-0123abcd    | none           |

  Scenario: The keyless replay-evidence row is not a replay pass
    Given the committed golden DH-S-32 record with 17 "pass" rows
    And the row "DH-E-UICONV-5" records run id "llm/replay-0123abcd" with credential "none"
    When tools/harness-gate/closure checks the DH-S-32 record
    Then DH-S-32 is "closed"
    And the acceptance index gives "DH-E-UICONV-5" credential "none" and evidence "replay"
