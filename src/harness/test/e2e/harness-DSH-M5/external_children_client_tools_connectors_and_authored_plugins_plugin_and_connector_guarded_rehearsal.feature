@story-harness:DSH-M5 @phase-external-children-client-tools-connectors-and-authored-plugins @stage-plugin-and-connector-guarded-rehearsal @setup-inline
Feature: Plugin and connector guarded rehearsal
  Stage 5.10 of harness:DSH-M5 (DH-S-52, P-213, P-214). The two attach scenarios run dsh of the checkout in
  the installed Chrome with a stand-in for the model's choice of call; the signed-in Claude Code runs only
  when DSH_SCENARIO_CLAUDE_CODE_MODEL names its model. The @hosted scenario is registered only when
  DSH_HOSTED_OAUTH_MCP_URL names a service. While it is unset that scenario is dropped (P-6), not passed, and
  the @hosted-dropped one runs instead: the driver's checks on the kit's stub. In the cut-name
  scenarios server A is named 45 times "a", B is A followed by "_b", L has 64 characters and C has 44.

  Scenario: Agent attaches a plugin after browser consent
    Given dsh web of the checkout on a scratch home with the owner's profile layer, open in the installed Chrome
    And two creator sessions on a stand-in model on loopback, and a scratch plugin dir
    When the first session's agent asks to attach the plugin and the owner allows it on the page
    Then the page asked once, showing the plugin's name, digest, command and capability
    And the plugin's tool answers in the first session
    And the second session lists no plugin, is not offered its tool and cannot call it
    And the profile bytes after the attach and after the host stopped are the bytes from before
    And "DH-E-BOOT-5" passed with the signed-in Claude Code: here when its model is named, else in the sealed record of the merged code

  Scenario: Approved copy made and dropped
    Given dsh web of the checkout on a scratch home with the owner's profile layer, open in the installed Chrome
    And two creator sessions on a stand-in model on loopback, and a scratch plugin dir
    When the first session's agent asks to attach the plugin and the owner allows it on the page
    Then the approved copy in the home holds the plugin dir's files, byte for byte
    And after a change of the plugin dir the tool still answers from the approved copy
    When the owner ends the first session from the second one's page
    Then the store no longer holds that session and the home no longer holds the approved copy
    And both plugin dir listings after equal the listings before
    And "DH-E-EXT-3" passed with the signed-in Claude Code: here when its model is named, else in the sealed record of the merged code

  @hosted
  Scenario: Hosted MCP authorisation created and revoked
    Given dsh built from the checkout and the installed Chrome
    When DH-E-CONNECT-3 and DH-E-UISET-5 run on the configured hosted service
    Then in both the service lists the authorisation after link and none after unlink
    And the web provider's menu shows that it has no credential
    And both hosted scenarios passed on the configured service

  @hosted-dropped
  Scenario: Hosted MCP authorisation: dropped, driver checked on the stub
    Given dsh built from the checkout and the installed Chrome
    When the hosted driver runs the steps of DH-E-CONNECT-3 and DH-E-UISET-5 with no hosted service configured for it
    Then in both the stub lists the authorisation after link and none after unlink
    And the web provider's menu shows that it has no credential
    And the rehearsal's record has DH-E-CONNECT-3 and DH-E-UISET-5 as dropped, for want of the hosted service

  Scenario: A rehearsal starts over unbuilt prerequisites and nothing that counts does
    Given the harness-gate program and the fixture "unbuilt"
    When entry runs for "DH-S-52" as "rehearsal", "counted", "closure" and "build"
    Then the "rehearsal" run exits 0 with a "not counted" line for exactly DH-S-25, 29, 31, 33, 34, 37, 43, 48
    And the "counted" run exits 1 with a "refused" line for exactly DH-S-25, 29, 31, 33, 34, 37, 43, 48
    And the "closure" run exits 1 with a "refused" line for exactly DH-S-25, 29, 31, 33, 34, 37, 43, 48
    And the "build" run exits 1 with a "refused" line for exactly DH-S-25, 29, 31, 33, 34, 37, 43

  Scenario: A rehearsal of a stage with no guarded batch is still refused
    Given the harness-gate program and the fixture "unbuilt"
    When entry runs for "DH-S-51" as "rehearsal"
    Then the "rehearsal" run exits 1 with a "refused" line for exactly DH-S-35, 43
    And it prints neither "admitted" nor "not counted:"
    When entry runs for "DH-S-59" as "rehearsal"
    Then the "rehearsal" run exits 1 naming "entry needs DH-S-58 closed" and "D-M5-1"
    And it prints neither "admitted" nor "not counted:"

  Scenario: The hosted driver runs on the stub and is not skipped
    Given dsh built from the checkout and the installed Chrome
    When the hosted driver runs the steps of DH-E-CONNECT-3 and DH-E-UISET-5 with no hosted service configured for it
    Then it exits 0 with a PASS line for the test and both parts and no SKIP line
    And both report rows read passed for the SHA-256 of that dsh
    And the call after sign-out needs authorization and the view says the service accepted the revocation
    When the driver runs again with only DSH_BIN unset
    Then it exits 1 naming both parts as required and DSH_BIN as not set

  Scenario: Sign-out says what became of the revocation
    Given a linked account "web" on a stub server and issuer for each case of P-214
    When the owner signs out on the connections page in each case
    Then each answer is unlinked with these outcomes and requests to the issuer:
      | case                   | revocation  | reason                     | requests |
      | issuer accepts         | accepted    |                            | 1        |
      | issuer answers 503     | failed      | oauth/issuer-failed        | 1        |
      | sharing off            | failed      | mcp/authorization-required | 0        |
      | saved tokens gone      | failed      | secret/not-configured      | 0        |
      | grant not JSON         | failed      | mcp/authorization-required | 0        |
      | no revocation endpoint | unsupported |                            | 0        |
    And each failed answer shows its reason code and the advice to remove the authorization at the service
    And no answer and no host log holds a token or the issuer's text
    And no grant or token is left in the secret store
    And the host log has one warning for each failed case, with the server's name and the code only

  Scenario: A call after sign-out fails as authorisation required
    Given a host with the linked server "web", whose echo tool an agent has called
    And a step of the agent that resolved its tools before the sign-out
    When the owner signs out of "web"
    And the tool is called by that step, by a new step and by a step resolved after the withdrawal
    Then each of the 3 calls is refused at "resolve" for the account of "web"
    And each left one tool/result and no tool/call, asked for no approval and reached no server
    And the step resolved after the withdrawal was not offered the tool
    And the row of "web" shows "mcp/authorization-required" and not "mcp/connection-closed"
    When the owner links "web" again
    Then the same call succeeds

  Scenario: A sign-out while the approval waits sends nothing
    Given a host with the linked server "web", whose echo tool an agent has called
    When the agent calls the tool, the owner signs out while the approval waits, and then approves
    Then each of the 1 calls is refused at "body" for the account of "web"
    And the session log holds one tool/call, one approval and one tool/result for it
    And its card is drawn as "failed" with the code "mcp/authorization-required"
    And the stub server received no tool call

  Scenario: A withdrawn tool with a cut name is refused for its own server
    Given a host with the linked servers "A, B, L", each publishing a tool with a 60-character name
    And the public name of B's tool is "mcp__", A's name, "__" and 12 hex digits
    When the owner signs out of "B, L" and their tools are withdrawn
    And the long-named tools of "B, L" are called
    Then each call is refused at "resolve" for the account of its own server
    And each left one tool/result and no tool/call, asked for no approval and reached no server
    And the long-named tool of A still answers
    When the owner signs out of "A" and their tools are withdrawn
    And the long-named tools of "B, L" are called
    Then each call is refused at "resolve" for the account of its own server
    And each left one tool/result and no tool/call, asked for no approval and reached no server

  Scenario: After a restart a cut name never points to a wrong server
    Given a started host with the servers "A, B, C, L" configured and none linked
    When the long-named tools of "B, L, C" and the echo tool of A are called
    Then the calls for B and L are not started and name no server
    And the calls for C and A are refused for the account of their own server
    And each left one tool/result and no tool/call, asked for no approval and reached no server
    Given a started host with the servers "A, C" configured and none linked
    When the long-named tools of "B, L, C" and the echo tool of A are called
    Then the calls for B and L are not started and name no server
    And the calls for C and A are refused for the account of their own server
    And each left one tool/result and no tool/call, asked for no approval and reached no server

  Scenario: The new refusal tells a restricted agent nothing
    Given a started host with the servers "web" configured and none linked
    And an agent whose restriction does not admit "mcp__web__echo" and an agent with none
    When the first calls "mcp__web__echo" and the second calls "mcp__nosuch__echo" and "nosuch"
    Then each of the three is answered only that its name is not a registered tool
    And the agent with no restriction is told that "mcp__web__echo" needs the account of "web"

  Scenario: The transcript draws the refusal as not started
    Given a stored session with one result of "mcp/authorization-required" and one of "tools/not-started", both at stage resolve
    When the transcript draws both live and again after the session is reopened
    Then each time both cards have the same not-started state
    And each time the first card shows "mcp/authorization-required"

  Scenario: The security review covers the PR head (P-214 (7) to (9))
    Given a signed-in gh and the stage's merged pull request with its history
    When its reviews and the review ids of the reviewed commit and of the completion head are read
    Then one COMMENT review by an independent reviewer agent passes all six items, each with evidence at its commit, and no later review holds a fail line
    And both review ids are equal and not empty
    And the description's block names the files, the six items and Forge's review crew, and asks for no human sign-off

  Scenario: The security review covers the code that merged (P-214 (9))
    Given a signed-in gh and the stage's merged pull request with its history
    When its reviews and the review ids of the reviewed commit and of the squash commit on main are read
    Then the ids are equal and this stage's own pull request says covered by that review, or it holds a sound review of the squash commit and says replaced by it
