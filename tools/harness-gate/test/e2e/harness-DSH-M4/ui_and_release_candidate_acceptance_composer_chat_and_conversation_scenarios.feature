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
  downloaded into the user cache.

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

  @proof:service:chromium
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

  # Firefox has no CDP input-method API, so the walk is the operator's command
  # (DSH_SCENARIO_LEXICAL1_FIREFOX_UI) driving an operating-system input method
  # in DSH_FIREFOX. With either unset the scenario fails naming it.
  @proof:service:firefox
  Scenario: Input methods in Firefox
    Given the release candidate installed by rc-preflight
    And the signed-in model route "claude-code" answers a one-turn request
    And the operator-installed Firefox with an input method
    When DH-E-LEXICAL-1 runs in Firefox with the input method
    Then the composed text lands once and nothing is sent while composing
    And the row records pass
