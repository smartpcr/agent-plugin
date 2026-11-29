@story-harness:DSH-M3 @phase-dh-s-20-ui-shell-and-design-system @stage-component-inventory @setup-compose
Feature: Component inventory
  C69, host.inventory (DH-D-HOST-10, DH-ADR-HOST-11): a read-only projection of
  what is composed in this host -- the components, the routes, the shell regions
  and the stream sources each one owns. On every swap of the composition it
  notifies inventory.Changed with exactly what came and went. Plugin rows are
  held open until EXT-4 (H-9). Proofs are in-process over a cordis tree and the
  committed host/inventory golden. No service, no skip.

  # TC-14a [proof: in-process; deps: none]
  Scenario: Inventory follows composition
    Given an in-memory composition with the components "alpha", "beta" and "gamma"
    And the inventory lists the route, region and source of each of them
    When the component "beta" unloads
    Then inventory.Changed fires once
    And that change removes exactly the rows of "beta" and adds nothing
    And the listing loses exactly the route, region and source rows of "beta"
    And the rows of "alpha" and "gamma" are still listed

  # H-9 [proof: golden; deps: committed host/inventory/testdata/plugins.golden]
  Scenario: Plugin rows held open
    Given the inventory page fragment of an in-memory composition
    When its plugin section is rendered in "en" and "zh"
    Then the plugin part reports no plugin available and no row
    And each language reads the "inventory.plugins.not-available-yet" key
    And the plugin section lists no row in any language
    And the rendering matches the committed golden "plugins"
    And the whole inventory page carries the same plugin section in "en" and "zh"
