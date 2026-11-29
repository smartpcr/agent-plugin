@story-harness:DSH-M3 @phase-dh-s-20-ui-shell-and-design-system @stage-icons-and-product-mark @setup-compose
Feature: Icons and product mark
  Stage 3.12 of DH-S-20: the glyph and artwork sprites of ui.assets and ui.brand
  (C74, DH-D-UIKIT-9, DH-ADR-UIKIT-6/7). The sprites are read from the embedded
  asset tree and checked against the committed files and the manifest; the header
  is rendered in-process, alone and in a real shell page with ui.brand loaded, and
  compared with the committed internal/ui/brand/testdata/header.golden. No
  service, no browser, no docker.

  # TC-14a [proof: in-process; deps: none -- embed.FS]
  Scenario: Every icon used is in the sprite
    Given the kit's icon references
    When the sprite test runs
    Then every referenced id exists in the recorded sprite
    And every sprite id is referenced
    And the recorded sprites match their committed files and manifest rows

  # TC-08g [proof: golden; deps: committed header.golden]
  Scenario: Header shows the product name
    Given the shell header in "en" and "zh"
    When it is rendered
    Then it equals "header.golden" with name "dsh" and the neutral mark
    And the shell page's header carries the same mark and name in each language
