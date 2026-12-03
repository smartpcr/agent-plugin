@story-harness:DSH-M4 @phase-connectors-plugins-credentials-and-operations @stage-cleanup-observer-and-watchdog @setup-inline
Feature: Cleanup Observer and Watchdog
  A cordis tree reports each effect cleanup's start and end to its cleanup observer
  (38.1, DH-D-CORDIS-10, the only src/go change of M4, pinned by src/harness without a
  replace), and the harness watchdog fed by that observer names a cleanup that does
  not return within its deadline (38.2, DH-D-BOOT-8).

  @proof:in-process @DH-T-CORDIS-15
  Scenario: Observer reports start and end per cleanup
    Given a cordis tree of three nodes with an observer
    When the tree is disposed
    Then the observer receives start and end for each node in dispose order

  @proof:in-process @DH-T-BOOT-19
  Scenario: Watchdog names a stuck cleanup
    Given a node whose cleanup blocks and a fake clock deadline of 5 s
    When the tree is disposed
    Then the watchdog reports that node's name after 5 s and disposal of other nodes continues

  @proof:service:go-toolchain @DH-T-TOOLCHAIN-11
  Scenario: src/go module tagged without replace
    Given the repository after 38.1
    When DH-T-TOOLCHAIN-11 runs
    Then src/harness/go.mod requires the new src/go tag and has no replace
