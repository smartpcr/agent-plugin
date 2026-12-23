@story-harness:DSH-M5 @phase-external-children-client-tools-connectors-and-authored-plugins @stage-mcp-account-linking-and-connectors @setup-inline
Feature: MCP account linking and connectors (harness:DSH-M5 Stage 5.4)
  connect/mcp/oauth (DH-D-CONNECT-4, C191) links an MCP server's account with
  PKCE, refreshes an expired token once, and on unlink revokes the grant and
  deletes every token of it. Tokens live only in the secret store and never
  reach a log or a page (M5-TC-17). connect/connector/skillset
  (DH-D-CONNECT-9, C192) turns on a pinned skill set from a local directory or
  archive only, refusing a URL. P-37 makes Forge's review crew's outcome on the
  Stage 5.4 files, recorded in DH-S-52.md, the stage's merge condition.

  # proof: service:git; deps: the lane's git, a full-history checkout of the
  # PR head (the checkout's HEAD) and the committed evidence file.
  Scenario: Review outcome covers the merged files
    Given the P-37 row in "docs/stories/harness-DSH-M5/evidence/DH-S-52.md" and the PR head
    When git diff --name-only runs from the reviewed commit to the PR head over the P-37 files
    Then it prints nothing
    And the row names that commit in full
    And each of the five checklist items is "pass"

  # proof: service:stub-mcp; deps: stubmcp OAuth mode and the fake issuer on
  # loopback, the in-process secret store, the fake clock.
  Scenario: PKCE link, refresh and revoke
    Given stubmcp in OAuth mode behind the fake issuer on loopback
    And an account manager for "tickets" on the fake clock over an in-process secret store
    And before the account is linked the server is refused "mcp/authorization-required" with no request sent
    When the account is linked through the loopback callback
    Then the server is reachable
    When the access token expires on the fake clock
    Then the server is reachable 3 times
    And the issuer served 1 code exchange and 1 refresh request
    When the account is unlinked
    Then the issuer served 1 revocation request
    And no secret of the account is left in the store
    And the server is refused "mcp/authorization-required" with no request sent

  # proof: service:loopback-http; deps: the fake issuer, the in-process
  # secret-store backend.
  Scenario: Token never in log or page
    Given stubmcp in OAuth mode behind a fake issuer that issues "tok-XYZ"
    And an account manager for "tickets" on the fake clock over an in-process secret store
    And the account is linked through the loopback callback
    And the server is reachable
    And the issuer revoked "tok-XYZ", so the server refuses it and the refresh is refused
    When the session log and the connections page render are searched
    Then the session log records the account events
    And the connections page draws the server "tickets" with "mcp/authorization-required"
    And neither contains "tok-XYZ"

  # proof: service:tempfs; deps: a t.TempDir() archive.
  Scenario: Skill set only from a local directory
    Given a skill registry and a skill-set root in a temp dir
    And a temp dir archive holding the skill "guide"
    When the skill-set connector "remote" pointed at "https://codeload.github.com/vendor/skills/tar.gz/abc" is turned on
    Then it is refused "connector/remote-skillset"
    And nothing is written under the skill-set root
    When the skill-set connector "vendor" pointed at the temp dir archive is turned on
    Then the installed copy is checked against its pin
    And the skill "guide" is loaded from the set "vendor"
