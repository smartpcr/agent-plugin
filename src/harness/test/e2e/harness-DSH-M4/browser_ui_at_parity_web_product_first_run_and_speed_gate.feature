@story-harness:DSH-M4 @phase-browser-ui-at-parity @stage-web-product-first-run-and-speed-gate @setup-inline
Feature: Web product first run and shell stability
  dsh web on an empty home sends the owner to first run; once a provider and
  its key are saved through the first-run form, with model requests switched
  on in Data sharing, / serves the chat and keeps serving it after a restart
  on the same home (TC-34). The product shell's HTML and its
  Content-Security-Policy header equal the goldens the stage committed under
  internal/testkit/scenarios/testdata/webapp (TC-35), and in Chromium the
  shell loads and first run completes with no CSP violation (TC-35 browser
  half). A failed browser preflight fails the scenario, never skips it.

  Scenario: First-run redirects on an empty home
    Given an empty temp home for dsh web built from this checkout
    When dsh web starts on it, the owner signs in over loopback and requests "/"
    And the owner chooses provider "llm.openai-chat" with model "m-1" through first run
    Then "/" on the empty home answered 303 to "/setup"
    And "/setup" served the first-run form with model requests off
    And a save while model requests were off was refused naming Data sharing, and "/" still redirected
    And the first-run save with model requests on redirected to "/"
    And "/" then served the chat without the first-run notice, and "/setup" redirected to "/"
    And the home's "web" profile layer names "llm.openai-chat" with a secret reference, not the key
    And after dsh web restarted on the same home "/" still served the chat
    And no answer and no file of the home carries the key

  Scenario: Shell HTML and CSP header stable
    Given the shell goldens committed under "internal/testkit/scenarios/testdata/webapp"
    When dsh web as shipped renders "/setup" and, after "set up later", "/" in English on an empty home
    Then the "/setup" HTML equals the golden "shell-setup-en.html.golden"
    And the "/" HTML equals the golden "shell-home-en.html.golden"
    And both pages carry the same Content-Security-Policy header, equal to the golden "shell-csp.golden"
    And the policy denies by default and allows no inline or remote script

  Scenario: CSP-violation-free load in Chromium
    Given Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight
    When the built dsh web on an empty home is opened in it and first run saves provider "llm.openai-chat"
    Then the sign-in landed on first run
    And the first-run save opened the shell
    And the General settings with the notify island and the About page loaded
    And the CSP recorder logged zero violations
    And the browser run tripped no tripwire
