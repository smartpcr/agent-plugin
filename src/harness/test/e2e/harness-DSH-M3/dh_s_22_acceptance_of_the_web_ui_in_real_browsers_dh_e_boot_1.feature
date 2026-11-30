@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-browser-driven-acceptance-scenario-files
@DH-E-BOOT-1 @TC-23s @venue:acceptance
Feature: DH-E-BOOT-1 -- A launch that cannot serve fails loudly; one that can serves the first page
  impl.md step 22.3, run at the acceptance venue by implementation-plan Stage
  5.4. The suite starts only after harness-gate entry --story harness:DSH-M3
  --stage DH-S-22 holds; the bridge runs TestFailedLaunchFailsLoudlyAndServingOneServes of the scenario
  package and prints the row: line the operator inserts into evidence/DH-S-22.md.

  Scenario: Failed launch then the first page in Chromium
    Given the browser preflight passes
    Then the bridge runs TestFailedLaunchFailsLoudlyAndServingOneServes for DH-E-BOOT-1 and the row reads passed
