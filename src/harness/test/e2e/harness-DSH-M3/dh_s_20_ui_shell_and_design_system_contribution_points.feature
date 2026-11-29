@story-harness:DSH-M3 @phase-dh-s-20-ui-shell-and-design-system @stage-contribution-points @setup-compose
Feature: Contribution points
  The page shell's regions are the points where components contribute UI
  (DH-T-UICORE, architecture.md rule 5). A One region has one writer: only the
  component that declared it contributes to it, and any other component's load
  fails naming the region and its owner. A feature's contributions leave with
  it: unloading it bumps the shell's Epoch, the next render lacks them, and an
  open stream receives one shell replacement of the region. Proofs are
  in-process over a cordis tree, the real ui/shell and the real host/stream hub
  writing into an in-memory stream body. No service, no skip.

  # DH-T-UICORE; TC-08a [proof: in-process; deps: none]
  Scenario: Second writer for a One region fails at load
    Given region "#header" of kind One owned by "ui.shell"
    And the owner contributes "title" to "#header"
    When a feature "feature" contributes "intruder" to "#header"
    Then the load of "feature" fails
    And the load error names the region "#header" and the owner "ui.shell"
    And the shell's Epoch is unchanged
    And "#header" still renders the owner's "title"
    And no contribution "intruder" is placed

  # TC-08a [proof: in-process; deps: none -- fake hub writer]
  Scenario: A feature's UI leaves with it
    Given the shell regions declared by "ui.shell" with its stream source on a hub
    And a feature "feature" contributing a "#nav" item "feature-item"
    And the shell render shows "feature-item"
    And an in-memory stream subscribed to the shell whose baseline "#nav" shows "feature-item"
    When the feature "feature" unloads
    Then the shell's Epoch increments by one
    And the next shell render lacks "feature-item"
    And the stream receives exactly one shell replacement for "#nav"
    And that replacement lacks "feature-item" and carries the new Epoch
    And no contribution of "feature" is placed
