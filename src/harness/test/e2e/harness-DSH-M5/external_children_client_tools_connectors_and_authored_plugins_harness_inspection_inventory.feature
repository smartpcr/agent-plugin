@story-harness:DSH-M5 @phase-external-children-client-tools-connectors-and-authored-plugins @stage-harness-inspection-inventory @setup-inline
Feature: Harness inspection inventory (harness:DSH-M5 Stage 5.7)
  host.inspect (C195, DH-D-EXT-8) is a read-only view of the composed harness:
  a registry of providers (Entries, Config, Tools, Events, Plugins,
  PluginProtocol, Runtime), each a set of read methods. tool.inspect declares
  the model tool harness_inspect over it, a pipeline tool whose one effect is
  none. No operation writes and none reaches config.Service.Apply (M5-TC-21,
  DH-T-EXT-12).

  # proof: golden; deps: committed golden internal/host/inspect/testdata/inventory.golden
  Scenario: Inventory of a fixed composition
    Given a fixed test composition with two plugins
    When the inventory is rendered
    Then the rendered inventory describes the plugins "alpha" and "beta"
    And it equals the committed golden "internal/host/inspect/testdata/inventory.golden"

  # proof: in-process; deps: none
  Scenario: Inspection cannot change state
    Given the inspection tool
    When the catalogue test enumerates its operations
    Then the catalogue enumerates every operation of the 7 providers
    And none is a write
    And none reaches config.Service.Apply
