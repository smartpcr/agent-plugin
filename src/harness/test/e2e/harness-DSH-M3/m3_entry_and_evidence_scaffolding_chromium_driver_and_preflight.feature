@story-harness:DSH-M3 @phase-m3-entry-and-evidence-scaffolding @stage-chromium-driver-and-preflight @setup-inline
Feature: Chromium driver and preflight
  The browser test kit resolves, version-checks and starts a headless Chromium
  before any browser-lane test; a missing, too old or hanging browser fails the
  run and never skips it, and chromedp stays out of the dsh product (M3-C-5, M3-C-15).

  Scenario: Missing browser fails, never skips
    Given a lookup function that finds no binary
    And "DSH_BROWSER" is unset
    When browser.Require runs inside a recorded testing.TB fake
    Then the fake records exactly one Fatal naming "browser/unavailable"
    And the fake records no Skip call
    And Require did not return

  Scenario: Version floor and start timeout
    Given the stub browser binary built from "./internal/testkit/browser/testdata/stubbrowser"
    And the stub prints a major version one below the pin
    When browser.Preflight runs on the stub
    Then the preflight fails with "browser/too-old"
    And the preflight info names the stub at one major below the pin from "DSH_BROWSER"
    Given the stub prints the pinned major version but hangs on start
    When browser.Preflight runs on the stub
    Then the preflight fails with "browser/start-timeout"
    And the preflight returned within 11 seconds

  Scenario: chromedp stays out of the product
    Given the repository tree of the harness module
    When the archtest rule 9 check runs over "go list -deps ./cmd/dsh"
    Then the product dependency list has no "github.com/chromedp" entry
    And rule 9 reports no violation for the product
    And across the module only "internal/testkit/browser" imports chromedp
    When the archtest rule 9 check runs over the seeded fixture "internal/archtest/testdata/chromedp"
    Then rule 9 reports that "internal/ui" imports chromedp
    And rule 9 reports that "cmd/dsh" depends on chromedp through "internal/ui"
    And rule 9 reports no violation naming "internal/testkit/browser"
