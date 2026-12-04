@story-harness:DSH-M4 @phase-platform-acceptance-on-real-systems @stage-tools-jobs-workflows-clients-and-proxy-scenarios @setup-inline
Feature: Tools, jobs, workflows, clients and proxy scenarios (DH-S-39 steps 39.7 to 39.15)
  Every step runs real code against real dependencies; nothing is stubbed.
  The first Given finds each row's authored //dsh:scenario test under src: the
  test the runner executes for that row.
  The preflight Given is acceptance.PreflightRows over acceptance.HostS39Probe and
  the runner's own host probes, run on the lane host itself (the WSL distribution
  for the wsl lane, this Windows host for the win lane), so it checks the
  signed-in model route, the SSH scratch account, the two pinned Chrome instances
  of DSH_BROWSER and the intercepting proxy of DSH_TLS_PROXY_URL where a row
  needs them. A When runs the unmodified harness-gate acceptance binary with
  --stage DH-S-39 over this checkout on the lane host, inside its
  acceptance-candidate run. A Then reads the evidence record that run wrote: a row
  passes when its authored //dsh:scenario test printed "--- PASS" in a record that
  exits 0, names this commit and run id, is checksummed and records the row's
  credential kind and account class. A missing dependency fails the step that
  needs it and names it; nothing is skipped.
  The enabling-table scenario is golden: closure.S39ProfileStates and
  closure.RegenerateProfiles over the committed DH-S-39 record and enabling table,
  checked against the committed profiles_pass.golden.

  Scenario: Tool deadlines and jobs pass on every backend
    Given each of "DH-E-TOOLS-2,DH-E-TOOLS-3,DH-E-TOOLS-4,DH-E-CLI-3,DH-E-STORAGE-3,DH-E-JOBS-1,DH-E-PTC-2,DH-E-PTC-3,DH-E-PTC-4" has an authored //dsh:scenario test
    And the "wsl,win" lanes pass the DH-S-39 preflight for "DH-E-TOOLS-2,DH-E-TOOLS-3,DH-E-TOOLS-4,DH-E-CLI-3,DH-E-STORAGE-3,DH-E-JOBS-1,DH-E-PTC-2,DH-E-PTC-3,DH-E-PTC-4" on the signed-in model route
    When DH-S-39 steps 39.7 to 39.10 run on each of those lanes
    Then "DH-E-TOOLS-2", "DH-E-TOOLS-3", "DH-E-TOOLS-4", "DH-E-CLI-3", "DH-E-STORAGE-3", "DH-E-JOBS-1", "DH-E-PTC-2", "DH-E-PTC-3" and "DH-E-PTC-4" each record "pass" per backend with run id, build identity and credential kind
    And each backend's record names a distinct run id

  Scenario: Two browsers answer one approval
    Given each of "DH-E-UICONV-4" has an authored //dsh:scenario test
    And the "wsl,win" lanes pass the DH-S-39 preflight for "DH-E-UICONV-4" on the signed-in model route
    When DH-S-39 step 39.11 runs on each of those lanes
    Then "DH-E-UICONV-4" each record "pass" per backend with run id, build identity and credential kind
    And on every backend the "chromium" preflight of "DH-E-UICONV-4" was ready
    And on every backend the record ran "TestTwoBrowsersOneApproval" inside an acceptance-candidate run that closed

  Scenario: All traffic through the TLS proxy
    Given each of "DH-E-UTIL-1" has an authored //dsh:scenario test
    And the "wsl" lanes pass the DH-S-39 preflight for "DH-E-UTIL-1" on the signed-in model route
    When DH-S-39 step 39.15 runs on each of those lanes
    Then "DH-E-UTIL-1" each record "pass" per backend with run id, build identity and credential kind
    And on every backend the "tls-proxy" preflight of "DH-E-UTIL-1" was ready
    And on every backend the record shows "TestAllTrafficGoesThroughInterceptingProxy/through_the_proxy" passed: the proxy logged every outbound connection and none bypassed it

  Scenario: Profiles enabled only after BUNDLE-5 passes
    Given the committed DH-S-39 record with "DH-E-BUNDLE-5" recorded "pass" on "Linux (WSL)" and "Windows"
    When the enabling table is regenerated
    Then "acp" and "sdk-minimal" are "enabled" on "Linux" and "Windows"
    And "acp" and "sdk-minimal" are "disabled" on "macOS"
    And the regenerated profile rows match the committed golden "dhs39_enabling/profiles_pass.golden"
    And no other line of the committed enabling table changed
    And regenerated from the committed DH-S-39 record itself, the profile rows equal the committed enabling table and enable no platform without a "DH-E-BUNDLE-5" pass
