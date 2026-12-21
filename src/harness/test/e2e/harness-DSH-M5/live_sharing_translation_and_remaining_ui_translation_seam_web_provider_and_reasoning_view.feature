@story-harness:DSH-M5 @phase-live-sharing-translation-and-remaining-ui @stage-translation-seam-web-provider-and-reasoning-view @setup-inline
Feature: Translation seam, web provider and reasoning view (harness:DSH-M5 Stage 10.2)
  x/translate (X6, DH-D-XMISC-1..3, DH-ADR-36): one settled reasoning
  paragraph is translated by one chosen provider. translation/request is
  appended and flushed before the provider's Send, exactly one
  translation/outcome settles it, and the translations fold maps the result's
  identity to its ok outcome. translate.model sends on the session's own model
  route; translate.web sends one paragraph to bing or google under the sharing
  gate's translation permit and no shipped layer mounts it; translate.view
  draws each settled reasoning body through the transcript's
  conversation.reasoning-body region with the reasoning partial, as text.
  Everything runs in process on loopback and test-created temp homes; nothing
  skips.

  # proof: service:sqlite-embedded; deps: modernc SQLite on testkit/temphome; scripted model fake
  Scenario: Request committed before dispatch, outcome persisted
    Given a test-created temp home holding a session whose settled reasoning block has the paragraph "Second paragraph." after "First paragraph."
    And the model provider with a scripted model answering "第二段。" whose handler reads the store when called
    When the paragraph "Second paragraph." is translated into "zh" and the home is reopened
    Then "translation/request" for "Second paragraph." was already committed when the provider dispatched
    And "translation/outcome" follows it in the log as its one ok outcome
    And the translations fold rebuilt from the store holds "第二段。" for the paragraph without a second dispatch

  # proof: golden; deps: committed composed-profile goldens (M5-TC-56)
  Scenario: Web provider not in a shipped layer
    Given every shipped profile stacked from the bundles under "internal/boot/profile/bundles"
    When each shipped profile is composed
    Then each profile's entry list equals its committed "testdata/composed/<profile>.golden"
    And no committed golden lists "x/translate/web" or "translate.web"
    And no composed profile mounts "translate.web" as an entry or a preset child

  # proof: service:loopback-http; deps: fake translation endpoint
  Scenario: Web provider sends one paragraph
    Given a fake "bing" translation endpoint on a loopback listener
    And a session whose settled reasoning block has the paragraph "Bonjour, monde." before "Second paragraph."
    And translate.web loaded with the endpoint and the translation permit on
    When the user translates the paragraph "Bonjour, monde." with "bing" into "en"
    Then the translation is "Hello, world."
    And the endpoint received exactly one request, whose body is the paragraph "Bonjour, monde." alone
    And that request's address is "/translate?api-version=3.0&to=en"
    When translate.web is loaded again over a fresh session with a fresh fake endpoint and the translation permit off
    And the user translates the paragraph "Bonjour, monde." with "bing" into "en"
    Then the translation is refused with "translate/unavailable"
    And the endpoint received no request

  # proof: golden; deps: committed render golden internal/x/translate/view/testdata/block-<lang>.golden
  Scenario: Translation rendered as text
    Given a reasoning block whose translation by the chosen provider is:
      """
      <script>alert("x")</script> 思考 <b onclick="x()">b</b>
      """
    When the reasoning view renders the translated block in "en" and in "zh"
    Then no rendered block holds a "<script" or "<b onclick" tag and each holds "&lt;script&gt;"
    And each rendered block equals the committed "internal/x/translate/view/testdata/block-<lang>.golden"

  # proof: golden; deps: committed transcript goldens internal/ui/transcript/testdata/transcript.golden and internal/x/translate/view/testdata/reasoning_region.golden
  Scenario: Reasoning body region wraps settled blocks only
    Given a transcript with one settled reasoning block, one redacted block and a streaming reasoning tail
    When it renders through the composed ui.transcript component without translate.view
    Then ui.transcript declared the "conversation.reasoning-body" region and nothing contributes to it
    And the transcript HTML equals the committed "internal/ui/transcript/testdata/transcript.golden" byte for byte
    When the translate.view component is composed and a translation is chosen
    Then translate.view contributed to the "conversation.reasoning-body" region
    And the settled block's body sits inside "conversation.reasoning-body" as the view's switch and the translated text drawn by the reasoning partial
    And the redacted block is not drawn
    And the streaming tail is unchanged and original
    And the view's one-block page equals the committed "internal/x/translate/view/testdata/reasoning_region.golden"
