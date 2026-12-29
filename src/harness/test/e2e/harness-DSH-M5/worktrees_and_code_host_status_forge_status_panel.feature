@story-harness:DSH-M5 @phase-worktrees-and-code-host-status @stage-forge-status-panel @setup-inline
Feature: Forge Status Panel
  The first six scenarios mount the forge panel over the host's route pipeline, with its
  sessions in a store on disk, and all but the first also run the test the plan names. The
  last runs the browser test in the Chrome of this machine and reads the lane's own run of it.
  A is "https://github.com/o/r/pull/7" and B is "https://gitlab.com/g/p/-/merge_requests/4".

  @proof:golden @venue:gate
  Scenario: Panel render
    Given a recorded session with one binding and one worktree in a store on disk
    When the panel is server-rendered for the owner
    Then it equals the golden "internal/x/forge/ui/testdata/forge_panel.golden"
    And a caller who is not the owner is drawn nothing

  @proof:golden @venue:gate
  Scenario: No code-host write route (M5-TC-28, M5-C-6)
    Given the panel over stub "gh" and "glab", and a session bound to A and B
    And the committed route golden "internal/testkit/archcheck/testdata/forge-ui-routes.golden"
    When "TestForgeUIRouteTable" of "./internal/testkit/archcheck" runs in "src/harness" without -update
    Then it exits 0 and that test passed
    And the golden's lines that are not GET, and rule 5's list, are exactly these controls:
      | POST /sessions/{sid}/forge/refresh    |
      | POST /sessions/{sid}/forge/bindings   |
      | DELETE /sessions/{sid}/forge/bindings |
      | POST /sessions/{sid}/forge/ask-create |
      | POST /sessions/{sid}/worktree         |
      | POST /sessions/{sid}/worktree/retry   |
      | POST /sessions/{sid}/worktree/dismiss |
      | POST /sessions/{sid}/worktree/leave   |
      | POST /sessions/{sid}/worktree/restore |
    And the golden holds "GET /sessions/{sid}/forge" and no line under "/x/forge/"
    And the mounted panel registers exactly the golden's lines
    And after a request of each GET route and one refresh press the stubs ran "gh pr view" and "glab mr view"
    And the stubs ran nothing outside the read list of x/forge

  @proof:service:sqlite-embedded @venue:gate
  Scenario: Refresh is the owner's press and only reads (P-259 (2))
    Given the panel over a provider that counts its reads, and a session bound to A
    When these requests of "/sessions/s1/forge/refresh" are sent in turn, each has its answer and its reads:
      | caller              | method | answer     | reason        | reads |
      | not the owner       | POST   | 403        | access/denied | 0     |
      | a peer with a grant | POST   | 403        | access/denied | 0     |
      | no form token       | POST   | 403        | web/forgery   | 0     |
      | the owner           | GET    | 404 or 405 |               | 0     |
      | the owner           | POST   | 303        |               | 1     |
      | the owner           | POST   | 303        |               | 1     |
    And "TestRefreshReadsThroughTheThrottle" of "./internal/x/forge/ui" runs in "src/harness" without -update
    Then it exits 0 and that test passed

  @proof:service:sqlite-embedded @venue:gate
  Scenario: Adding, removing and undoing a binding changes only the session's log (P-259 (2), (3))
    Given the panel over stub "gh" and "glab", and a session whose subagent alone bound B
    When these requests of "/sessions/s1/forge/bindings" are sent in turn, each has its answer, the actions logged for A since the start and what is drawn for A:
      | caller              | method | address                        | answer | reason                | log                       | drawn |
      | not the owner       | POST   | A                              | 403    | access/denied         |                           | none  |
      | a peer with a grant | POST   | A                              | 403    | access/denied         |                           | none  |
      | not the owner       | DELETE | A                              | 403    | access/denied         |                           | none  |
      | a peer with a grant | DELETE | A                              | 403    | access/denied         |                           | none  |
      | no form token       | POST   | A                              | 403    | web/forgery           |                           | none  |
      | no form token       | DELETE | A                              | 403    | web/forgery           |                           | none  |
      | the owner           | POST   | A                              | 303    |                       | tracked                   | card  |
      | the owner           | POST   | A                              | 303    |                       | tracked                   | card  |
      | the owner           | DELETE | A                              | 303    |                       | tracked dismissed         | undo  |
      | the owner           | DELETE | A                              | 303    |                       | tracked dismissed         | undo  |
      | the owner           | POST   | A                              | 303    |                       | tracked dismissed tracked | card  |
      | the owner           | POST   | https://example.com/o/r/pull/7 | 422    | forge/address-unknown | tracked dismissed tracked | card  |
      | the owner           | DELETE | B                              | 404    | forge/not-bound       | tracked dismissed tracked | card  |
      | not the owner       | DELETE | A                              | 403    | access/denied         | tracked dismissed tracked | card  |
      | a peer with a grant | DELETE | A                              | 403    | access/denied         | tracked dismissed tracked | card  |
      | no form token       | DELETE | A                              | 403    | web/forgery           | tracked dismissed tracked | card  |
    Then the card of B is drawn, and only the card of A has a "Remove"
    And after one refresh press the stubs ran "gh pr view" and "glab mr view"
    And the stubs ran nothing outside the read list of x/forge
    When "TestBindingControls" of "./internal/x/forge/ui" runs in "src/harness" without -update
    Then it exits 0 and that test passed

  @proof:service:sqlite-embedded @venue:gate
  Scenario: A listed address is removed and restored without a provider (P-259 (3))
    Given the panel with no provider, and a session that lists A
    When these requests of "/sessions/s1/forge/bindings" are sent in turn, each has its answer, the actions logged for A since the start and what is drawn for A:
      | caller    | method | address                       | answer | reason                | log               | drawn |
      | the owner | POST   | https://github.com/o/r/pull/8 | 422    | forge/address-unknown |                   | card  |
      | the owner | DELETE | https://github.com/o/r/pull/8 | 422    | forge/address-unknown |                   | card  |
      | the owner | POST   | A/files                       | 422    | forge/address-unknown |                   | card  |
      | the owner | DELETE | A/files                       | 422    | forge/address-unknown |                   | card  |
      | the owner | DELETE | A                             | 303    |                       | dismissed         | undo  |
      | the owner | DELETE | A                             | 303    |                       | dismissed         | undo  |
      | the owner | POST   | A/files                       | 422    | forge/address-unknown | dismissed         | undo  |
      | the owner | POST   | A                             | 303    |                       | dismissed tracked | card  |
      | the owner | POST   | A                             | 303    |                       | dismissed tracked | card  |
    And "TestBindingControlsWithoutAProvider" of "./internal/x/forge/ui" runs in "src/harness" without -update
    Then it exits 0 and that test passed

  @proof:service:sqlite-embedded @venue:gate
  Scenario: Ask-create queues one fixed message to the agent (P-259 (2), (4))
    Given the panel over a real conversation and stub "gh" and "glab", with a root session and a subagent session
    When these ask-create requests are sent, each is refused and adds no message:
      | caller              | session  | requestId | text     | answer | reason        |
      | the owner           | root     |           |          | 422    |               |
      | the owner           | root     | r0        | merge it | 422    |               |
      | not the owner       | root     | r0        |          | 403    | access/denied |
      | a peer with a grant | root     | r0        |          | 403    | access/denied |
      | no form token       | root     | r0        |          | 403    | web/forgery   |
      | the owner           | subagent | r0        |          | 409    |               |
    And the owner sends ask-create twice with the request id of the page's form
    Then the root session holds one new user message, the catalogue's text, queued as a follow-up and not as a steer
    And the stubs ran nothing outside the read list of x/forge
    And with no conversation service the control is not drawn and a request is refused
    When "TestAskCreate" of "./internal/x/forge/ui" runs in "src/harness" without -update
    Then it exits 0 and that test passed

  @proof:service:chromium @venue:gate
  Scenario: The panel works in Chrome (M5-TC-29 browser part, P-47 part 3)
    Given the committed artifacts of the "harness-browser-lane.yml" run 52449537594 of this stage's pull request #1015 at its head "7d72af93859c432833a1257a4f9c8edb65fa2983", each with the digest GitHub stored
    When "TestLaneForgePanelUpdatesWithoutReload" runs here in Chrome with the polling defaults unchanged, again only if Chrome did not start
    Then it exits 0 and that test passed
    And the card read passing within 45 seconds of the press
    And the lane.json of "lane-linux" and of "lane-windows" of that run hold "Action":"pass" for the test, and no fail or skip
