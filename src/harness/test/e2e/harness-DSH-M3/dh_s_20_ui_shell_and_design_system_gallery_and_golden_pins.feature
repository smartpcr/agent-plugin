@story-harness:DSH-M3 @phase-dh-s-20-ui-shell-and-design-system @stage-gallery-and-golden-pins @setup-compose
Feature: Gallery and golden pins
  ui.gallery (C75, DH-D-UIKIT-10) draws every registered example of every kit
  partial in every state, language and scheme; the same examples are pinned by
  the committed ui/gallery/testdata/*.golden. The gallery is a dev and test
  component: the release catalogue and the composed web profile do not mount it.

  # TC-08g [proof: golden; deps: committed ui/gallery/testdata/*.golden]
  Scenario: Gallery pins every partial
    Given the kit registry
    When the gallery test renders every partial in every state, language and scheme
    Then each output equals its committed golden
    And no registered partial lacks a golden

  # TC-14g [proof: golden; deps: committed composed.golden]
  Scenario: Gallery absent from the product profile
    Given the composed "web" profile
    When the route table is listed
    Then it contains no "gallery" route
    And the test profile with "ui.gallery" contains it
