@story-harness:DSH-M5 @phase-m5-entry-and-gate-scaffolding @stage-m5-evidence-records-and-acceptance-index @setup-inline
Feature: M5 evidence records and acceptance index
  implementation-plan Stage 1.2 commits the harness:DSH-M5 keys of the acceptance index
  (46 scenarios in DH-S-58, the guarded batches under DH-S-50, -52, -54 and -56), the
  eleven skeleton evidence records DH-S-49..DH-S-59, the M5 enabling table with its
  fixed credential, update-key and macOS rows, and the M5-W-5 authoring check of
  "harness-gate require". Every scenario reads committed files of this checkout only.

  Scenario: Index carries every M5 scenario once
    Given the committed "test/harness/acceptance-index.yaml"
    When "GOWORK=off go -C tools/harness-gate test ./acceptance/..." loads it
    Then DH-S-58 lists exactly 46 ids, by impl.md step:
      | step  | ids                                                                         |
      | 58.1  | DH-E-LLM-7 DH-E-LLM-8 DH-E-LLM-9                                            |
      | 58.2  | DH-E-HOST-3 DH-E-UISET-2 DH-E-HUMAN-5 DH-E-ELECTRONUPDATER-1                |
      | 58.3  | DH-E-HOST-5 DH-E-UISIDE-4 DH-E-UICHAT-6                                     |
      | 58.4  | DH-E-CONNECT-2 DH-E-CONNECT-4                                               |
      | 58.5  | DH-E-PTC-6 DH-E-UIWORK-2                                                    |
      | 58.6  | DH-E-PYSDK-4                                                                |
      | 58.7  | DH-E-SUBAGENT-4 DH-E-SUBAGENT-5 DH-E-ACPSDK-2 DH-E-CLAUDEAGENTSDK-1 DH-E-CODEX-1 |
      | 58.8  | DH-E-OAR-1 DH-E-XHOOKS-4                                                    |
      | 58.9  | DH-E-MEDIA-4 DH-E-XCUA-2 DH-E-XCUA-3                                        |
      | 58.10 | DH-E-MEDIA-5 DH-E-XCUA-1                                                    |
      | 58.11 | DH-E-XCUA-4                                                                 |
      | 58.12 | DH-E-XHOOKS-1 DH-E-XHOOKS-2                                                 |
      | 58.13 | DH-E-XHOOKS-3                                                               |
      | 58.14 | DH-E-XHOOKS-5                                                               |
      | 58.15 | DH-E-XINSPECT-1 DH-E-XINSPECT-2 DH-E-XINSPECT-3                             |
      | 58.16 | DH-E-XSHARE-1 DH-E-XSHARE-2                                                 |
      | 58.17 | DH-E-XMISC-1 DH-E-XMISC-2 DH-E-XMISC-3 DH-E-XMISC-4                         |
      | 58.18 | DH-E-HOST-10 DH-E-HOST-12                                                   |
      | 58.19 | DH-E-CONTEXT-6 DH-E-CONNECT-8 DH-E-MEDIA-6                                  |
    And the guarded keys list:
      | stage   | count | ids                                                                          |
      | DH-S-50 | 5     | DH-E-STORE-3 DH-E-STORE-4 DH-E-VIEW-4 DH-E-ELECTRONUPDATER-2 DH-E-WEBAPP-3   |
      | DH-S-52 | 4     | DH-E-BOOT-5 DH-E-EXT-3 DH-E-CONNECT-3 DH-E-UISET-5                           |
      | DH-S-54 | 5     | DH-E-XFORGE-1 DH-E-XFORGE-2 DH-E-XFORGE-4 DH-E-SUBAGENT-7 DH-E-XFORGE-3      |
      | DH-S-56 | 1     | DH-E-XINSPECT-4                                                              |
    And DH-S-49, DH-S-51, DH-S-53, DH-S-55, DH-S-57 and DH-S-59 are listed with no scenario
    And no id appears twice in the index
    And built-through still reads "DH-S-11"
    And the acceptance package's own index tests pass

  Scenario: Skeleton evidence records parse
    Given the eleven committed "docs/stories/harness-DSH-M5/evidence/DH-S-49.md".."DH-S-59.md" files
    When the closure package's record parser reads them
    Then each parses with "Closure status: open"
    And each has zero ticked steps
    And every scenario row of each reads "pending"
    And DH-S-58 holds a scenario row for each of the 46 indexed ids
    And the committed evidence records are unchanged

  Scenario: Enabling table prefills credential and key rows
    Given the committed "docs/stories/harness-DSH-M5/evidence/enabling-table.md"
    When the C238 enabling-table reader parses it
    Then on Windows and Linux these features read:
      | feature         | state                                       |
      | DH-D-LLM-7      | disabled (open (credential policy), D-M5-3) |
      | DH-D-LLM-8      | disabled (open (credential policy), D-M5-3) |
      | DH-D-LLM-9      | disabled (open (credential policy), D-M5-3) |
      | DH-D-CONNECT-11 | disabled (open (credential policy), D-M5-3) |
      | DH-D-CLI-8      | disabled for public builds (D-M5-6)         |
    And every macOS cell reads "disabled (D-M5-2)"
    And the reader refuses the table once a credential row reads "pending"

  Scenario: Unauthored indexed id blocks its run
    Given a fixture index listing DH-E-XCUA-1 and DH-E-XMISC-4 under DH-S-58 and a "//dsh:scenario DH-E-XCUA-1" test with preflight and cleanup only, under "tools/harness-gate/acceptance/testdata/authored/"
    When "GOWORK=off go -C tools/harness-gate run . require --stage DH-S-58 --root <fixture>" runs
    Then it exits 1 naming DH-E-XMISC-4 as having no scenario test
    And it does not name DH-E-XCUA-1
    And it does not name DH-E-XFORGE-1, which another stage runs
    And the committed fixture tree is unchanged
