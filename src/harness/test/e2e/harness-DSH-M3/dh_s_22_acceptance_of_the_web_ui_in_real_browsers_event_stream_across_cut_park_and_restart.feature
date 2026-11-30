@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-event-stream-across-cut-park-and-restart @setup-inline
@TC-20s @proof:service:chromium
Feature: Event stream across cut, park and restart (implementation-plan Stage 5.5)
  impl.md step 22.4, architecture.md F5. The suite drives the scenario package
  through the bridge (bridge_test.go) against the dsh built from this checkout
  (testhook build), the replay model and a real Chromium (DSH_BROWSER, else the
  machine's Chrome; the preflight fails, never skips). Chromium reaches dsh on
  plain HTTP through a loopback proxy the scenario owns, which cuts the network
  for 10 s mid reply; four more tabs of the same peer open the session, the
  first tab is focused again and dsh restarts on the same home and origin.
  When the harness-gate DH-S-22 entry holds, the rows go to the story's
  evidence/runs directory; before it holds (M3-DEC-1) the refusal is asserted
  and the rows go to a scratch tree. Each run's evidence: line (the first
  tab's #ui-state sequence, its stream ids, its transcript, its composer and
  the draft row read from the run's temp home's storage.db) is read back from
  the run file and judged here as well as by the scenario.

  Background:
    Given the browser preflight passes
    And the DH-S-22 entry decides where the Stage 5.5 rows are recorded

  Scenario: Cut park restart recover
    Given a replay-model reply in progress held on an approval, a network cut of 10 s and a stream cap of 4 per peer
    When the bridge runs TestEventStreamAcrossCutParkAndRestart for DH-E-API-1 and TestConnectionStateHonestAcrossCutParkAndRestart for DH-E-GOUISTACK-1
    Then the DH-E-API-1 and DH-E-GOUISTACK-1 rows read passed
    And the first tab's #ui-state read "reconnecting", then "parked", then "live", then "reset" and finally "live"
    And the first tab never read "offline", "stalled" or "stopped"
    And the tab the focus displaced reads "parked"
    And the first tab received every session event id once, in order, across at least one reset
    And the first tab's transcript shows each part of the reply once and equals the stored one
    And the exactly-once oracle refuses a gap, a repeat and a reset past the tab

  Scenario: Unsent text survives
    Given text typed in the first tab's composer and never sent
    When the bridge runs TestUnsentTextSurvivesCutParkAndRestart for DH-E-GOUISTACK-2 through the same sequence
    Then the DH-E-GOUISTACK-2 row reads passed
    And the run's first tab read "reconnecting", then "parked", then "live", then "reset" and finally "live"
    And the composer holds the unsent text afterwards
    And the draft row in the run's storage.db holds the same text
