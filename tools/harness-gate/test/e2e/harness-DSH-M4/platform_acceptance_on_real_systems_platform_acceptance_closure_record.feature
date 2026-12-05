@story-harness:DSH-M4 @phase-platform-acceptance-on-real-systems @stage-platform-acceptance-closure-record @setup-inline
Feature: DH-S-39 ClosureRecord closes only on every required row and reopens 39.20 on a Python client change
  The DH-S-39 ClosureRecord (Stage 7.5, M4-DOD-3) is closed only when each of its 70 required
  (non-macOS) rows reads pass from a real run; the 5 macOS rows are excluded (D-2). Once closed,
  a later commit touching the Python client, the wheel tool or the binary lookup reopens step
  39.20 (M4-C-12); a change confined to the Windows signature does not.

  Scenario: Closure needs every required row
    Given the committed golden DH-S-39 record with 70 required "pass" rows and 5 macOS rows
    And no commit after the DH-S-39 runs changes any path
    When tools/harness-gate/closure checks the DH-S-39 record
    Then DH-S-39 is "closed"
    And the stage states of a scratch repository holding the record read DH-S-39 closed at "0123abcd"
    When the "Linux (WSL)" row "DH-E-EXEC-8" is changed to "fail (preflight: ssh-scratch-account)" in a copy in a temp dir
    And tools/harness-gate/closure checks the DH-S-39 record
    Then DH-S-39 is "open"
    And the one blocker names "DH-E-EXEC-8", "Linux", "ssh-scratch-account" and "M4-DOD-3"
    And the stage states of a scratch repository holding the record read DH-S-39 not closed

  Scenario: The committed DH-S-39 record is closed only when every non-macOS row is pass
    Given the committed DH-S-39 evidence record of the repository
    When tools/harness-gate/closure checks the DH-S-39 record
    Then its ClosureRecord table holds 75 rows
    And the record reads closed exactly when it has no blocker
    And DH-S-39 reads closed only if every non-macOS row is "pass"
    And the acceptance index stage-status of DH-S-39 agrees with the record
    When the "Windows" row "DH-E-EXEC-8" is changed to "fail (preflight: ssh-scratch-account)" in a copy in a temp dir
    And tools/harness-gate/closure checks the DH-S-39 record
    Then DH-S-39 is "open"
    And a blocker names "DH-E-EXEC-8", "Windows" and "ssh-scratch-account"

  Scenario Outline: A commit diff reopens step 39.20 only when it touches the wheel's owners
    Given the committed golden DH-S-39 record with 70 required "pass" rows and 5 macOS rows
    And a commit diff touching "<paths>"
    When the closure check evaluates the DH-S-39 obligations
    Then step 39.20 is reported "<verdict>" through "<owner>"
    And the stage states of a scratch repository holding the record read DH-S-39 "<state>"

    Examples:
      | paths                                                                     | verdict     | owner                                           | state      |
      | src/sdk/python/dsh_sdk/session.py                                         | reopened    | src/sdk/python/dsh_sdk/session.py (37.4)        | not closed |
      | src/sdk/python/dsh_sdk/wire.py                                            | reopened    | src/sdk/python/dsh_sdk/wire.py (37.3)           | not closed |
      | tools/goreleaser/windows-sign.ps1,src/sdk/python/dsh_sdk/runtime.py       | reopened    | src/sdk/python/dsh_sdk/runtime.py (37.6)        | not closed |
      | src\harness\internal\release\pywheel\wheel.go                             | reopened    | src/harness/internal/release/pywheel/wheel.go (37.5) | not closed |
      | tools/goreleaser/windows-sign.ps1                                         | not reopened | -                                              | closed     |
      | tools/goreleaser/windows-sign.ps1,.github/workflows/release.yml           | not reopened | -                                              | closed     |
      | src/sdk/pythonista/x.py,docs/sdk/python.md                                | not reopened | -                                              | closed     |

  Scenario Outline: A real git history after the 39.20 runs reopens step 39.20 only on a Python client change
    Given a scratch git repository whose closed DH-S-39 record cites its base commit
    And a later commit in it changes "<path>"
    When the closure check reads the stage states of the scratch repository
    Then the scratch DH-S-39 reads "<state>" with step 39.20 "<verdict>"

    Examples:
      | path                                 | state      | verdict      |
      | src/sdk/python/dsh_sdk/client.py     | not closed | reopened     |
      | tools/goreleaser/windows-sign.ps1    | closed     | not reopened |
