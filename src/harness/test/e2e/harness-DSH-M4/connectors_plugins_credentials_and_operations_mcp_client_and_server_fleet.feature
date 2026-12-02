@story-harness:DSH-M4 @phase-connectors-plugins-credentials-and-operations @stage-mcp-client-and-server-fleet @setup-inline
Feature: MCP client and server fleet
  The fleet runs configured MCP servers, the bridge publishes their tools to the
  tool service as mcp__<server>__<tool>, and every model call to one of them takes
  the guarded tool pipeline. The stub server is service:stub-mcp from testkit,
  built and started by the test.

  # TC-18, proof: service:stub-mcp over stdio
  Scenario: MCP tool call passes the pipeline
    Given the stub MCP server is started over stdio by the test
    And the bridge publishes its tools behind an approver that allows each ask once
    When the model calls "mcp__stub__echo" with text "hello"
    Then the call is logged once through the tool service
    And the approval was asked once and applied "allowed-once"
    And the result "hello" reaches the model
    And a second call to "mcp__stub__echo" asks for approval again

  # proof: service:stub-mcp over stdio, crash mode flag
  Scenario: Crashed server restarted within budget
    Given the stub MCP server over stdio exits on its second call and has a restart budget of 1
    When the model calls "mcp__stub__echo" three times
    Then call 1 returns "one"
    And call 2 fails "mcp/server-restarted"
    And the fleet restarted the server once
    And call 3 fails "mcp/connection-closed"
    And the fleet entry "stub" is marked "failed"
    And the tools of "stub" are withdrawn

  # proof: in-process
  Scenario: Large tool set disclosed on demand
    Given a stub MCP server exposing 300 tools connected in-process through the bridge
    And the tool service also holds the disclosure tool and a pinned tool "pinned_b"
    When the first request is built
    Then only "tool_search" and "pinned_b" are declared
    And 301 MCP tools are held back undisclosed
    When the model calls the disclosure tool for "mcp__stub__tool_042"
    Then the current request still does not declare "mcp__stub__tool_042"
    And the next request declares "mcp__stub__tool_042", "tool_search" and "pinned_b"
