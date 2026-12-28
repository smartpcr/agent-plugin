@story-harness:DSH-M5 @phase-live-sharing-translation-and-remaining-ui @stage-whole-conversation-titles-feature-guide-and-optional-bundles @setup-inline
Feature: Whole Conversation Titles, Feature Guide and Optional Bundles (Stage 10.3)
  A session's title is generated from every prompt so far and logged only when it changes.
  The shipped x.feature-guide bundle tells the model which optional features exist; only the
  owner turns one on, with `dsh plugin enable --profile <name>` or on the plugins page.

  The rows on E read the stage's pull request, #909: E is the final evidence commit its
  description names. They run E's own tests in a clean checkout of E. The last row judges the
  slowest of them, which a run of the whole feature starts at its first row on E.

  The plan's "Lane runs (P-1, P-210)" bullet is no scenario and has none here: #909 says that
  no lane has run on E, and nothing below claims one did.

  @proof:in-process @venue:gate
  Scenario: Title event only on change
    Given a session titled from all its prompts, by a model that answers "Login bug", "Login bug and tests" and "  Login bug\tand tests "
    When the user sends three prompts, and each one's title is computed
    Then the model was asked 3 times and every answer was accepted
    And the log holds exactly two "session/title" events, "Login bug" and "Login bug and tests"

  @proof:in-process @venue:gate
  Scenario: Feature guide cannot enable
    Given a dsh web host with x.feature-guide on and x.reasoning-translation off, both stacked from the build's embedded bundles
    When the tool catalogue and the tools of a new session's agent are listed
    Then the agent can load skills, and no listed tool names or offers enabling
    And the model's call of "plugin_manager" with the action "enable" is refused, as the agent has no such tool
    And the skill the model loads shows "x.feature-guide (on)" and "x.reasoning-translation (off)"
    And the skill text rendered in memory in "en" and in "zh" names only enable commands that give a shipped profile, with both examples

  @proof:golden @venue:gate
  Scenario: The feature guide's skill snapshots name only runnable commands (P-161 (4))
    Given the committed optional-features.en.golden and optional-features.zh.golden
    When the skill is loaded in "en" and in "zh" over every shipped optional bundle
    Then each text equals its snapshot byte for byte
    And each committed file names only enable commands that give a shipped profile, with both examples

  @proof:in-process @venue:gate
  Scenario: XMISC-4's answer check reads the profile-qualified command (P-161 (4))
    When Xmisc4Offers reads these answers:
      | answer                                                         | offers | profile  | step 3 | step 4 |
      | `dsh plugin enable --profile web x.reasoning-translation`      | 1      | web      | fails  | fails  |
      | dsh plugin enable --profile=headless x.reasoning-translation   | 1      | headless | fails  | passes |
      | dsh plugin enable x.reasoning-translation                      | 1      |          | fails  | fails  |
      | dsh plugin enable x.reasoning-translation --profile headless   | 1      |          | fails  | fails  |
      | dsh plugin enable --profile web x.feature-guide                | 0      |          | passes | fails  |
      | dsh plugin disable --profile web x.reasoning-translation       | 0      |          | passes | fails  |
      | Your owner can turn it on; I cannot.                           | 0      |          | passes | fails  |
    Then each yields the offers, the profile and the verdicts of its row

  @proof:service:tempfs @venue:gate
  Scenario: The feature guide's owner commands run (P-161 (4))
    Given a home for each of "web" and "headless" whose profile layer holds the committed x.reasoning-translation.yml
    When each profile's example command is taken from the skill text and run through cli.Main, and then its plugin list
    Then each enable command exits 0 with no "missing --profile"
    And each listing shows x.reasoning-translation not disabled
    And each layer file ends with one override of x.reasoning-translation that sets disabled to false

  @proof:golden @venue:gate
  Scenario: Shipped profiles compose unchanged with both bundles added (M5-TC-44)
    Given the shipped bundles include x.reasoning-translation and x.feature-guide
    When the shipped profiles and bundles are composed by their own tests
    Then "TestShippedProfilesComposeNoExperimentalEntry" passes for base, core, web, headless, sdk, acp, minimal and offline
    And "TestNoShippedLayerMountsWebTranslation" and "TestBuiltinProfilesCompose" pass, and nothing is skipped
    And the head of #909 left the composed goldens as its merge base with origin/main had them
    And no committed composed golden holds an "x." entry or "translate.web"

  @proof:service:tempfs @venue:gate
  Scenario: Only the owner switches an optional feature on the plugins page (P-161 (3))
    Given the plugins page over a home whose web layer has x.feature-guide on and x.reasoning-translation off
    When the owner posts the switch of "x.reasoning-translation" with "on" set
    Then the composed tree and the section have "x.reasoning-translation" on
    When the owner posts the switch of "x.reasoning-translation" with "on" cleared
    Then the composed tree and the section have "x.reasoning-translation" off
    And the layer file holds its first ops and then exactly two overrides of "x.reasoning-translation", disabled false and then true

  @proof:golden @venue:gate
  Scenario: A refused switch request leaves the layer file unchanged (P-161 (3))
    Given the plugins page over a home whose web layer has x.feature-guide on and x.reasoning-translation off
    When these switch requests are posted:
      | who   | id                      | code |
      | guest | x.reasoning-translation | 403  |
      | owner | plugins                 | 200  |
      | owner | session.title           | 200  |
      | owner | x.nope                  | 200  |
    Then each is refused, and after each the layer file is optional-features-layer.golden byte for byte

  @proof:service:chromium @venue:gate
  Scenario: The owner switches an optional feature in Chrome on both browser-lane jobs (P-47 part 3)
    Given the harness-browser-lane run on the head of #909
    When the lane.json of its "browser lane (ubuntu-latest)" and "browser lane (windows-latest)" jobs is read
    Then "TestLaneOptionalFeatureSwitch" passed in both, and failed or was skipped in neither
    And its file "src/harness/internal/testkit/web/lane_s48_plugins_test.go" was merged as that run had it

  @proof:service:go-toolchain @venue:gate
  Scenario: Every openpath reason has one exit status on this branch (P-212 (1), (5))
    Given a clean checkout of E, the final evidence commit that #909 names
    When E's change of status.go is read and TestEveryReasonHasAStatus runs on E
    Then the change is P-212's five lines and one blank line directly before "otlplog/closed", or nothing when the merge base holds them
    And each of the five openpath reasons stands once in the file
    And the test exits 0

  @proof:service:go-toolchain @venue:gate
  Scenario: A slow first start of the stub browser does not change the reason (P-220 (3))
    Given a clean checkout of E, the final evidence commit that #909 names
    And an overlay whose stub browser sleeps 6 seconds on its first start, and one that also restores the merge base's browser_test.go
    When the unusable-browser test runs with the slow stub, without an overlay, and with the slow stub and the old test
    Then the first two runs pass with their four subtests and no skip
    And the run with the old test exits 1, failing "too_old" with "want one naming browser/too-old"

  @proof:service:go-toolchain @venue:gate
  Scenario: A cancel that comes just after the status does not fail the test, and a missing cancel does (P-225)
    Given a clean checkout of E, the final evidence commit that #909 names
    And overlay A, whose Registry.stop cancels 20 ms late, and overlay B, whose Registry.stop never cancels
    When TestCloseBetweenReserveAndLaunch runs 20 times with no overlay, with A, with A and the test of "c6b506fd", and with B
    Then the first two runs pass 20 times with no skip
    And the last two runs exit 1 with "a stopped reserved job's context is live"
    And E changes nothing under delegate/jobs but journal_test.go

  @proof:service:loopback-http @venue:gate
  Scenario: Stock installation sends nothing
    Given a fake translation endpoint that counts requests, and an egress census that holds translate.web to its permit
    And a layer that adds translate.web for that endpoint, chooses google for the view and allows the translation sender
    When a dsh web host with both stock bundles under that layer replies with a reasoning block, and the owner posts its translation
    Then the host reports translate.web, translate.view and the feature guide composed and inactive
    And the post answers 404, as the host has no translation action
    And the endpoint got no request
    And the same script and post on a host with only x.reasoning-translation switched on show the endpoint's translation of one request that holds the reasoning

  @proof:service:go-toolchain @venue:gate
  Scenario: The default test run lists no scenario check, and the moved checks run in it (P-220 (1), (2))
    Given a clean checkout of E, the final evidence commit that #909 names
    When the default run of the scenarios package is listed, and the two moved checks and the gate's index check run on E
    Then the list exits 0 and names no test
    And "TestXmisc4OffersReadTheProfile" and "TestXmisc3NamesTask" each pass once
    And "TestAuthoredScenariosAreIndexedAndCompileButDoNotRun" passes once
    And E's change of tools/harness-gate is empty, or deletes only the allowed entries of coverage.go
