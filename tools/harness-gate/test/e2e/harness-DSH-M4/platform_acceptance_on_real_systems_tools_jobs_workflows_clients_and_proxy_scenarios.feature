@story-harness:DSH-M4 @phase-platform-acceptance-on-real-systems @stage-tools-jobs-workflows-clients-and-proxy-scenarios @setup-inline
Feature: Tools, jobs, workflows, clients and proxy scenarios (DH-S-39 steps 39.7 to 39.15)
  Every step runs real product code; nothing is stubbed or skipped. The suite
  has two tiers.
  In the default (in-process) tier the gate host provisions every dependency
  itself. The backends are this Windows host and its WSL distribution's Linux
  (or, from a Linux controller, that host and the Windows host DSH_S73_WINDOWS_SSH
  names, whose checkout DSH_S73_WINDOWS_REPO must be at the same commit):
  each row's product tests (the code its //dsh:scenario test drives) are built
  from src/harness and run natively on Windows and as a GOOS=linux test binary
  inside WSL, and each backend's run is written as a checksummed record naming
  its run id, commit and one pass or fail line per row. DH-E-TOOLS-2, DH-E-TOOLS-3, DH-E-TOOLS-4,
  DH-E-STORAGE-3, DH-E-JOBS-1, DH-E-PTC-2, DH-E-PTC-3, DH-E-PTC-4 and DH-E-CLI-3 also run their authored //dsh:scenario tests against the release
  dsh on every backend,
  through the scenario driver and tools/harness-gate/inputs/guarded-dh-s-39.env.
  DH-E-UICONV-4 is the
  assembled web host with two tabs of the owner answering one approval at once
  and, on every backend, the real testhook dsh web on the replay model
  with two Chrome instances (on Linux the pinned, checksum-verified Chrome for
  Testing the suite provisions in the WSL user cache) (own processes and profiles, signed in as the owner)
  pressing "Allow once" on the same approval at the same instant: one 204, one
  409, and every page drawing the approval settled.
  DH-E-UTIL-1 starts a TLS-intercepting proxy with a per-run CA in this process,
  checks it with the DH-S-39 runner's own tls-proxy preflight, builds the release
  candidate's dsh from src/harness and runs "dsh headless" with HTTPS_PROXY naming
  the proxy: its llm.deepseek model route and an MCP server over streamable HTTP
  (mcp.fleet) live on hosts that resolve nowhere, so a request that bypassed the
  proxy cannot succeed. dsh's own audit of its outbound permits is checked
  against the proxy log; web_fetch connects directly by design (DH-E-CONNECT-5)
  and the run does not call it (open question to the operator). An independent
  observer repeats the proxied run on the Linux backend inside a user and network
  namespace whose only route out is a dummy device: a calibration dial must raise
  that device's tx packet count, and the dsh run must leave it unchanged.
  With DSH_E2E_S73_TIER=lanes the same scenarios run on the operator's machines
  instead: the DH-S-39 preflight over the signed-in model route, two pinned
  Chrome instances and the operator's proxy, then the harness-gate acceptance
  binary on each lane (go test -timeout 720m). A missing dependency fails the
  step that needs it and names it.
  The enabling-table scenario is golden: closure.S39ProfileStates and
  closure.RegenerateProfiles over the committed DH-S-39 record and enabling table,
  checked against the committed profiles_pass.golden.

  Scenario: Tool deadlines and jobs pass on every backend
    Given each of "DH-E-TOOLS-2,DH-E-TOOLS-3,DH-E-TOOLS-4,DH-E-CLI-3,DH-E-STORAGE-3,DH-E-JOBS-1,DH-E-PTC-2,DH-E-PTC-3,DH-E-PTC-4" has an authored //dsh:scenario test
    And Linux and Windows machines for "DH-E-TOOLS-2,DH-E-TOOLS-3,DH-E-TOOLS-4,DH-E-CLI-3,DH-E-STORAGE-3,DH-E-JOBS-1,DH-E-PTC-2,DH-E-PTC-3,DH-E-PTC-4"
    When DH-S-39 steps 39.7 to 39.10 run on each backend
    Then "DH-E-TOOLS-2", "DH-E-TOOLS-3", "DH-E-TOOLS-4", "DH-E-CLI-3", "DH-E-STORAGE-3", "DH-E-JOBS-1", "DH-E-PTC-2", "DH-E-PTC-3" and "DH-E-PTC-4" each record "pass" per backend with run id and build identity
    And each backend's record names a distinct run id

  Scenario: Two browsers answer one approval
    Given each of "DH-E-UICONV-4" has an authored //dsh:scenario test
    And Linux and Windows machines for "DH-E-UICONV-4"
    When DH-S-39 step 39.11 runs on each backend
    Then "DH-E-UICONV-4" each record "pass" per backend with run id and build identity
    And on every backend both answerers posted the same approval: exactly one was accepted and the other was told it was already answered
    And each backend's record names a distinct run id

  Scenario: All traffic through the TLS proxy
    Given each of "DH-E-UTIL-1" has an authored //dsh:scenario test
    And a TLS-intercepting proxy with a per-run certificate that the DH-S-39 "tls-proxy" preflight reports ready
    When DH-E-UTIL-1 runs
    Then the proxy log lists every outbound connection of the run, each with "User-Agent: dsh"
    And no connection of the run bypassed the proxy
    And without the per-run certificate every request fails with a certificate error and none is decrypted
    And a pac+http "HTTPS_PROXY" is refused by name, never by value

  Scenario: Profiles enabled only after BUNDLE-5 passes
    Given the committed DH-S-39 record with "DH-E-BUNDLE-5" recorded "pass" on "Linux (WSL)" and "Windows"
    When the enabling table is regenerated
    Then "acp" and "sdk-minimal" are "enabled" on "Linux" and "Windows"
    And "acp" and "sdk-minimal" are "disabled" on "macOS"
    And the regenerated profile rows match the committed golden "dhs39_enabling/profiles_pass.golden"
    And no other line of the committed enabling table changed
    And regenerated from the committed DH-S-39 record itself, the profile rows equal the committed enabling table and enable no platform without a "DH-E-BUNDLE-5" pass
