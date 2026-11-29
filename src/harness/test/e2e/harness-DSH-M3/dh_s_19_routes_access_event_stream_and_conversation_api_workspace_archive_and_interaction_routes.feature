@story-harness:DSH-M3 @phase-dh-s-19-routes-access-event-stream-and-conversation-api @stage-workspace-archive-and-interaction-routes @setup-compose
Feature: Workspace archive and interaction routes
  The workspaces route package (internal/host/routes/workspaces) serves archive,
  pin, grant, interaction, workspace and directory routes over the session store,
  the workspace registry and the human registry, and stays apart from every other
  route package.

  # proof: service:loopback-http; deps: ephemeral listener plus service:sqlite-embedded store
  @TC-13s
  Scenario: Archive with running work
    Given a host on loopback over a SQLite store in a temp home with session "s1" running a replay turn
    When "POST /sessions/s1/archive" is sent
    Then it answers 409 naming the running turn
    And session "s1" is not archived
    When "POST /sessions/s1/archive" is sent with stop=1
    Then it answers 204
    And the replay turn of session "s1" ends cancelled
    And session "s1" reads archived
    When "DELETE /sessions/s1/archive" is sent
    Then it answers 204
    And session "s1" is not archived

  # proof: in-process; deps: none -- fake registry
  @TC-13a
  Scenario: Settled interaction answers 409
    Given a fake human.Registry whose item "i1" is already answered
    When "POST /interactions/i1" is driven with a valid token
    Then it answers 409
    And Answer was called 0 times

  # proof: service:sqlite-embedded; deps: ephemeral store plus service:loopback-http
  @TC-13s
  Scenario: Grant revoke over the store
    Given a live session "s1" with one directory grant persisted in a temp home
    When "DELETE /sessions/s1/grants/{gid}" is sent for that grant
    And "GET /sessions/s1/grants" follows
    Then the grant list is empty
    And the store records the grant ended with reason "revoked" by the owner

  # proof: service:go-toolchain; deps: ephemeral package loader; the committed golden is the table oracle
  @TC-10s
  Scenario: Route packages stay independent
    Given the harness module tree
    When archtest rule 7 runs
    Then neither route package imports the other
    And rule 7 reports a seeded cross-import between the route packages
    And the registered workspaces table equals the committed "internal/host/routes/workspaces/testdata/routes.golden"
