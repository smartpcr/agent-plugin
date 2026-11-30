@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-browser-driven-acceptance-scenario-files
@DH-E-UIKIT-5 @TC-25m @venue:acceptance @manual
Feature: DH-E-UIKIT-5 -- Firefox and Safari over the gallery composition
  impl.md step 22.12, run last at the acceptance venue by implementation-plan
  Stage 5.11. The Chromium driver does not reach these engines, so no
  scenario runs: the binding records manual legs only. The Firefox row reads
  "manual" with the version and per-item results of the operator's written
  checklist; Safari has no machine in this story. Step 22.12 stays open (M3-C-7).

  Scenario: Firefox walk recorded manual
    Given the browser preflight passes
    Then the operator's Firefox walk of the checklist for DH-E-UIKIT-5 is recorded manual from DSH_S22_UIKIT5_FIREFOX_WALK

  Scenario: Safari rows are recorded as not run
    Given the browser preflight passes
    Then the Safari leg of DH-E-UIKIT-5 is recorded not run (macos-return-stage)
