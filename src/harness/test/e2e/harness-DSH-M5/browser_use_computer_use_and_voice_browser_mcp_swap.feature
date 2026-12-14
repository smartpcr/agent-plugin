@story-harness:DSH-M5 @phase-browser-use-computer-use-and-voice @stage-browser-mcp-swap @setup-inline
Feature: Browser MCP Swap
  Stage 6.3 (DH-D-XCUA-3, C205, DH-T-XCUA-6): x.browser.mcp puts a Node browser
  server in the browser seam's one provider slot. The server here is the
  service:stub-mcp fixture (testkit/stubmcp), built by the test and started as
  a real stdio child with its Playwright-MCP-shaped browser recipe, in the
  playwright recipe's place. Its pages come from the stubmcp fixture site,
  served on a loopback test listener that the provider's egress routes every
  host to. No Node, browser, docker or network is used, and nothing skips.

  Scenario: Stub browser MCP passes conformance
    Given the stub browser MCP server built from testkit/stubmcp
    And the stubmcp fixture site served on a loopback listener
    And the swap provider with the "playwright" recipe running the stub browser MCP in the browser seam's slot
    When the conformance suite runs
    Then every case passes
    And every case ran on its own swap provider
    And the cases run include "navigate", "guard-redirect", "guard-submission", "credential-field" and "download"
    And no stub browser MCP server is left running

  Scenario: Guard proxy blocks an ungranted origin
    Given the stub browser MCP server built from testkit/stubmcp
    And the stubmcp fixture site served on a loopback listener
    And the sharing gate opts in only "http://a.example" to web-fetch, so "http://b.example" holds no grant
    And the swap provider with the "playwright" recipe running the stub browser MCP in the browser seam's slot
    When the server is asked to open "http://b.example/"
    Then the open is refused with "browser/navigation-refused" naming the web-fetch sharing permit
    And the guard proxy asked the sharing gate for "http://b.example"
    And "b.example" received no request
    When the server is asked to open "http://a.example/"
    Then the session's tab shows "http://a.example/"
    And "a.example" received a request
    When the model clicks the page's link to "http://b.example/"
    Then the open is refused with "browser/navigation-refused" naming the web-fetch sharing permit
    And "b.example" received no request
    And the session's tab shows "http://a.example/"
