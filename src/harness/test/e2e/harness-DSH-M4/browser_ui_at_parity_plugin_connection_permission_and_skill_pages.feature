@story-harness:DSH-M4 @phase-browser-ui-at-parity @stage-plugin-connection-permission-and-skill-pages @setup-inline
Feature: Plugin, connection, permission and skill pages (Stage 8.8, DH-S-43)
  The settings page adds a plugin from a local directory, shows connections,
  edits permissions and lists skills. Account linking and connectors stay held
  (H-16, H-17, INV-14), and a live setting edited from two browsers and a second
  process follows the version rule.

  # proof: golden (committed page and route-list goldens)
  Scenario: No account-linking control while H-16 and H-17 are open
    Given the connections page over two MCP servers, one failing, one missing, and registered search and fetch providers
    When it is rendered in "en" and "zh" and the settings routes are listed
    Then each rendered page equals its committed golden "connections-<lang>" in "internal/ui/settings/testdata"
    And the route list equals the committed golden "settings-routes" in "internal/ui/settings/testdata"
    And the page's only controls are the search and fetch provider choices, which post to "/settings/connections" alone
    And the page shows the held note and no link
    And no settings route links an account, adds a connector, installs from a registry or updates a plugin

  # proof: service:stub-plugin plus service:dsh-process
  Scenario: Plugin added from the page shows its capabilities
    Given the dsh built from this checkout and the stub plugin directory
    When the add flow of dsh web on a temp home inspects the stub plugin directory
    Then the run records "DH-S-43-plugin-add" as "passed" against the built dsh
    And the inspection listed the requested capabilities "tools.offer" and "tools.call" unticked
    And nothing ran and nothing was copied into the home before approval
    And after approval of "tools.offer" alone the page lists the plugin with that one grant
    And removal stopped the plugin and left the operator's directory byte-identical

  # proof: service:chromium (DSH_BROWSER, else the machine's Chrome), scratch home
  Scenario: Guarded DH-E-UISET-1 from two browsers and a process
    Given Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight
    When guarded batch "43.9" runs on this machine's lane through the guarded run's plan, inputs, build, preflight and scenarios gates
    Then batch "43.9" passes every gate it ran
    And the batch records "DH-E-UISET-1" as "passed" on this lane at this commit
    And the scenarios ran against the dsh the batch built from this checkout with the testhook tag
    And the stale save from the second browser was refused and its draft kept, then saved
    And no running component restarted across any edit
