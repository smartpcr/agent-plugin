@story-harness:DSH-M4 @phase-jobs-terminals-and-execution-worlds @stage-tool-endpoint-and-tool-command-line @setup-inline
Feature: Tool endpoint and tool command line
  A script run by a shell tool calls tools back through the dsh binary's own
  `dsh tool` command line and the host's tool endpoint. Each hosting call mints
  a token that dies with that call and is never persisted. The preset's
  script-calling switch (program.mode) adds a stable prompt contract.

  Scenarios 1-3 run this checkout's real dsh (testhook build: shell tools)
  `dsh headless --replay` on a temp home, with a layer that adds program.mode
  to the standard preset. The plan's `read_file` / `path` is the standard
  preset's file reader, `read` / `file_path`.

  @TC-10
  Scenario: Script calls a tool through its own binary
    Given dsh headless on a temp home whose shell tool runs `dsh tool call read --arg file_path=a.txt` then `dsh tool list`
    When the turn runs
    Then the dsh run exits 0
    And exactly one endpoint call is logged, for tool "read" with outcome "ok"
    And the script received the contents of "a.txt" from the read call with exit status 0
    And `dsh tool list` exited 0 listing the preset's tools "read", "glob", "grep" and the shell tool

  Scenario: Token dies with its hosting call
    Given dsh headless on a temp home whose first shell call leaks its call token to a file and whose second shell call runs a second dsh process with that token
    When the turn runs
    Then the dsh run exits 0
    And the leaked endpoint is a socket under the run's private runtime directory
    And the second hosting call had a token of its own, different from the leaked one
    And the endpoint answered the second process with outcome "token-rejected"
    And the second process exited with the documented `dsh tool` status for a revoked token, 4

  @INV-2
  Scenario: Token never persisted
    Given dsh headless on a temp home whose shell tool makes ten endpoint calls, one per hosting call, with every token captured in memory
    When the turn runs
    Then the dsh run exits 0
    And ten endpoint calls are logged, each with outcome "ok"
    And ten distinct tokens were captured
    And no table row of the closed home's database holds a captured token
    And no file of the home, its logs or the run's output holds a captured token

  Scenario: Script-calling prompt contract stable
    Given the "script" preset switch on: program.mode mounted over the real tool registry, prompt and endpoint with the contract's bounds
    When the prompt section is generated
    Then the section equals the committed "testdata/program/contract.golden"
    And the section does not contain "run_in_background"
