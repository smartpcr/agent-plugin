@story-harness:DSH-M2-GAPS @phase-model-routes-and-replay @stage-claude-code-release-route @setup-inline
Feature: Claude Code release route
  A dsh built with no build tags carries the llm.claude-code catalogue item
  (DH-D-LLM-12, K1): a configuration layer inserts it and cli.headless's route
  config selects it. No shipped profile or preset mounts it, the only helper kind
  a release item may run unconfined is claude-code, and the claudecode library
  tests now drive the testkit/claudestandin stand-in client.

  Scenario: release catalogue lists the route
    Given a tree with the claude-code release route stage applied
    When TestCatalogListsComponentsByName runs against catalog.golden with no build tags
    Then the golden contains exactly one "llm.claude-code" row and no "llm.testkit-claude-code" row
    And the release catalogue printed in-process equals the golden
    And the catalogue test passes

  Scenario: a release dsh answers a turn on the route
    Given a dsh built with no tags and claude-standin built with "-tags e2e"
    When dsh headless --json "say ready" runs with the selection layer for route "claude-code"
    Then the process exits 0
    And the last stdout line is a run/result with a session id
    And stdout carries the fixture's assistant text "Hello there."
    And the stand-in recorded the run
    And the session exported from the home's dsh.db has a request header naming route "claude-code"
    And the exported session selects route "claude-code" with the layer's model

  Scenario: selection is the cli.headless route config, not a flag
    Given a dsh built with no tags and claude-standin built with "-tags e2e"
    When dsh headless --json "say ready" runs with the selection layer for route "no-such-route"
    Then the process exits non-zero
    And the output names the unknown route "no-such-route"
    And the stand-in was never started
    And headless.Parse of "--model x" returns a cli/usage error naming "--model"

  Scenario: only claude-code runs unconfined
    Given the release catalogue
    When the resolver-enumeration collects every compiled-in UnconfinedHelpers key of the release dsh
    Then the only release file setting UnconfinedHelpers is "internal/world/fs/ops/helper.go"
    And the only release caller of ops.HelperResolver is the llm.claude-code item
    And the set of compiled-in unconfined helper kinds equals "claude-code"
    And a release resolver refuses every other helper kind unconfined
    And a release resolver lets "claude-code" run unconfined with full access

  Scenario: default profiles send nothing off the machine
    Given the embedded bundles and presets
    When every shipped profile and preset is resolved against the release catalogue
    Then none mounts "llm.claude-code"
    And no shipped bundle names "llm.claude-code"
    And optional.yml has a row for "llm.claude-code"
    And profile.Coverage passes for the release catalogue

  Scenario: claudecode tests unchanged in behaviour
    Given the claudecode package tests now drive testkit/claudestandin
    And the claudecode fixtures match the pre-stage golden "testdata/claude_code_release_route_fixtures.sha256"
    When go test runs ./internal/llm/provider/claudecode/... under race and shuffle
    Then the run exits 0
    And every pre-existing claudecode test passes
      | TestArgs                              |
      | TestClassify                          |
      | TestClaudeCodeCancelStopsTheTree      |
      | TestClaudeCodeFailureMapping          |
      | TestClaudeCodeNoAmbientCredential     |
      | TestClaudeCodeRefusedBeforeInput      |
      | TestClaudeCodeRoute                   |
      | TestClaudeCodeSettlesOnce             |
      | TestClaudeCodeStartsUnderAHelperPlan  |
      | TestClaudeCodeStreamMapping           |
      | TestMapperChunks                      |
      | TestMapperFinishes                    |
      | TestMapperInit                        |
