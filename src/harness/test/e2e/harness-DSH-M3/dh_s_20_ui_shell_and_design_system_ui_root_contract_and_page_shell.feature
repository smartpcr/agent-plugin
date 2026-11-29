@story-harness:DSH-M3 @phase-dh-s-20-ui-shell-and-design-system @stage-ui-root-contract-and-page-shell @setup-compose
Feature: UI root contract and page shell
  Stage 3.2 of DH-S-20: the view registry and ui.Render (C67, DH-D-UICORE-1),
  the shell's page layout behind every Page route (M3-C-4) and archtest rule 2,
  which keeps trusted HTML inside internal/ui. Every proof runs in-process: views
  render into buffers and recorders, pages compare with the committed goldens of
  internal/ui/shell, and rule 2 type-checks packages the go tool loads.

  # DH-T-UICORE-1..-7; TC-08a [proof: in-process]
  Scenario: Render writes nothing on error
    Given a view whose template fails halfway
    When ui.Render writes the view to a recorder
    Then the recorder body is empty
    And the render error names the failure
    When a Page route answering that view is requested as JSON
    Then a Problem "web/internal" with status 500 is returned instead
    And the response holds none of the view's partial markup

  # TC-08g [proof: golden: internal/ui/shell/testdata/*.golden]
  Scenario: No-script page is one complete document
    Given the session routes behind the page shell for the owner
    When the owner requests GET / in "en"
    Then the page equals the committed golden "page-en"
    And the page contains every landmark exactly once
    And the page has no inline script or style
    And the page carries its form token and X-Dsh-Tab in hx-headers
    When the owner requests GET / in "zh"
    Then the page equals the committed golden "page-zh"
    And the page contains every landmark exactly once
    And the page has no inline script or style
    And the page carries its form token and X-Dsh-Tab in hx-headers

  # TC-10s [proof: service:go-toolchain, ephemeral package loader]
  Scenario: SafeHTML cannot be forged
    Given the go tool loads the harness module with export data
    When archtest rule 2 runs over the tree
    Then no package outside internal/ui converts a string to SafeHTML or template.HTML
    When archtest rule 2 runs over the seeded fixture tree
    Then the seeded conversion in internal/ui/nav fails rule 2
    And every seeded line is reported and nothing else
    And nothing in internal/ui itself is reported
