@story-harness:DSH-M3 @phase-dh-s-20-ui-shell-and-design-system @stage-keyboard-widgets-and-region-layout @setup-compose
Feature: Keyboard widgets and region layout
  Stage 3.11 of DH-S-20: ui.dock and ui.frame (C72, DH-D-UIKIT-4/5). The region
  layout is the pure ui/dock model: an intent is applied with dock.Intent.Apply
  to a stored frame state at a frame width and the returned layout is read. The
  confirm dialog is rendered in-process through frame.Views.Confirm and compared
  byte for byte with the committed internal/ui/frame/testdata/dialog.golden.
  No service, no browser, no docker.

  # TC-09a [proof: in-process; deps: none]
  Scenario: Dock intents keep a readable centre
    Given the navigation at its 280 px default
    When the aside is requested open at each frame width with Intent.Apply
      | frame |
      | 1024  |
      | 1280  |
      | 1920  |
    Then the resulting layouts are
      | frame | nav    | navWidth | aside  | asideWidth | main |
      | 1024  | column | 280      | closed | 0          | 744  |
      | 1280  | column | 280      | open   | 576        | 424  |
      | 1920  | column | 280      | open   | 864        | 776  |
    And at 1024 px opening the aside at 45% would have left "#main" 283 px
    And "#main" is at least 400 px wide in every resulting layout

  # TC-09a [proof: in-process; deps: none]
  Scenario: Narrow viewport swaps instead of squeezing
    Given the navigation at its 280 px default
    When the nav and the aside are requested open at each frame width with Intent.Apply
      | frame |
      | 360   |
      | 767   |
    Then the navigation is an open modal drawer and not a column at every width
    And the aside occupies the full frame width with "#main" hidden behind it
    When the aside is closed with Intent.Apply
    Then "#main" is shown at the full frame width and no aside is drawn

  # TC-08g [proof: golden; deps: committed dialog.golden]
  Scenario: Dialog markup degrades without script
    Given the confirm dialog partial for deleting a session
    When it is rendered in English and Chinese
    Then it is a "<dialog>" labelled by its heading and described by its body
    And its request is a plain POST form fallback with a Cancel link back
    And the rendering equals "dialog.golden"
