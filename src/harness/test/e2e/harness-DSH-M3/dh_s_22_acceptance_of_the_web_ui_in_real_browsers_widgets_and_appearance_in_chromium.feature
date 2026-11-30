@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-widgets-and-appearance-in-chromium @setup-inline
@TC-20s @proof:service:chromium
Feature: Widgets and appearance in Chromium (implementation-plan Stage 5.7)
  impl.md step 22.7. The suite drives the scenario package through the bridge
  (bridge_test.go) against the dsh built from this checkout (testhook build,
  ui.gallery inserted) and a real Chromium (DSH_BROWSER, else the machine's
  Chrome; the preflight fails, never skips). When the harness-gate DH-S-22
  entry holds, the rows go to the story's evidence/runs directory; before it
  holds (M3-DEC-1) the refusal is asserted and the rows go to a scratch tree,
  so they are never taken for evidence. DSH_SCENARIO_WEB_ARGS defaults to
  "web" (the listening host's arguments) when the operator does not set it.
  Each scenario skips only after every check it implements held, so its row
  reads "not run (skipped: <summary>)" naming the parts it does not prove yet,
  never passed; any failed check makes the row "failed" and fails this suite.
  The run file's evidence: lines are read back and asserted here too.

  Background:
    Given the browser preflight passes
    And the DH-S-22 entry decides where the Stage 5.7 rows are recorded

  Scenario: Dialog traps and returns focus
    Given the gallery's overlay dialogs, each opened from its own opener
    When the bridge runs TestDialogTrapsAndReturnsFocus for DH-E-UIKIT-1 in Chromium
    Then no check of the DH-E-UIKIT-1 run failed
    And for every opener the evidence shows focus stayed inside the open dialog while Tab went past its last control
    And for every opener the evidence shows Tab from the last control wrapped to the first
    And for every opener the evidence shows that after Esc focus returned to the opener
    And the DH-E-UIKIT-1 row stays open naming only its unproven parts, none of them the dialog's focus

  Scenario: Dark appearance applied
    Given the stylesheet's dark token --ui-static-gray-900 and light token --ui-static-white
    When the bridge runs TestDarkAppearanceApplied for DH-E-UIKIT-2 in Chromium
    Then no check of the DH-E-UIKIT-2 run failed
    And after appearance "dark" is applied the computed background body shows equals the dark token
    And after the page is reloaded the computed background body shows still equals the dark token, not the light one
    And the DH-E-UIKIT-2 row stays open naming only its unproven parts, none of them the dark background or the reload
