@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-transcript-and-streaming-in-chromium @setup-inline
@TC-20s @proof:service:chromium @proof:golden
Feature: Transcript and streaming in Chromium (implementation-plan Stage 5.8)
  impl.md step 22.8. The suite drives the scenario package through the bridge
  (bridge_test.go) against the dsh built from this checkout (testhook build),
  the replay model and a real Chromium (DSH_BROWSER, else the machine's Chrome;
  the preflight fails, never skips). When the harness-gate DH-S-22 entry holds,
  the rows go to the story's evidence/runs directory; before it holds
  (M3-DEC-1) the refusal is asserted and the rows go to a scratch tree, so they
  are never taken for evidence.
  Per M3-DEC-4 the DH-E-UICONV-1 row stays open after the Chromium run: the
  real harness-gate judges the Chromium row, over the committed live record
  DH-S-22.md when it exists, else over the committed fixture tree
  testdata/closure/m3/ready_open/ with DH-E-UICONV-1 reduced to that row, and
  must report the [firefox] and [safari] rows as owed. The fixture half is
  golden (testdata/s58_uiconv_open.golden): its "clean" section for a run on a
  committed tree, its "dirty" section for one on a tree with changes, whose
  "+dirty" commit the gate also refuses as evidence.

  Background:
    Given the browser preflight passes
    And the DH-S-22 entry decides where the Stage 5.8 rows are recorded

  Scenario: Reply visible while written
    Given a replay reply of 50 text frames 100 ms apart and one shell call held running until the scenario releases it
    When the bridge runs TestReplyVisibleWhileWritten for DH-E-UICHAT-5 with an in-page sampler reading the assistant row every 100 ms
    Then the DH-E-UICHAT-5 row reads passed
    And the run's evidence shows the assistant row's text grew at least 5 times before the final node
    And the run's evidence shows the tool card passed "running" then "finished", never stepping back
    And the growth and card oracles refuse a reply drawn at once and a card that never ran

  Scenario: UICONV-1 stays open
    Given the bridge runs TestTranscriptStreamsWithHonestToolCardsAndInertScript for DH-E-UICONV-1 and its chromium row reads passed
    When "harness-gate ready --story harness:DSH-M3 --stage DH-S-22" runs over the record holding that chromium row
    Then it exits 1 and reports DH-E-UICONV-1 [firefox] and [safari] as owed rows
    And no blocker names DH-E-UICONV-1 [chromium]
    And over the fixture its exit code and stdout equal "testdata/s58_uiconv_open.golden"
    And the committed fixture tree is unchanged
