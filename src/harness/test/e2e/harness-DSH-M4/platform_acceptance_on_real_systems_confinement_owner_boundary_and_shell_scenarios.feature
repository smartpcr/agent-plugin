@story-harness:DSH-M4 @phase-platform-acceptance-on-real-systems @stage-confinement-owner-boundary-and-shell-scenarios @setup-inline
Feature: Confinement, owner boundary and shell scenarios on real systems (DH-S-39 steps 39.2..39.6)
  Each half of E2 runs on its own machine: the Windows half on the Windows host,
  the Linux half natively on Linux or, from Windows, in WSL (the suite
  cross-compiled for linux). A half runs real confined commands under the real
  backends of sblocal.Platform (bubblewrap and Landlock; the restricted token),
  real one-shot and persistent shells, and reports every check; nothing is
  stubbed. DH-E-HOST-11 exports through the real otlplog channel to a collector
  until the sharing off-switch is set.

  Scenario: Confinement scenarios pass on Linux and Windows
    Given the Linux variants and Windows machines of E2, each past its preflight
    When steps 39.2 and 39.3 run a real confined command on every confinement half
    Then "DH-E-SANDBOX-2", "DH-E-SANDBOX-5" and "DH-E-EXEC-8" record "pass" per platform
    And no confined write reached the harness home, its secrets or a path outside the write roots
    And the network, the host's processes, the control socket and the job were out of reach where the backend governs them
    And a write root over the harness home is refused "sandbox/home-writable" with the denied exit status
    And "DH-E-SANDBOX-3" reads "not run (macos-return-stage)"

  Scenario: Owner boundary and shells pass
    Given the same machines and their shells
    When steps 39.4 to 39.6 run
    Then the HOST-7/8/9 and EXEC-2..7 rows record "pass" on Linux and Windows
    And every persistent shell kept its state across an interrupt and left no process when closed
    And no descendant outlived a timed-out command and the job could not be left
    And every quoted string printed back exactly through each shell
    And the macOS rows read "not run (macos-return-stage)"
    And the PowerShell 5.1 result is written to the DH-S-13 row

  Scenario: Real collector stops on the switch
    Given a real OTLP collector of E6 whose preflight accepts an empty batch
    When DH-E-HOST-11 sets the off-switch mid-run with a request in flight
    Then the collector receives no record after the switch time
    And the in-flight batch is cancelled and every later record is refused
    And a dsh built with the testhook sender is refused at the release boundary