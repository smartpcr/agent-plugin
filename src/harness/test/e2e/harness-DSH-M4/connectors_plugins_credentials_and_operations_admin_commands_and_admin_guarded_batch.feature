@story-harness:DSH-M4 @phase-connectors-plugins-credentials-and-operations @stage-admin-commands-and-admin-guarded-batch @setup-inline
Feature: Admin commands and the admin guarded batch
  Stage 6.11 of DSH-M4 (impl.md DH-S-38): the published command surface is the
  binary's own (`dsh help --all --json`, TC-26, INV-12), and the session admin
  commands run from a second dsh process beside a live `dsh web` host on the same
  home (DH-D-CLI-7): the host lets an idle session go on session.release, keeps
  a mid-turn one (session/owned, 6) and keeps serving. DH-E-CLI-4 is guarded
  batch 38.4 on a shared scratch home.

  Every scenario runs real built dsh processes; nothing is skipped.

  # proof: golden; deps: committed surface golden, the built release dsh
  @TC-26 @DH-T-CLI-3
  Scenario: Command surface equals the binary
    Given the built release dsh and the committed surface golden "internal/cli/testdata/cli/surface.golden"
    When "dsh help --all --json" runs
    Then it exits 0
    And its output equals the surface golden byte for byte
    And the surface classes "dsh session delete" as admin "write"
    And the surface classes "dsh session list" as admin "read"
    And the surface classes "dsh store check" as admin "read"
    And "dsh help --json" without --all is a usage error with status 64

  # proof: service:dsh-process; deps: two real dsh processes (the testhook build,
  # whose host.testkit-sessions makes the sessions without a sign-in) on one temp
  # home, a loopback model that answers the first turn and holds the second open
  @DH-D-CLI-7
  Scenario: Admin delete beside a live host
    Given a running dsh web on a temp home holding an idle session S and a mid-turn session B
    And session S has a spilled blob in the home
    When "dsh session delete S" runs from a second dsh process
    Then the delete exits 0 printing "deleted S"
    And no host warned that it did not release S
    And session S has no events left in the store and its spilled blob is gone
    And "dsh session list" no longer lists S but still lists B
    And deleting S a second time exits 5 with "session/not-found"
    And "dsh session delete B" from a second process exits 6 with "session/owned" and B keeps its events
    And the dsh web host is still running and serving HTTP
    And "dsh status" exits 0

  # The guarded record of DH-E-CLI-4 is batch 38.4 of harness-gate guarded: the
  # admin commands from a second process beside a live web host on one shared
  # scratch home, on the WSL and Windows lanes (macOS returns with its stage).
  # This gate run executes that scenario itself (scenario-tagged
  # TestAdminCommandsBesideALiveHost, DSH_REQUIRE_SCENARIOS=DH-E-CLI-4 so a skip
  # fails) on this host's lane and reads its report row and its home listings.
  # proof: service:dsh-process; deps: guarded venue, scratch home, operator triggers batch 38.4
  @DH-E-CLI-4
  Scenario: Guarded DH-E-CLI-4 on a shared scratch home
    Given the gate declares batch 38.4 for DH-E-CLI-4 on a "shared scratch home"
    And a shared scratch home with a live host, made by the DH-E-CLI-4 scenario on this host's lane
    When the batch runs DH-E-CLI-4 as a required scenario
    Then DH-E-CLI-4 records "pass"
    And the run logged the shared home's listing before and after the admin commands
    And the shared home still holds its session store after the admin commands
