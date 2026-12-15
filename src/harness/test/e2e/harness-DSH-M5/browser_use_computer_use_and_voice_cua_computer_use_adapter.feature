@story-harness:DSH-M5 @phase-browser-use-computer-use-and-voice @stage-cua-computer-use-adapter @setup-inline
Feature: Cua computer-use adapter (x.computer.mcp)
  The Cua Driver adapter drives the computer seam through an external
  computer-use MCP server started over stdio. The driver here is the
  service:stub-mcp program built by the test, serving the cua-driver recipe.
  Its adapter is registered in the real computer.service seam and the model's
  calls run through the real tool pipeline, computer.tools, the approval
  service and its session grants. Approvals are answered by a scripted person
  on the "tui" channel.

  Scenario: Missing recipe tool named
    Given stubmcp serves the computer recipe without "screenshot" over stdio
    When the computer provider starts
    Then the computer status is "unavailable"
    And the status message names "screenshot"
    And the driver process was started, then stopped, and no tool was called on it
    And the model's computer_list_apps call fails with "computer/unavailable" naming "screenshot"

  Scenario: Window grant enforced
    Given stubmcp serves the full computer recipe over stdio
    And the operator allows the sensitive target "com.apple.Terminal"
    And the computer provider starts
    And the computer status is "available"
    And the model has listed the running apps
    And the person allows app "Notes" for the session when its windows are listed
    And the person allows app "Terminal" once when its windows are listed
    And the session holds a grant for app "Notes" only
    When the model clicks in app "Terminal"
    Then the call is refused with "approval/rejected" at the approval stage
    And an approval for app "com.apple.Terminal" was offered with a session choice
    And no click reached the driver
    And a click naming app "Notes" in the window of app "Terminal" is refused as "computer/stale-reference" before any approval
    And the model's click in app "Notes" runs on the grant with no approval asked
