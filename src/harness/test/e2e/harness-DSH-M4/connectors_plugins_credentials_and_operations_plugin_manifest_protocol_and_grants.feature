@story-harness:DSH-M4 @phase-connectors-plugins-credentials-and-operations @stage-plugin-manifest-protocol-and-grants @setup-inline
Feature: Plugin Manifest Protocol and Grants
  A plugin directory is inspected and approved into a content-addressed copy
  (internal/wire/plugin/manifest); the host runs the approved copy, never the
  source. Every plugin-to-host message passes the capability gate
  (wire/plugin.Gate) before any handler runs, and the protocol v1 conformance
  kit (wire/plugin/kit) reproduces the committed goldens byte for byte.

  # TC-20, INV-7, M4-C-16 [proof: service:tempfs]
  Scenario: Changed source does not change the approved copy
    Given a plugin directory "hello" whose greet tool answers "hello from the approved copy"
    And the directory is inspected and approved into a temp home
    When the source file "greeting.txt" is modified to "changed after approval"
    Then the source is reported changed against the recorded digest
    And the approved copy verifies against the recorded digest
    And the approved copy's digest equals the recorded one
    And the plugin started from the approved copy answers greet with "hello from the approved copy"

  # DH-D-EXT-3 [proof: service:stub-plugin]
  Scenario: Ungranted capability refused
    Given the stub plugin "hello" granted "tools.offer" only
    When it requests "host/subscribe" with params '{"types":["message"]}'
    Then the host refuses with "plugin/capability-denied" because "capability-not-granted"
    And the host logs the refusal of "host/subscribe"
    And the session counts 1 denial

  # DH-T-EXT-3 [proof: golden]
  Scenario: Conformance kit round trip
    Given the protocol v1 message fixtures
    When the kit encodes and decodes them
    Then every encoding equals its committed "testdata/plugin/v1-*.golden"
    And every golden decodes strictly and re-encodes to the same bytes
    And every committed message golden has a fixture
