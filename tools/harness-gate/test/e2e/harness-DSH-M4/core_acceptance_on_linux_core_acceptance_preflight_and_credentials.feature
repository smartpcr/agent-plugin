@story-harness:DSH-M4 @phase-core-acceptance-on-linux @stage-core-acceptance-preflight-and-credentials @setup-inline
Feature: Core acceptance preflight and credentials (DH-S-32 runner, Stage 5.1)
  The DH-S-32 acceptance runner checks its entry, then the services and the
  credential of every selected row before any scenario starts, and a secret scan
  reads its records. A missing service fails the row, never skips it, and the
  stage stays open.

  Scenario: Missing key fails the preflight
    Given the DH-S-32 runner with no key in the environment
    When "DH-E-LLM-4" is selected
    Then its row records "fail (preflight: owner-runtime-key)" and the stage stays open
    And no scenario ran and the owner key was never probed as a service
    And with the key injected into the environment the same row passes its preflight and runs

  Scenario: Secret scan catches a leaked key
    Given a synthetic run record in a temporary directory containing a key-shaped value equal to the injected test key
    When the scan runs
    Then it fails naming the file and line
    And the failure never holds the key value
    And on a clean record the scan passes

  Scenario: Entry refuses a run before S22 closes
    Given the committed acceptance index with DH-S-22 not closed
    When the DH-S-32 runner starts
    Then it exits non-zero naming step 22.12 before running any scenario
    And its refusal matches the committed golden "s22_open"

  Scenario: Entry refuses built-but-not-closed prerequisites
    Given closure fixtures where DH-S-17 is built with no ClosureRecord and DH-S-18 is closed
    When the DH-S-32 entry check runs
    Then it exits non-zero naming DH-S-17 as "built, not closed"
    And its refusal matches the committed golden "s17_built"
    And with both closed and S22 closed the check passes
    And the closure citations match the committed golden "closed"
