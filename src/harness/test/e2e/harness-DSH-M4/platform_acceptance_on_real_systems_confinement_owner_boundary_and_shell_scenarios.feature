@story-harness:DSH-M4 @phase-platform-acceptance-on-real-systems @stage-confinement-owner-boundary-and-shell-scenarios @setup-inline
Feature: Confinement, owner boundary and shell scenarios on real systems (DH-S-39 steps 39.2..39.6)
  The confinement rows run through the real sandbox seam (world/sandbox/local) once
  per backend of the Linux and Windows halves, the shell rows run the real
  executors against this machine's own shells, and DH-E-HOST-11 exports through the
  real otlplog channel to a collector until the sharing off-switch is set.

  Scenario: Confinement scenarios pass on Linux and Windows
    Given the Linux variants and Windows machines of E2 with this machine's preflight
    When steps 39.2 and 39.3 run on every confinement half
    Then "DH-E-SANDBOX-2", "DH-E-SANDBOX-5" and "DH-E-EXEC-8" record "pass" per platform
    And a write root over the harness home is refused "sandbox/home-writable" with the denied exit status
    And "DH-E-SANDBOX-3" reads "not run (macos-return-stage)"

  Scenario: Owner boundary and shells pass
    Given the same machines and this machine's shells
    When steps 39.4 to 39.6 run
    Then the HOST-7/8/9 and EXEC-2..7 rows record "pass" on this machine's platform half
    And the macOS rows read "not run (macos-return-stage)"
    And the PowerShell 5.1 result is written to the DH-S-13 row

  Scenario: Real collector stops on the switch
    Given a real OTLP collector of E6 whose preflight accepts an empty batch
    When DH-E-HOST-11 sets the off-switch mid-run with a request in flight
    Then the collector receives no record after the switch time
    And the in-flight batch is cancelled and every later record is refused
    And a dsh built with the testhook sender is refused at the release boundary
