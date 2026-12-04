@story-harness:DSH-M4 @phase-browser-ui-at-parity @stage-sidebar-files-and-previews @setup-inline
Feature: Sidebar files and previews
  The sidebar's session actions run on the real dsh web over its modernc SQLite
  store: an archive answers the notice that offers undo, the undo restores the
  session, and a delete removes another (DH-D-UISIDE-2). The store, reopened
  after the host stops, holds what the actions left. The scenario runs the dsh
  built from this checkout on a scratch home over loopback HTTP; nothing is
  skipped.

  Scenario: Archive and undo persist
    Given dsh web on a temp home with three sessions
    When the owner archives the first session from the sidebar
    Then the answer is a notice offering undo
    When the owner undoes the archive from the notice
    Then the answer is a notice that the session is restored
    When the owner deletes the second session
    And dsh web stops
    Then the store reopened shows one deleted and two active sessions
    And the first session is not archived
