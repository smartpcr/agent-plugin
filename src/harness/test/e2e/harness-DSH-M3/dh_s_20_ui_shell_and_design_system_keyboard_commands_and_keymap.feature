@story-harness:DSH-M3 @phase-dh-s-20-ui-shell-and-design-system @stage-keyboard-commands-and-keymap @setup-compose
Feature: Keyboard commands and keymap
  Stage 3.8 of DH-S-20: the command registry and per-principal keymap of ui.keys
  (C71, DH-D-UICORE-6). Rebindings are made in-process through the registry and
  through the keys.rebind form action served by a real host.web route table; the
  shell page is rendered in-process with ui.keys loaded on a cordis tree over
  ui.prefs, and its #ui-keys is compared with the committed
  internal/ui/keys/testdata/keys.golden. No service, no browser, no docker.

  # TC-09a [proof: in-process; deps: none]
  Scenario Outline: Conflicting chord refused
    Given commands "nav.focus" on "Ctrl+K" in scope "global" and "composer.send" on "Ctrl+Enter" in scope "<send scope>"
    When "composer.send" is rebound to "Ctrl+K"
    Then the rebinding is <outcome>
    And the rebinding form over HTTP answers <status>
    And "composer.send" is on "<send chord>" and "nav.focus" is on "Ctrl+K"

    Examples:
      | send scope | outcome                    | status                      | send chord |
      | global     | refused naming "nav.focus" | 409 naming "nav.focus"      | Ctrl+Enter |
      | composer   | accepted                   | 204                         | Ctrl+K     |

  # TC-08g [proof: golden; deps: committed internal/ui/keys/testdata/keys.golden]
  Scenario: Keymap JSON pinned
    Given the default registry loaded as ui.keys in a shell
    When the shell renders "#ui-keys"
    Then the JSON equals "keys.golden"
    And a rebinding of "nav.focus" to "Ctrl+J" redraws only the owner's "#ui-keys"
