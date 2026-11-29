@story-harness:DSH-M2-GAPS @phase-scenario-inputs-and-dispatch @stage-s17-dispatch-job-and-inputs @setup-inline
Feature: S17 dispatch job and inputs
  The s17 job of .github/workflows/harness-scenarios.yml runs only on a
  workflow_dispatch of DH-S-17, on the self-hosted signed-in WSL runner, with no
  model key; it loads the committed s17.env through "harness-gate inputs
  --github-env" before any reader, and every committed workflow lints clean.

  Scenario: job equals the golden and is keyless and self-hosted
    Given the committed workflow "harness-scenarios.yml" and the golden "testdata/s17_job.golden"
    When the s17 job block is extracted and "TestS17JobIsKeylessAndSelfHosted" runs
    Then the s17 job block equals the golden byte for byte
    And the s17 job runs-on is "[self-hosted, linux, dsh-e1, dsh-signed-in-claude, dsh-signed-in-copilot]"
    And no model key name or secret reference appears in the s17 job
    And the unit test "TestS17JobIsKeylessAndSelfHosted" passed

  Scenario: job is dispatch-only
    Given the parsed workflow "harness-scenarios.yml"
    When the s17 job's if is evaluated against push, pull_request, schedule and workflow_dispatch events
    Then only workflow_dispatch with inputs.stage "DH-S-17" can run the s17 job
    And the workflow is triggered by workflow_dispatch and schedule only
    And the unit test "TestS17JobIsDispatchOnly" passed

  Scenario: embedded run scripts parse
    Given every bash or sh run script in ".github/workflows/*.yml"
    When each script is parsed with the pinned mvdan.cc/sh/v3 syntax parser
    Then every committed script parses with zero errors
    And the fixture "unterminated-if.yml" fails with one finding naming "unterminated-if.yml: job check, step Broken script"
    And the unit test "TestWorkflowsLint" passed

  Scenario: workflows lint
    Given every file under ".github/workflows/" and ".github/actionlint.yaml"
    When the actionlint library lints each workflow
    Then actionlint reports zero errors on the committed workflows
    And the fixture "unknown-label.yml" is reported with a "runner-label" error
    And the fixture "bad-needs.yml" is reported with a "job-needs" error
    And the unit test "TestWorkflowsLint" passed

  Scenario: inputs load before the first reader
    Given the s17 job and "tools/harness-gate/inputs/s17.env"
    When the job steps and the names the preflight and DH-S-17 tests need are derived
    Then the inputs step precedes both preflights and "harness-gate scenarios"
    And every needed name is in s17.env with no extras
    And the unit test "TestS17InputsLoadBeforeFirstReader" passed

  Scenario: input values match their readers
    Given "tools/harness-gate/inputs/s17.env" and the files under "tools/harness-gate/inputs/s17/"
    When the layer values are decoded with the real layer decoder
    Then every layer-text value decodes to at least one layer item
    And "DSH_SCENARIO_SDK1_LAYER" names an existing committed file under "tools/harness-gate/inputs/s17/" that decodes
    And a fixture giving the SDK1 layer path to the layer-text reader "DSH_SCENARIO_PREFLIGHT_LAYER" fails to decode
    And the unit test "TestS17InputsValueShapes" passed

  Scenario: GitHub env writer keeps runner overrides
    Given a decoded "tools/harness-gate/inputs/s17.env" and an environment where "DSH_SCENARIO_CLAUDE_CODE_MODEL" is already set
    When "harness-gate inputs --github-env" writes to a temp GITHUB_ENV file
    Then every other name appears as NAME<<DELIM with a delimiter absent from its value
    And the preset name "DSH_SCENARIO_CLAUDE_CODE_MODEL" is skipped
    And "kept from the runner: DSH_SCENARIO_CLAUDE_CODE_MODEL" is logged
    And the unit test "TestInputsGitHubEnvKeepsRunnerOverrides" passed
