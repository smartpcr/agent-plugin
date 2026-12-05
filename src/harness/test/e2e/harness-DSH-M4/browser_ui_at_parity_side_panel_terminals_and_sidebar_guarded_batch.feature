@story-harness:DSH-M4 @phase-browser-ui-at-parity @stage-side-panel-terminals-and-sidebar-guarded-batch @setup-inline
Feature: Side panel terminals and sidebar guarded batch
  The session panel of a local session, served by the real host/web routes of
  ui/sessionpanel, equals the committed golden and offers no "open in" control
  or route while H-20 is open (TC-31, INV-14).

  In headless Chromium from DSH_BROWSER, else the machine's Chrome, the side
  panel's terminal tab runs a full-screen program (`top`; a PowerShell
  process table on Windows, which has no `top`) in the framed xterm island;
  after a reload the island reattaches and the host's snapshot restores the
  program's screen (TC-31 browser half, DH-D-UISIDE-7).

  DH-E-UISIDE-1 on a scratch home: two browser tabs of the built dsh web and a
  second dsh process on the same home. The second process stores a session,
  which tab A archives, undoes and tab B deletes; both tabs converge without a
  reload and the scenario row records passed with the listings before and
  after. A failed browser preflight fails these scenarios, never skips them.

  Scenario: No open-in control while H-20 is open
    Given the session panel of local session "s1" served by host/web
    When the owner requests the session panel HTML
    Then the panel answers 200
    And the panel HTML equals the committed golden "testdata/ui/sidepanel.golden"
    And the panel HTML contains no "open in" control
    And the panel route "/sessions/s1/panel/open-in" answers 404

  Scenario: xterm island survives reload
    Given Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight
    And a terminal tab of the side panel is running top
    When the page reloads
    Then before the reload the island showed top on the alternate screen
    And the terminal reattaches after the reload
    And the restored screen shows top on the alternate screen
    And the page fired no tripwire

  Scenario: Guarded DH-E-UISIDE-1 with two processes
    Given Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight
    And dsh web on a scratch home with two browser tabs and a second dsh process
    When a session the second process stored is archived, undone and deleted
    Then both tabs listed the second process's session before the actions
    And both tabs converged after each action without a reload
    And the listing after equals the listing before without the deleted session
    And the deleted session's page answers 404
    And the scenario row "DH-E-UISIDE-1" records passed
