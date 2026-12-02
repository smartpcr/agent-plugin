@story-harness:DSH-M4 @phase-browser-ui-at-parity @stage-ui-host-services-and-principal-policies @setup-inline
Feature: UI host services and principal policies
  The browser UI's host services run on the real dsh web: a terminal opened over
  a WebSocket survives a page reload and leaves no child once closed (TC-27,
  DH-D-API-8), a settings write must carry the layer's current version
  (DH-D-API-7), and revoking a non-owner principal's policy reaches its open
  page at once (DH-T-API-10). Every row runs the dsh built from this checkout on
  a scratch home over loopback HTTP; nothing is skipped.

  Scenario: Terminal survives a reload
    Given dsh web on a temp home and a Go WebSocket client signed in as the owner
    When the client opens a terminal and writes "echo hi"
    And the client disconnects and reattaches to the terminal
    Then the reattached screen restore contains "hi"
    And the terminal's shell is still running
    When the owner closes the terminal
    Then the attached socket ends with close code 1000
    And the terminal leaves no child process
    And the session lists no terminal

  Scenario: Settings write needs the current version
    Given dsh web on a temp home with its modernc SQLite store and a client signed in as the owner
    And the user settings layer is at version 3
    When two PUTs carry version 3
    Then the first PUT succeeds with a new version
    And the second PUT returns 409 "settings/conflict" with the new version
    And the user settings layer holds the first PUT's value

  Scenario: Revocation reaches an open page
    Given dsh web with the testkit share on a temp home and a client signed in as the owner
    And a non-owner principal with a policy granting one session
    And the principal has the granted session's page and its SSE stream open
    And the principal is refused a session the policy does not grant
    When the owner revokes the policy
    Then the stream receives a "revoked" event
    And the principal's next request for the session page returns 403
