# E2E scenarios of Stage 3.5, workspace "open in" and the session panel's closure (C179, C183,
# DH-D-HOST-9, DH-D-UISIDE-9). They drive the shipped code: the opener behind its own HTTP route, the
# session panel's sections, and a release-built `dsh web` in Chrome. No desktop application is started.
@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-workspace-open-in-and-session-panel-closure @setup-inline
Feature: Workspace open in and session panel closure

  # proof: in-process; deps: none (fake starter). The last step gives the recorded Spec to the real starter
  # beside an ordinary child of the same program, which the registry must hold.
  Scenario: Detached start with only catalogue argv
    Given a fake catalogue that offers "editor"
    And a fake subprocess starter that records each Spec
    And a registered workspace "W"
    When the owner opens workspace "W" in "editor"
    Then the starter recorded one Spec with Detach true
    And its argv is the catalogue's locator and the folder of workspace "W", and nothing else
    And its standard streams are the null device
    And its environment holds none of the host's credentials
    And an application started from that Spec has no Registry entry

  # proof: in-process; deps: none
  Scenario: Unregistered path refused
    Given a fake catalogue that offers "editor"
    And a fake subprocess starter that records each Spec
    And a registered workspace "W"
    When the owner asks for "editor" on each path that is not in a registered workspace:
      | path                                     |
      | the folder above the workspace           |
      | a folder whose name starts with W's      |
      | a path that leaves the workspace with .. |
      | a folder that does not exist             |
    Then each request fails "openpath/unregistered"
    And the starter recorded nothing
    And a folder inside workspace "W" still opens in "editor"

  # proof: golden; deps: internal/ui/openin/testdata/panel_owner.golden and panel_lan.golden
  Scenario: Open in absent away from the host
    Given the session panel rendered for the local owner
    And the same session panel rendered for a LAN principal
    When both renders are compared with their committed goldens
    Then both renders equal their goldens
    And only the owner's render contains "Open in"
    And only the owner's render contains a form that opens an application

  # proof: service:chromium; deps: Chrome as DSH_BROWSER (or the runner's), browser.Require fails without it
  Scenario: Panel works in a real browser
    Given a release build of dsh web with the shipped creator preset and an operator application "e2e-app"
    And the owner signed in with Chrome, in a session whose folder is a registered workspace
    When the owner opens the session panel
    Then "Open in" lists exactly the applications of the host's catalogue, "e2e-app" among them
    When the owner presses "Create your plugin"
    Then the browser lands on a new session with a first draft
    And the page shows the new session's preset "creator"
    And the stored session's preset is "creator"
    And the page raised no error and the host stopped cleanly
