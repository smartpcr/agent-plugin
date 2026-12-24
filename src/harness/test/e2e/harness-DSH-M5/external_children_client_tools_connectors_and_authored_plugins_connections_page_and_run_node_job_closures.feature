@story-harness:DSH-M5 @phase-external-children-client-tools-connectors-and-authored-plugins @stage-connections-page-and-run-node-job-closures @setup-inline
Feature: Connections page and run node job closures
  Stage 5.9 of harness:DSH-M5 (M5-TC-22). The owner links and unlinks accounts on
  the connections page, and a background run's node names the job that hosts it.

  Scenario: Connections page render
    Given OAuth MCP servers "tickets" and "wiki" behind one issuer
    And the owner has linked "tickets" and not "wiki"
    And a web provider "brave" without a credential
    When the connections page is server-rendered
    Then the page equals its golden "connections.golden"
    And the account of "tickets" is in phase "linked"
    And the account of "wiki" is in phase "unlinked"
    And the web provider "brave" gives the reason "no credential"
    And the page holds none of the tokens the issuer gave out

  Scenario: Run node shows the job
    Given the recorded session "background_session.dshx" with a background workflow
    When the run node is rendered
    Then the node equals its golden "run_node_job.golden"
    And the node shows the id of the job the recording registered
    And the node links each recorded member to that member's session
    And the node's Stop stops that job and not the turn

  Scenario: Pages work in Chrome
    Given a release build of dsh web with a stub OAuth MCP server "tickets"
    And the owner signed in with Chrome
    When the owner opens the connections page
    Then the account goes to phase "unlinked" without a reload
    When the owner starts linking the account
    Then the account goes to phase "linking" without a reload
    When the owner authorizes on the issuer's page
    Then the account goes to phase "linked" without a reload
    And the server "tickets" connects with the issuer's token
    When the owner unlinks the account
    Then the account goes to phase "unlinked" without a reload
    And the issuer's token is revoked
    When the owner opens a background run of two members
    Then the run node shows the id of the one job the host runs
    And each member of the run links to a session page that opens
    When the owner stops the run from its node
    Then the node ends as "cancelled" without a reload
    And the page raised no error and the host stopped cleanly
    And the stored session holds the run and its killed job under the shown id
