@story-harness:DSH-M4 @phase-platform-acceptance-on-real-systems @stage-connector-plugin-office-acp-and-python-scenarios @setup-inline
Feature: Connector, plugin, Office, ACP and Python scenarios on real systems (DH-S-39, steps 39.16-39.20)
  The Stage 7.4 runners (internal/testkit/scenarios, build tag scenario) drive the
  built dsh against operator services. Each Given is its service's TEC-3 preflight
  (evidence/DH-S-39.md); each When runs this lane's required rows in a child
  `go test -tags scenario` under DSH_REQUIRE_SCENARIOS and reads the rows they
  report; each Then needs every row to record pass. Without the operator's MCP
  servers (E5) the suite provisions ephemeral stdio MCP servers and the EXT
  inputs, and the real runners run against them. Without an installed
  LibreOffice (E4) it downloads the pinned release, checks its published
  SHA-256, unpacks it into the user cache (no install, no admin), converts a
  test deck with it and supplies the MEDIA inputs. A failed preflight records its
  rows `fail (preflight: <service>)` and starts no scenario body (the runners still
  run without inputs and must report the rows failed, never skipped). There is no
  stand-in.

  # [proof: service:mcp-servers; deps: operator-installed servers, preflight starts each and lists its tools]
  Scenario: MCP and plugin scenarios pass
    Given operator MCP servers and the test plugin
    When steps "39.16" and "39.17" run
    Then the rows "DH-E-CONNECT-1, DH-E-CONNECT-5, DH-E-CONNECT-6, DH-E-CONNECT-7, DH-E-EXT-1, DH-E-EXT-2, DH-E-EXT-4" record "pass" on this lane

  # [proof: service:libreoffice; deps: operator-installed LibreOffice, preflight `soffice --version`]
  Scenario: Office scenarios pass with real LibreOffice
    Given LibreOffice at or above the minimum version
    When step "39.18" runs
    Then the rows "DH-E-MEDIA-1, DH-E-MEDIA-2, DH-E-MEDIA-3" record "pass" on this lane
    And no soffice process remains

  # [proof: service:clean-vm; deps: fresh VM without Go, service:python-runtime preflight]
  Scenario: Wheel proven on a clean machine
    Given the acceptance wheel on the draft release
    When step "39.20" installs it on a clean machine and runs PYSDK-1..3
    Then the rows "DH-E-PYSDK-1, DH-E-PYSDK-2, DH-E-PYSDK-3" record "pass" on this lane
    And the record lists each wheel's SHA-256

  # [proof: service:acp-client; deps: provided client, preflight initialize round trip]
  Scenario: ACP client drives dsh
    Given an ACP-speaking client of E7
    When step "39.19" runs
    Then the rows "DH-E-SDK-3, DH-E-ACPSDK-1" record "pass" on this lane
