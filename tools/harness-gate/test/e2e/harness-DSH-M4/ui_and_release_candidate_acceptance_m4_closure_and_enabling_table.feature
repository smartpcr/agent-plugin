@story-harness:DSH-M4 @phase-ui-and-release-candidate-acceptance @stage-m4-closure-and-enabling-table @setup-inline
Feature: DH-S-48 closes only on every required row, the trace verifies clean, and a feature without a pass stays disabled
  Stage 10.5 (M4-DOD-3, M4-DOD-10, M4-SL-3, M4-I-10). The DH-S-48 ClosureRecord is closed only
  when each of its 74 required rows reads pass from a real run; the 4 macOS and Safari rows are
  excluded (D-2). "harness-trace verify" over the committed trace fragments and the acceptance
  index reports no orphan or unresolved id. The enabling table enables a feature on a platform
  only when every proving row there passes; macOS stays disabled.

  Scenario: Closure needs every required row
    Given the committed golden DH-S-48 record with 74 required "pass" rows and 4 macOS or Safari rows
    When tools/harness-gate/closure checks the DH-S-48 record
    Then DH-S-48 is "closed"
    And the stage states of a scratch repository holding the record read DH-S-48 closed at "0123abcd"
    And "harness-gate close" of DH-S-48 on a scratch repository holding the record exits 0 reporting "closed at 0123abcd"
    When the "Windows" row "DH-E-UIKIT-3" is changed to "fail (preflight: chromium)" in a copy in a temp dir
    And tools/harness-gate/closure checks the DH-S-48 record
    Then DH-S-48 is "open"
    And the one blocker names "DH-E-UIKIT-3", "Windows", "chromium" and "M4-DOD-3"
    And the stage states of a scratch repository holding the record read DH-S-48 not closed
    And "harness-gate close" of DH-S-48 on a scratch repository holding the record exits 1 refusing "closed-but-not-ready" on "DH-E-UIKIT-3 [Windows]"

  Scenario Outline: Any one required Chromium row that is not pass keeps DH-S-48 open
    Given the committed golden DH-S-48 record with 74 required "pass" rows and 4 macOS or Safari rows
    When the "<os>" row "<id>" is changed to "<result>" in a copy in a temp dir
    And tools/harness-gate/closure checks the DH-S-48 record
    Then DH-S-48 is "open"
    And the one blocker names "<id>", "<platform>", "<named>" and "M4-DOD-3"
    And "harness-gate close" of DH-S-48 on a scratch repository holding the record exits 1 refusing "closed-but-not-ready" on "<id> [<os>]"

    Examples:
      | os          | id            | result                     | platform | named          |
      | Linux (WSL) | DH-E-UICHAT-1 | fail (preflight: chromium) | Linux    | chromium       |
      | Windows     | DH-E-WEBAPP-1 | fail                       | Windows  | fail           |
      | Linux (WSL) | DH-E-UIWORK-3 | not run (entry refused)    | Linux    | entry refused  |

  Scenario: The committed DH-S-48 record stays open until every required row passes
    Given the committed DH-S-48 evidence record of the repository
    When tools/harness-gate/closure checks the DH-S-48 record
    Then its ClosureRecord table holds 78 rows
    And the record reads closed exactly when it has no blocker
    And DH-S-48 reads closed only if every required row is "pass"
    And the acceptance index stage-status of DH-S-48 agrees with the record
    And "harness-gate close" of DH-S-48 on the repository agrees with the record

  Scenario: Trace verify clean
    Given the final repository state with its committed trace fragments and acceptance index
    When "harness-trace verify" runs against the repository
    Then it exits 0 and prints "verify: PASS"
    And it reports no failed or open category, so no orphan or unresolved id
    And every inventory unit has a disposition
    And the trace-tests check through the acceptance index's built-through reports no missing test and no problem
    And the DH-S-48 scenarios of the acceptance index are exactly the DH-S-48 ClosureRecord catalogue

  Scenario Outline: An orphan or unresolved trace id is reported by harness-trace verify
    Given a scratch copy of docs/harness whose verify reports no "<category>"
    When the scratch trace fragments gain <defect>
    And "harness-trace verify" runs against the scratch copy
    Then it exits 1 and prints "verify: FAIL"
    And it reports "<category>" naming "<named>"

    Examples:
      | defect                                                   | category                                   | named                 |
      | a row for the unit "UP-PKG-e2e.orphan.48"                | row for a unit that is not in the inventory | UP-PKG-e2e.orphan.48  |
      | a link from every row to "DH-D-SESSION-404"              | link to an ID that is not defined          | DH-D-SESSION-404      |

  Scenario Outline: Feature without a pass stays disabled
    Given an enabling-table input where "<feature>" passes only on Linux and its Windows rows <windows>
    When the enabling table is generated from it
    Then "<feature>" is enabled on Linux by every proving row there
    And "<feature>" is disabled on Windows naming "<named>" and "DH-S-48 open"
    And "<feature>" is disabled on macOS for "D-2"
    And the generated table changes no line outside the "<feature>" rows

    Examples:
      | feature                                                    | windows                             | named                                                   |
      | Settings, providers, plugins, permissions and skills pages | read "fail (preflight: chromium)"   | DH-E-UISET-6, DH-E-HOST-6: fail (preflight: chromium)   |
      | Work views                                                 | are missing                         | not run (no row)                                        |
      | Chat and conversation                                      | read "not run (entry refused)"      | not run (entry refused)                                 |
