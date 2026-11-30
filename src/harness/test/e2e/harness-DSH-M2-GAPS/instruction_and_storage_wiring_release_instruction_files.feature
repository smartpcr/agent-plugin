@story-harness:DSH-M2-GAPS @phase-instruction-and-storage-wiring @stage-release-instruction-files @setup-inline
Feature: Release instruction files
  A dsh built with no tags mounts context.instructions through the standard
  preset, so AGENTS.md reaches the model and an edit is seen by the next turn;
  the core composition carries session.views and the C-3 members; llm.deepseek
  is a release catalogue item a layer inserts, and no shipped profile mounts a
  model route (INV-G1).

  Scenario IDs follow e2e-scenarios.md (E2E-G6-01..08). E2E-G6-06 (standard
  preset gains context.instructions; pre-existing child issues pinned) is an
  in-process unit proof and is intentionally not in this suite: it is covered by
  TestReleaseStandardPresetChildren in internal/boot/builtin/release_instructions_test.go.
  E2E-G6-02's 'standard preset revision was usable' check is only a supporting
  assertion, not the E2E-G6-06 proof.

  @E2E-G6-01 @required @proof:golden
  Scenario: E2E-G6-01 catalogue lists the new release items
    Given this stage's tree with no build tags
    When TestCatalogListsComponentsByName compares the release catalogue with catalog.golden
    Then catalog.golden has exactly one row each for:
      | context.instructions |
      | session.views        |
      | llm.replay           |
      | llm.deepseek         |
    And the release catalogue printed in-process equals catalog.golden
    And the catalogue golden test passes with no build tags

  @E2E-G6-02 @required @proof:service:os-process
  Scenario: E2E-G6-02 release dsh sends instruction files and sees edits
    Given a release dsh built with no tags
    And a temp workdir whose AGENTS.md holds "T1: always answer in haiku."
    And an llm.replay layer of 2 scripted replies whose requests dir is a temp dir
    When one release dsh web process runs a standard-preset session in the workdir with the turn "hello"
    And AGENTS.md is rewritten to "T2: answer in prose, at length." and the same process runs the turn "again"
    Then the one dsh web process served both turns and wrote exactly two requests
    And requests/000.json contains an instructions block with "T1: always answer in haiku."
    And requests/001.json contains an instructions block with "T2: answer in prose, at length."
    And requests/001.json's newest instructions block follows its "again" message and does not contain "T1: always answer in haiku."
    And the standard preset revision was usable

  @E2E-G6-03 @required @proof:service:os-process
  Scenario: E2E-G6-03 no AGENTS.md means no instructions block
    Given a release dsh built with no tags
    And a temp workdir with no instruction file and empty user chain homes
    And an llm.replay layer of 1 scripted reply whose requests dir is a temp dir
    When release dsh headless --json runs one turn "hello" in the workdir
    Then the headless process exits 0
    And requests/000.json has no instructions block
    And the run/result line names a session

  @E2E-G6-04 @required @proof:in-process
  Scenario: E2E-G6-04 C-3 members mount in a release headless boot
    Given the release catalogue plus the keyless fake-route item and a probe of session.views
    When boot.Process launches the launchable headless profile on a temp home
    Then the run reaches ready
    And the composed tree mounts, none disabled:
      | session.views   |
      | session.workdir |
      | fs.local        |
      | fs.ops          |
      | sandbox.policy  |
      | session.title   |
    And session.views resolves from the probe item's context
    And the run stops with status 0

  @E2E-G6-05 @required @proof:in-process
  Scenario: E2E-G6-05 core composition carries the C-3 members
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

  @E2E-G6-07 @required @proof:service:loopback-http
  Scenario: E2E-G6-07 llm.deepseek answers through a layer only
    Given a release dsh built with no tags
    And a loopback Anthropic Messages server scripted with the reply "pong"
    And a random test key stored under "secret://dshtest/deepseek-key" in the run home's human.secrets store
    When a layer inserts llm.deepseek with baseURL the loopback URL and key "secret://dshtest/deepseek-key" and headless runs one turn "ping"
    Then the headless process exits 0
    And the loopback server received exactly one "POST /v1/messages" carrying the test key
    And the run returned the scripted text "pong"
    And the run's output does not show the test key
    And with no layer no shipped profile's composed tree has an "llm.deepseek" entry
    And the release human.secrets refuses an "env" backend as not built, so the file store is the only release backend

  @E2E-G6-08 @required @proof:in-process
  Scenario: E2E-G6-08 default profiles still mount no model route
    Given every shipped profile and preset
    When they are resolved against the release catalogue
    Then none mounts or names as a preset child:
      | llm.replay      |
      | llm.claude-code |
      | llm.deepseek    |
