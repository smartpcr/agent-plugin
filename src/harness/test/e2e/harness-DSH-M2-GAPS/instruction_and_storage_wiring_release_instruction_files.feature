@story-harness:DSH-M2-GAPS @phase-instruction-and-storage-wiring @stage-release-instruction-files @setup-inline
Feature: Release instruction files
  A dsh built with no tags mounts context.instructions through the standard
  preset, so AGENTS.md reaches the model and an edit is seen by the next turn;
  the core composition carries session.views and the C-3 members; llm.deepseek
  is a release catalogue item a layer inserts, and no shipped profile mounts a
  model route (INV-G1).

  Scenario: catalogue lists the new release items
    Given this stage's tree with no build tags
    When TestCatalogListsComponentsByName compares the release catalogue with catalog.golden
    Then catalog.golden has exactly one row each for:
      | context.instructions |
      | session.views        |
      | llm.replay           |
      | llm.deepseek         |
    And the release catalogue printed in-process equals catalog.golden
    And the catalogue golden test passes with no build tags

  Scenario: release dsh sends instruction files and sees edits
    Given a release dsh built with no tags
    And a temp workdir whose AGENTS.md holds "T1: always answer in haiku."
    And an llm.replay layer of 1 scripted reply whose requests dir is a temp dir
    When release dsh headless --json runs one turn "hello" in the workdir
    And AGENTS.md is rewritten to "T2: answer in prose, at length." and release dsh headless resumes the run's session with a turn "again"
    Then both headless processes exit 0
    And requests/000.json contains an instructions block with "T1: always answer in haiku."
    And the resumed turn's request contains an instructions block with "T2: answer in prose, at length."
    And the resumed turn's newest instructions block follows its "again" message and does not contain "T1: always answer in haiku."
    And the standard preset revision was usable
    And the same-process release test "TestReleaseLiveAgentSeesAnExternalInstructionEdit" passes with no build tags, asserting requests/000.json holds T1 and requests/001.json holds T2

  Scenario: no AGENTS.md means no instructions block
    Given a release dsh built with no tags
    And a temp workdir with no instruction file and empty user chain homes
    And an llm.replay layer of 1 scripted reply whose requests dir is a temp dir
    When release dsh headless --json runs one turn "hello" in the workdir
    Then the headless process exits 0
    And requests/000.json has no instructions block
    And the run/result line names a session

  Scenario: C-3 members mount in a release headless boot
    Given the release catalogue plus the keyless fake-route item and a probe of session.views
    When boot.Process launches the launchable headless profile on a temp home
    Then the run reaches ready
    And the composed tree mounts, none disabled:
      | session.views   |
      | session.workdir |
      | fs.local        |
      | fs.ops          |
      | sandbox.policy  |
    And session.views resolves from the probe item's context
    And the run stops with status 0

  Scenario: core composition carries the C-3 members
    Given profile.Definitions has a core composition that profile.Lookup does not launch
    When the core definition's bundles are composed statically against the release catalogue
    Then the core composition names:
      | session.views        |
      | session.workdir      |
      | fs.local             |
      | fs.ops               |
      | sandbox.policy       |
      | context.instructions |
    And profile.Coverage passes for the release catalogue
    And no item is both mounted by core and listed in optional.yml

  Scenario: llm.deepseek answers through a layer only
    Given a release dsh built with no tags
    And a loopback Anthropic Messages server scripted with the reply "pong"
    And a random test key stored under "secret://dshtest/deepseek-key" in the run home's human.secrets store
    When a layer inserts llm.deepseek with baseURL the loopback URL and key "secret://dshtest/deepseek-key" and headless runs one turn "ping"
    Then the headless process exits 0
    And the loopback server received exactly one "POST /v1/messages" carrying the test key
    And the run returned the scripted text "pong"
    And the run's output does not show the test key
    And with no layer no shipped profile's composed tree has an "llm.deepseek" entry

  Scenario: default profiles still mount no model route
    Given every shipped profile and preset
    When they are resolved against the release catalogue
    Then none mounts or names as a preset child:
      | llm.replay      |
      | llm.claude-code |
      | llm.deepseek    |
