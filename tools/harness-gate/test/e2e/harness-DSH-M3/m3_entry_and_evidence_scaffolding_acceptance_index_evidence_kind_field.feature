@story-harness:DSH-M3 @phase-m3-entry-and-evidence-scaffolding @stage-acceptance-index-evidence-kind-field @setup-inline
Feature: Acceptance index evidence kind field
  An acceptance index entry may state the kind of evidence that passes it
  (evidence: replay, real-model or no-model; harness:DSH-M3 tech-spec sec. 4.2).
  real-model needs a signed-in credential, replay and no-model need credential
  none (M3-C-6); an entry without the line is unstated, as every M1 and M2 entry
  is. The committed index lists every M3 scenario with its evidence kind.

  Scenario: Evidence key parsed and validated
    Given these in-memory index texts, each with one entry "DH-E-X-1" authored "DH-S-1" under "DH-S-2":
      | text            | lines                                  |
      | replay          | credential: none; evidence: replay     |
      | real-model-none | credential: none; evidence: real-model |
      | browser         | credential: none; evidence: browser    |
      | unstated        | credential: none                       |
    When acceptance parses each index text
    Then index text "replay" parses with evidence "replay"
    And index text "real-model-none" fails with an error naming line 7 and entry "DH-E-X-1"
    And the error of index text "real-model-none" mentions "evidence real-model needs a signed-in credential"
    And index text "browser" fails with an error naming line 7 and entry "DH-E-X-1"
    And the error of index text "browser" mentions "evidence \"browser\" is not one of replay, real-model, no-model"
    And index text "unstated" parses with an unstated evidence kind

  Scenario: Pre-M3 index still loads
    Given the committed pre-M3 fixture "testdata/index_m2.yaml" of the acceptance package
    When the parser loads the fixture
    Then the fixture parses without error
    And its listing equals the committed golden "testdata/index_m2.golden"
    And its built-through is "DH-S-11"
    And no entry of it states an evidence kind

  Scenario: Live index lists every M3 scenario
    Given the committed acceptance index "test/harness/acceptance-index.yaml"
    When the index test loads it through ReadIndex
    Then its built-through is "DH-S-11"
    And these harness:DSH-M3 scenarios each appear exactly once under their stage with their evidence:
      | scenario         | stage   | evidence   | section |
      | DH-E-STORAGE-1   | DH-S-19 | real-model | 4.2     |
      | DH-E-HUMAN-2     | DH-S-21 | real-model | 4.2     |
      | DH-E-BOOT-2      | DH-S-21 | no-model   | 4.2     |
      | DH-E-WEBAPP-5    | DH-S-22 | replay     | 4.2     |
      | DH-E-HOST-1      | DH-S-22 | no-model   | 4.2     |
      | DH-E-HOST-2      | DH-S-22 | no-model   | 4.2     |
      | DH-E-API-2       | DH-S-22 | no-model   | 4.2     |
      | DH-E-BOOT-1      | DH-S-22 | no-model   | 4.2     |
      | DH-E-API-1       | DH-S-22 | replay     | 4.2     |
      | DH-E-GOUISTACK-1 | DH-S-22 | replay     | 4.2     |
      | DH-E-GOUISTACK-2 | DH-S-22 | replay     | 4.2     |
      | DH-E-UICORE-1    | DH-S-22 | replay     | 4.2     |
      | DH-E-UICORE-2    | DH-S-22 | replay     | 4.2     |
      | DH-E-UICORE-3    | DH-S-22 | replay     | 4.2     |
      | DH-E-UIKIT-1     | DH-S-22 | replay     | 4.2     |
      | DH-E-UIKIT-2     | DH-S-22 | replay     | 4.2     |
      | DH-E-UICONV-1    | DH-S-22 | replay     | 4.2     |
      | DH-E-UICHAT-5    | DH-S-22 | replay     | 4.2     |
      | DH-E-HUMAN-1     | DH-S-22 | real-model | 4.2     |
      | DH-E-HUMAN-6     | DH-S-22 | real-model | 4.2     |
      | DH-E-HUMAN-7     | DH-S-22 | real-model | 4.2     |
      | DH-E-BUNDLE-3    | DH-S-22 | real-model | 4.2     |
      | DH-E-UIKIT-5     | DH-S-22 | no-model   | 4.2     |
      | DH-E-UICONV-2    | DH-S-48 | replay     | 4.5     |
      | DH-E-UICONV-4    | DH-S-39 | replay     | 4.5     |
      | DH-E-UICONV-5    | DH-S-32 | replay     | 4.5     |
      | DH-E-API-5       | DH-S-48 | no-model   | 4.5     |
    And the table holds 23 scenarios of section "4.2" and 4 of section "4.5"
    And every real-model entry names a signed-in credential and every other M3 entry credential "none"
    And every other entry is listed as in the committed golden "testdata/index_m2.golden"
