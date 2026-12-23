@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-workspace-open-in-and-session-panel-closure @setup-inline @M5-TC-08
Feature: Workspace "open in" and the session panel's closure (harness:DSH-M5 Stage 3.5)
  The owner at the machine opens a registered workspace in a catalogued editor,
  terminal or file manager (C179, DH-D-HOST-9): a request names a catalogue id,
  never a program, and the child is detached (INV-M5-17). The session panel
  offers it, with "Create your plugin", to that owner only (C183, DH-D-UISIDE-9,
  closes H-20).

  # proof: in-process; deps: none -- fake starter
  Scenario: Detached start with only catalogue argv
    When the open-in proof "TestOpenStartsDetachedWithOnlyCatalogueArguments" runs in "./internal/host/openpath"
    Then the open-in proof passes

  # proof: in-process; deps: none
  Scenario: Unregistered path refused
    When the open-in proof "TestRefusals" runs in "./internal/host/routes/openin"
    Then the open-in proof passes

  # proof: in-process; deps: none
  Scenario: A LAN or viewer principal is refused
    When the open-in proof "TestLANPrincipalRefused" runs in "./internal/host/routes/openin"
    Then the open-in proof passes

  # proof: golden; deps: committed render goldens
  Scenario: Open in absent away from the host
    When the open-in proof "TestOnlyTheOwnersPanelHasOpenIn" runs in "./internal/ui/openin"
    Then the open-in proof passes

  # proof: service:chromium; deps: hosted-image Chrome as DSH_BROWSER, browser.Require fails when absent
  Scenario: Panel works in a real browser
    When the browser-lane open-in proof "TestLaneOpenInAndCreatePlugin" runs in "./internal/testkit/web"
    Then the open-in proof passes
