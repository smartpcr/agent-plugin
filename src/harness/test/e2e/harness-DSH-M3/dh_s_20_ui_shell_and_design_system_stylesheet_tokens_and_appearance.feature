@story-harness:DSH-M3 @phase-dh-s-20-ui-shell-and-design-system @stage-stylesheet-tokens-and-appearance @setup-compose
Feature: Stylesheet tokens and appearance
  Stage 3.10 of DH-S-20: ui.theme (C73, DH-D-UIKIT-2/3). The one stylesheet is
  read from the embedded asset tree, parsed into its cascade layers and compared
  with the committed internal/ui/theme/testdata/style.golden. The appearance is a
  per-principal preference on an in-memory store, set through ui.theme's own
  appearance route and drawn by a real shell page served in-process. No service,
  no browser, no docker.

  # TC-08g [proof: golden; deps: committed style.golden]
  Scenario: Layers and tokens pinned
    Given the embedded stylesheet
    When the layer test parses it
    Then it declares exactly the layers "reset, tokens, base, kit, feature, user" in order
    And only the tokens layer writes a colour literal
    And every colour in "kit" comes from a token
    And every token the stylesheet reads is defined
    And a kit rule painting a literal colour is caught by the same check
    And the file equals "style.golden" and its manifest row

  # TC-09a [proof: in-process; deps: none -- in-memory prefs]
  Scenario Outline: Appearance preference applied
    Given ui.theme is loaded with the shell on an in-memory preference store
    And a principal with appearance=<appearance>
    When the shell renders
    Then <html> carries data-appearance="<appearance>" and color-scheme "<scheme>"
    And the appearance menu shows "<appearance>" checked

    Examples:
      | appearance | scheme     |
      | dark       | dark       |
      | system     | light dark |
      | light      | light      |
