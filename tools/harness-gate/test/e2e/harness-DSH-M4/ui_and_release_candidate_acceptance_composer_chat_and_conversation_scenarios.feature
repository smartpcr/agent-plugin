@story-harness:DSH-M4 @phase-ui-and-release-candidate-acceptance @stage-composer-chat-and-conversation-scenarios @setup-inline
Feature: Composer, chat and conversation scenarios (DH-S-48 steps 48.6 to 48.10)
  Implementation-plan Stage 10.3 runs the chat rows of DH-S-48 against the release
  candidate in the pinned Chromium with a signed-in model route, and walks the
  input-method half of DH-E-LEXICAL-1 in Firefox. Each row is the scenario test
  its //dsh:scenario marker names (src/harness/internal/testkit/scenarios), run
  with DSH_REQUIRE_SCENARIOS=<row> and DSH_BIN set to the candidate, so a row
  whose operator input is missing fails, never skips; the row records pass only
  when the scenario report says "passed".

  The candidate is the one "harness-gate rc-preflight" installed: dsh built from
  this checkout with the release ldflags, packed with its dsh_checksums.txt,
  served on loopback and verified, so DSH_BIN carries the dsh-rc.manifest the
  release-candidate preflight checks (acceptance.S48Probe). The model route is
  claude-code, checked with one tiny "claude -p" completion. The pinned
  Chromium is DSH_BROWSER, else the repository's pinned Chrome for Testing,
  its archive cached in the user cache and checked against its committed
  SHA-256 before every use.

  Until DH-S-48's entry is met (implementation-plan Stage 10.3, operator
  decision), every row of 48.6 to 48.10 is recorded not run: the two scenarios
  below run the real runner in process. The live Chromium and Firefox scenarios
  run only on their lab venue (DSH_E2E_S103_VENUE=chromium,firefox).

  Scenario: Chat rows are recorded not run until the entry
    Given a scratch evidence set whose DH-S-48 entry is not met
    When "harness-gate acceptance --stage DH-S-48" runs each step from 48.6 to 48.10 on lanes win and wsl
    Then each run exits 1, refused at the entry before any row starts
    And no scenario test was started and no row records "pass"
    And the committed DH-S-48 record reads "not run (entry refused)" for every Linux and Windows half of 48.6 to 48.10
    And it reads "not run (macos-return-stage)" for every Safari half of 48.6 to 48.10, and no such row reads "pass"

  Scenario: A missing lab input fails the row, never skips it
    Given a scratch evidence set that admits a scored DH-S-48 run
    And the candidate, the pinned Chrome, Firefox, the clean VM and the model route are withheld
    When "harness-gate acceptance --stage DH-S-48" runs each step from 48.6 to 48.10 on this host's lane
    Then each step selects exactly the chat rows of this host's lane
    And each step exits 1 and its record says "DH-S-48 stays open"
    And every row records "fail (preflight: <service>)" for the first withheld service it checks
    And each failure names its missing input
    And no scenario test was started and no row records "pass"

  # DSH_BIN alone: every check a row makes before release-candidate (the host, the
  # model route, the chromium preflight) is satisfied, so the candidate's is reached.
  # The Chrome is a stand-in script that answers the preflight's --version and
  # headless --dump-dom checks as the pinned Chrome for Testing would, so this
  # scenario downloads and starts no browser and needs no network.
  Scenario: A missing DSH_BIN fails every row at its release-candidate preflight
    Given a scratch evidence set that admits a scored DH-S-48 run
    And a stand-in Chrome that identifies as the pin and a model route that answers are provided, DSH_RELEASE_TAG is set and DSH_BIN is not
    When "harness-gate acceptance --stage DH-S-48" runs each step from 48.6 to 48.10 on this host's lane
    Then each step selects exactly the chat rows of this host's lane
    And each step exits 1 and its record says "DH-S-48 stays open"
    And every row records "fail (preflight: release-candidate)" after passing every check before it
    And each failure names its missing input
    And no scenario test was started and no row records "pass"

  Scenario: The chat rows of this lane are steps 48.6 to 48.10
    When the DH-S-48 rows of this host's lane are selected for steps 48.6 to 48.10
    Then they are exactly these rows, each with its scenario test
      | scenario       | step  |
      | DH-E-UICHAT-1  | 48.6  |
      | DH-E-LEXICAL-1 | 48.6  |
      | DH-E-UICHAT-2  | 48.7  |
      | DH-E-UICHAT-3  | 48.7  |
      | DH-E-UICHAT-4  | 48.7  |
      | DH-E-UICONV-3  | 48.8  |
      | DH-E-UICONV-6  | 48.8  |
      | DH-E-JOBS-5    | 48.8  |
      | DH-E-BUNDLE-1  | 48.9  |
      | DH-E-BUNDLE-2  | 48.9  |
      | DH-E-VIEW-6    | 48.10 |
      | DH-E-LLM-5     | 48.10 |

  @proof:service:chromium @setup-lab-chat-chromium
  Scenario Outline: Chat scenarios pass with a real model
    Given the release candidate installed by rc-preflight
    And the signed-in model route "claude-code" answers a one-turn request
    And the pinned Chromium
    When <scenario> of step <step> runs in Chromium against the candidate
    Then the row records pass

    Examples:
      | scenario       | step  |
      | DH-E-UICHAT-1  | 48.6  |
      | DH-E-LEXICAL-1 | 48.6  |
      | DH-E-UICHAT-2  | 48.7  |
      | DH-E-UICHAT-3  | 48.7  |
      | DH-E-UICHAT-4  | 48.7  |
      | DH-E-UICONV-3  | 48.8  |
      | DH-E-UICONV-6  | 48.8  |
      | DH-E-JOBS-5    | 48.8  |
      | DH-E-BUNDLE-1  | 48.9  |
      | DH-E-BUNDLE-2  | 48.9  |
      | DH-E-VIEW-6    | 48.10 |
      | DH-E-LLM-5     | 48.10 |

  # The Firefox is DSH_FIREFOX, else the pinned Firefox 140.0.2 the suite
  # downloads into the user cache and checks against Mozilla's SHA-256 for the
  # release before every use. Firefox has no CDP input-method API, so
  # testdata/ccsdriver ("lexical1 -engine firefox", over Marionette) composes
  # through Gecko's test-only nsITextInputProcessor
  # (beginInputTransactionForTests), unless the operator sets
  # DSH_SCENARIO_LEXICAL1_FIREFOX_UI to their own command. A pass proves the
  # composer handles Gecko's composition events (compositionstart, update, end
  # and the confirming Enter); it does not prove an operating-system input
  # method such as Pinyin. That stays the DH-E-LEXICAL-1 item of the DH-S-48
  # Firefox checklist, walked by hand; this scenario does not replace it.
  @proof:service:firefox @setup-lab-chat-firefox
  Scenario: Input methods in Firefox
    Given the release candidate installed by rc-preflight
    And the signed-in model route "claude-code" answers a one-turn request
    And the pinned Firefox with Gecko's test input method
    When DH-E-LEXICAL-1 runs in Firefox with the input method
    Then the composed text lands once and nothing is sent while composing
    And the row records pass
