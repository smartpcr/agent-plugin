@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-browser-driven-acceptance-scenario-files
@DH-E-UIKIT-5 @TC-25m @venue:acceptance @manual
Feature: DH-E-UIKIT-5 -- Firefox and Safari over the gallery composition
  impl.md step 22.12, run last at the acceptance venue by implementation-plan
  Stage 5.11. The Chromium driver does not reach these engines, so no
  scenario runs: the binding records manual legs only, for DH-E-UIKIT-5 and
  the rows step 22.12 repeats in Firefox and Safari -- DH-E-UICONV-1
  (M3-DEC-4) and the engine-sensitive DH-E-API-1, DH-E-GOUISTACK-1,
  DH-E-GOUISTACK-2, DH-E-UICORE-2 and DH-E-UICORE-3 (M3-DEC-3). Each Firefox
  row reads "manual" with the version of DSH_FIREFOX and the per-item results
  of the operator's walk of docs/stories/harness-DSH-M3/checklists/DH-S-22-firefox.md,
  or "not run" with the reason; Safari has no machine in this story. Step
  22.12 stays open (M3-C-7).

  Scenario: Firefox walk recorded manual
    Given the browser preflight passes
    Then the operator's Firefox walk of the checklist for DH-E-UIKIT-5 is recorded manual from DSH_S22_UIKIT5_FIREFOX_WALK

  Scenario: Firefox repeat of DH-E-UICONV-1 recorded manual
    Given the browser preflight passes
    Then the operator's Firefox walk of the checklist for DH-E-UICONV-1 is recorded manual from DSH_S22_UICONV1_FIREFOX_WALK

  Scenario: Firefox repeat of DH-E-API-1 recorded manual
    Given the browser preflight passes
    Then the operator's Firefox walk of the checklist for DH-E-API-1 is recorded manual from DSH_S22_API1_FIREFOX_WALK

  Scenario: Firefox repeat of DH-E-GOUISTACK-1 recorded manual
    Given the browser preflight passes
    Then the operator's Firefox walk of the checklist for DH-E-GOUISTACK-1 is recorded manual from DSH_S22_GOUISTACK1_FIREFOX_WALK

  Scenario: Firefox repeat of DH-E-GOUISTACK-2 recorded manual
    Given the browser preflight passes
    Then the operator's Firefox walk of the checklist for DH-E-GOUISTACK-2 is recorded manual from DSH_S22_GOUISTACK2_FIREFOX_WALK

  Scenario: Firefox repeat of DH-E-UICORE-2 recorded manual
    Given the browser preflight passes
    Then the operator's Firefox walk of the checklist for DH-E-UICORE-2 is recorded manual from DSH_S22_UICORE2_FIREFOX_WALK

  Scenario: Firefox repeat of DH-E-UICORE-3 recorded manual
    Given the browser preflight passes
    Then the operator's Firefox walk of the checklist for DH-E-UICORE-3 is recorded manual from DSH_S22_UICORE3_FIREFOX_WALK

  Scenario: Safari rows are recorded as not run
    Given the browser preflight passes
    Then the Safari leg of DH-E-UIKIT-5 is recorded not run (macos-return-stage)
    And the Safari leg of DH-E-UICONV-1 is recorded not run (macos-return-stage)
    And the Safari leg of DH-E-API-1 is recorded not run (macos-return-stage)
    And the Safari leg of DH-E-GOUISTACK-1 is recorded not run (macos-return-stage)
    And the Safari leg of DH-E-GOUISTACK-2 is recorded not run (macos-return-stage)
    And the Safari leg of DH-E-UICORE-2 is recorded not run (macos-return-stage)
    And the Safari leg of DH-E-UICORE-3 is recorded not run (macos-return-stage)
