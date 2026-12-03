@story-harness:DSH-M4 @phase-connectors-plugins-credentials-and-operations @stage-plugin-host-manager-and-plugin-guarded-batch @setup-inline
Feature: Plugin host manager and the plugin guarded batch
  Stage 6.4 of DSH-M4 (impl.md DH-S-34): plugin.host supervises an installed
  plugin's process (DH-D-EXT-4) -- restarting a crashed one within its budget and
  reporting every change of status as plugin.StateChanged (TC-20) -- merges the
  skills a plugin provides into the skill catalogue and lists its process in
  host.inventory (H-12, H-9), and the dsh plugin commands run a plugin directory
  through inspect, grant, run, replace, remove --purge and a --safe launch
  (DH-E-BOOT-3, DH-D-BOOT-9).

  Every scenario runs the real stub plugin (testkit/stubplugin, built by the
  suite) as a child process; nothing is skipped.

  # proof: service:stub-plugin; deps: stub plugin binary on a temp home
  @TC-20
  Scenario: Plugin crash restarted within budget
    Given the stub plugin in crash mode installed on a temp home
    And plugin.host supervises it with a restart budget of 2
    When it crashes three times
    Then two restarts occur, attempts 1 and 2 after a doubling delay
    And the third crash leaves the plugin state "failed" with no process
    And plugin.StateChanged recorded each step in order
    And each running step had its own process

  # proof: service:stub-plugin, service:dsh-process; deps: stub plugin, the
  # release dsh (dsh plugin inspect/add/list) on a private temp home, and the dsh
  # web launch (boot.Process, the path `dsh web` runs) booted on that home in
  # process with only a keyless route, a free port and a probe added; on a host
  # with no passing sandbox backend a trusted seam replaces sandbox.local.
  # host.inventory and the skill catalogue are the services that tree composes.
  @H-12 @H-9
  Scenario: Plugin skill merged and listed
    Given a stub plugin directory providing skill "deploy"
    And the dsh process inspects it and adds it to profile "web" granting what it requests
    And the dsh process boots profile "web" on that home and its plugin.host runs the approved entry
    When the dsh process's skill catalogue and host.inventory are read
    Then "deploy" appears in the skill catalogue with source "plugin:stub"
    And the body of "deploy" is read from the plugin
    And host.inventory lists the stub plugin process as "running"
    And the inventory's plugin section names the stub plugin
    And the dsh process lists entry "plugins:stub" in profile "web"

  # The guarded record of DH-E-BOOT-3 is batch 34.9 of harness-gate guarded on
  # the WSL lane with the signed-in Claude Code route, which the operator
  # triggers (a replay route never counts for it). This gate run is a keyless
  # rehearsal of it, reported as such and never as the guarded record: the same
  # dsh plugin verbs and real dsh web hosts on the Linux lane (natively on Linux
  # or, from a Windows host, inside WSL with bubblewrap confining the plugin),
  # the tools called through the web tree's own tool pipeline instead of by a
  # model. A missing lane fails the row.
  # proof: service:dsh-process; deps: Linux lane, scratch directories created by the runner
  @DH-E-BOOT-3
  Scenario: Guarded DH-E-BOOT-3 lifecycle
    Given a scratch plugin directory and home on the Linux lane
    When the keyless rehearsal inspects, grants, calls both tools, runs, disables and enables, replaces, removes with --purge and starts in safe mode
    Then the rehearsal of DH-E-BOOT-3 records "pass"
    And the granted tool answered and the ungranted one was denied
    And the replacement ran only once its digest was granted
    And the after-listing shows no plugin copy left
    And the rehearsal is not DH-E-BOOT-3's guarded record, which batch 34.9 makes with a signed-in model
