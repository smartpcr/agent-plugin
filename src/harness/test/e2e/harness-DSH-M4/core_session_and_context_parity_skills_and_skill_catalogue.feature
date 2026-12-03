@story-harness:DSH-M4 @phase-core-session-and-context-parity @stage-skills-and-skill-catalogue @setup-inline
Feature: Skills and Skill Catalogue
  Stage 2.8 (DH-S-25): the skill registry merges every source class with
  project precedence, the web host serves skill completions from that
  catalogue, and the model loads a skill body through the skill tool.

  # proof: service:tempfs -- t.TempDir() skill directories read through the
  # real filesystem seam (world/fs/local) by skill.filesystem.
  Scenario: Project skill overrides user and binary skill
    Given a temp project and user directory each holding skill "review" and a binary skill "review"
    When the catalogue is built
    Then one "review" entry is listed with source "project"
    And the user and binary "review" skills are reported shadowed by "project"
    And loading "review" for the model reads the project body

  # proof: service:dsh-process -- the dsh built from this checkout, `dsh web`
  # on loopback, driven by a plain loopback HTTP client signed in as owner.
  Scenario: Skill completion served by the web host
    Given dsh web on a temp home with two project skills "review" and "lint"
    When the browser API requests "completions/skill?q=re"
    Then the response lists the matching skill "review" with its source "project"
    And the response does not offer "lint"

  # proof: in-process -- an in-memory catalogue, a scripted model.
  Scenario: Model loads a skill by tool
    Given a scripted model that calls the skill tool for "review"
    When the turn runs
    Then the skill body enters the next request once
    And the skill body is not in the first request
    And the tool result names the source "project"
