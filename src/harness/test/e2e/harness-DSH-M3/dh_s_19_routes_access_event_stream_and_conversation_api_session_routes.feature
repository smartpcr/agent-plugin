@story-harness:DSH-M3 @phase-dh-s-19-routes-access-event-stream-and-conversation-api @stage-session-routes @setup-compose
Feature: Session routes
  The session route package (internal/host/routes/sessions) serves the session
  page, history, prompt, queue, rename, model, fork, delete, upload, attachment
  and completion routes over the session store, the conversation commands and
  the agent registry, behind host/web's forgery check and cookie admission.

  # proof: golden; deps: committed internal/host/routes/sessions/testdata/routes.golden
  @M3-C-2
  Scenario: Session route table pinned
    Given the registered session route package
    When the table is listed
    Then it equals the committed "internal/host/routes/sessions/testdata/routes.golden"
    And every state-changing route is an Action or an Upload
    And every Action route sent without a form token is refused with 403
    And "session.prompt", "session.queue", "session.rename" and "session.model" read MayResume

  # proof: service:loopback-http; deps: ephemeral listener plus service:sqlite-embedded store
  @TC-05s
  Scenario: Prompt over HTTP is idempotent
    Given the host on loopback with a store in a temp dir, a signed-in cookie and a form token
    And a conversation created in a temp workspace
    When "POST /sessions/{sid}/prompt" is sent without the cookie
    Then it answers 401
    When "POST /sessions/{sid}/prompt" is sent without a form token
    Then it answers 403
    When "POST /sessions/{sid}/prompt" is sent twice with request id "req-1"
    Then both answer 200 with the same receipt, the second marked duplicate
    And the log holds 1 user message once the turn settles

  # proof: in-process; deps: none -- fake query service and recorder
  @H-8
  Scenario: The session page draws safe text
    Given a session "s1" whose assistant message contains "<script>alert(1)</script>"
    When "GET /sessions/s1" is recorded as the session page
    Then it answers 200
    And the body draws no model script
    And the body draws the user's text escaped and the nodes by seq

  # proof: in-process; deps: none
  @H-6
  Scenario: Skill completions answer from the catalogue
    Given a session "s1" with a fake skill source and a fake file source
    When "GET /sessions/s1/completions/skill?q=a" is recorded
    Then it answers 200 with the skill "audit" from source "project" and no notice
    And the skill source was asked for prefix "a"
    When "GET /sessions/s1/completions/file?q=a" is recorded
    Then it answers 200 with the candidates "a/main.go" and "a/main_test.go"
    And the file source was asked for prefix "a"
