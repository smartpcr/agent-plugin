@story-harness:DSH-M5 @phase-browser-use-computer-use-and-voice @stage-cdp-browser-provider @setup-inline
Feature: CDP Browser Provider
  Stage 6.2 (DH-D-XCUA-2, C204): x.browser.cdp drives the installed stable
  Chrome over an inherited debugging pipe, never a port, on a private profile
  per session. Every scenario starts the real Chrome (service:chromium) that
  browser.Require finds: DSH_BROWSER, else the machine's installed one. A
  machine without it fails; nothing skips. The last three scenarios run the dsh
  built from this checkout, with a scripted model and a fixture site on
  loopback, so the model's calls take the whole way through the tools.

  Scenario: Real Chrome passes conformance on Windows
    Given the browser lane's Chrome, found by browser.Require
    And the conformance fixture site served on loopback
    When the conformance suite runs against x/browsercdp
    Then every case passes
    And every Chrome the cases started ran on a debugging pipe, with no TCP port listening
    And the same check finds the port of a Chrome started with a debugging port
    And no Chrome and no profile of the suite is left

  Scenario: Host kill leaves no Chrome
    Given the browser lane's Chrome, found by browser.Require
    And a site with a plain page
    And a dsh session whose model opened that page in a CDP browser
    And that Chrome runs on a debugging pipe, with no TCP port listening
    When the host process alone is killed
    Then the killed host's profile is still on disk
    When dsh starts again on the same home
    Then the sweep removes the killed host's profile
    And no Chrome process from that profile remains

  Scenario: Restart ends a Chrome that outlived its host
    Given the browser lane's Chrome, found by browser.Require
    And a site with a plain page
    And a dsh session whose model opened that page in a CDP browser
    And that Chrome runs on a debugging pipe, with no TCP port listening
    When the host process alone is killed
    Then the killed host's profile is still on disk
    And no Chrome process from that profile remains
    When a Chrome without a debugging pipe starts on that profile as its recorded owner
    Then that Chrome is still running
    When dsh starts again on the same home
    Then the sweep kills that Chrome
    And the sweep removes the killed host's profile
    And no Chrome process from that profile remains

  Scenario: Downloads denied
    Given the browser lane's Chrome, found by browser.Require
    And a site with a page that links a download
    And a dsh session with a CDP browser
    When the model opens that page and clicks the download link
    Then the model is told the click failed with "browser/download-refused"
    And the click had asked the site for the file
    And no file appears in the temp profile
    And the file is in neither the session's folder nor the user's download folder
    And the page still answers the model
