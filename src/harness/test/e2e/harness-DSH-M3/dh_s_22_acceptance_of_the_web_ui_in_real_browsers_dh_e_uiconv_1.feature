@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-browser-driven-acceptance-scenario-files
@DH-E-UICONV-1 @TC-20s @venue:acceptance
Feature: DH-E-UICONV-1 -- Transcript and streaming in Chromium
  impl.md step 22.8, run at the acceptance venue by implementation-plan Stage
  5.8. The suite starts only after harness-gate entry --story harness:DSH-M3
  --stage DH-S-22 holds; the bridge runs TestTranscriptStreamsWithHonestToolCardsAndInertScript of the scenario
  package and prints the row: line the operator inserts into evidence/DH-S-22.md.

  Scenario: Reply streams, tool cards are honest and a pasted script is inert
    Given the browser preflight passes
    Then the bridge runs TestTranscriptStreamsWithHonestToolCardsAndInertScript for DH-E-UICONV-1 and the row reads passed
