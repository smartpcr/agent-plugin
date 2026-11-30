@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-feature-lifecycle-reconnect-and-keyboard-in-chromium @setup-inline
@TC-20s @proof:service:chromium
Feature: Feature lifecycle, reconnect and keyboard in Chromium (implementation-plan Stage 5.6)
  impl.md step 22.6. The suite drives the scenario package through the bridge
  (bridge_test.go) against the dsh built from this checkout (testhook build),
  the replay model and a real Chromium (DSH_BROWSER, else the machine's Chrome;
  the preflight fails, never skips). When the harness-gate DH-S-22 entry holds,
  the rows go to the story's evidence/runs directory; before it holds
  (M3-DEC-1) the refusal is asserted and the rows go to a scratch tree, so they
  are never taken for evidence. Every value is read back from the run file the
  bridge wrote, not only from the scenario's verdict.

  Background:
    Given the browser preflight passes
    And the DH-S-22 entry decides where the Stage 5.6 rows are recorded

  Scenario: Feature leaves and returns live
    Given a test feature contributing a nav item and an island
    When the bridge runs TestFeatureLeavesAndReturnsLive for DH-E-UICORE-1
    Then the DH-E-UICORE-1 row reads passed
    And the run shows the feature "unloaded" from the open page within 2s
    And the run shows the feature "reloaded" on the open page within 2s

  Scenario: Reconnect keeps scroll and pane sizes
    Given a 1600 px Chromium window on a long replay session with #main at scrollTop 1200, the aside at 420 px and nav on its 56 px rail
    When the bridge runs TestReconnectKeepsScrollAndPaneSizes for DH-E-UICORE-2
    Then the DH-E-UICORE-2 row reads passed
    And the run sets up every value of the Given through the driver
    And the run's evidence after "offline 5 s then online" reads live, scrollTop 1200, aside 420 px and the rail within 1 px
    And the run's evidence after "sign-out from a second profile, sign-in and reload" reads live, scrollTop 1200, aside 420 px and the rail within 1 px
    And the run's evidence in the "second profile" reads nav on the rail and the aside at 420 px within 1 px

  Scenario: Keyboard only round trip
    Given the driver sending keys only
    When the bridge runs TestKeyboardOnlyRoundTrip for DH-E-UICORE-3
    Then the DH-E-UICORE-3 row reads passed
    And the run took every action of the round trip by keyboard alone
