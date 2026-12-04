@story-harness:DSH-M4 @phase-platform-acceptance-on-real-systems @stage-platform-acceptance-preflight-and-environment-inventory @setup-inline
Feature: Platform acceptance preflight and environment inventory (DH-S-39)
  Every DH-S-39 row is preflighted for its host, credential and TEC-3 services
  before any scenario starts; a missing program fails the row, never skips it,
  and a macOS row is recorded with the excluded label and never run.

  Scenario: Every DH-S-39 row has a preflight
    Given the DH-S-39 scenario list from the committed acceptance index
    When the preflight table is checked
    Then each of the 44 scenarios maps to at least one preflight or to "none"
    And every macOS row maps to the excluded label "not run (macos-return-stage)"
    And the preflight table matches the committed golden "dhs39_preflight.golden"

  Scenario: Missing program fails, never skips
    Given a runner environment without "soffice" on its PATH
    When "DH-E-MEDIA-1" is selected on lane "wsl"
    Then its row records "fail (preflight: libreoffice)" and DH-S-39 stays open
    And the DH-S-39 runner records the same failure, starts no scenario and skips nothing
    And with a LibreOffice "soffice" on the PATH the same row passes its preflight and runs
