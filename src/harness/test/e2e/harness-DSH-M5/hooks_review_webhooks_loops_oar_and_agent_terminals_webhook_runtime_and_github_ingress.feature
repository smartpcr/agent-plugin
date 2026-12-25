@story-harness:DSH-M5 @phase-hooks-review-webhooks-loops-oar-and-agent-terminals @stage-webhook-runtime-and-github-ingress @setup-inline
Feature: Webhook Runtime and GitHub Ingress
  Each scenario boots the shipped web profile on a temp home, with the shipped
  x.webhook bundle turned on by an operator layer that adds a rule for push, a
  webhook secret generated for the scenario and a scripted model. The deliveries
  are testkit/webhooksender's, over loopback.

  @M5-TC-33 @proof:service:webhook-sender @venue:gate @edge
  Scenario: Wrong signature refused before parse
    Given the GitHub listener on loopback
    When webhooksender posts a malformed JSON body with a "wrong" signature
    And webhooksender posts a malformed JSON body with a "missing" signature
    Then each reply is 401 and no parse error is logged
    But the same body with the right signature is parsed and refused 400
    And the temp home holds no session and no delivery

  @M5-TC-33 @proof:service:sqlite-embedded @venue:gate @edge
  Scenario: Duplicate delivery starts one session
    Given a rule matching push
    When the same delivery id is sent twice
    Then both deliveries are answered 202 and the model is asked once
    And exactly one session exists in the temp home and webhook.deliveries holds one row
    And that row names the session and counts one duplicate

  @M5-TC-33 @proof:service:loopback-http @venue:gate @edge
  Scenario: Listener serves nothing else
    Given the dedicated listener on an ephemeral port
    When GET / and GET /api/sessions are requested on its port
    Then both return 404
    But the web host's own listener does not answer GET / with 404
    And the dedicated listener answers a signed delivery on its one path with 202
