@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-firefox-and-safari-checklist @setup-inline
@TC-25m
Feature: Firefox and Safari checklist (implementation-plan Stage 5.11)
  impl.md step 22.12 (TC-25m). The DH-E-UIKIT-5 binding (s22Manual) records
  the Firefox leg of each step 22.12 row from the operator's walk of
  docs/stories/harness-DSH-M3/checklists/DH-S-22-firefox.md and every Safari
  leg "not run (macos-return-stage)". The Firefox walk is proved against the
  provided service firefox-geckodriver: Firefox from DSH_FIREFOX, geckodriver
  on PATH. With Firefox present the row must read "manual" with the installed
  version and one result per checklist item; without it the row must read
  "not run (firefox absent: ...)". Rows go to a scratch git tree holding a copy
  of the acceptance index and the checklist, never to the live evidence/. The
  walk is the operator's file named by the row's DSH_S22_<ROW>_FIREFOX_WALK, or,
  when unset, a scripted walk naming every checklist item once. Step 22.12 is
  proved open by the harness-gate built from this checkout: over the committed
  manual_row fixture (golden) and over the live record (state-relative).

  Scenario Outline: Firefox walk recorded manual
    Given Firefox from DSH_FIREFOX and geckodriver on PATH are probed on the lane machine
    And the written checklist lists the items of <row>
    When the walk of every <row> item from <env> is recorded into a scratch record
    Then the <row> [firefox] row is venue acceptance, leg required, with the index's evidence kind
    And the <row> [firefox] row reads "manual" with the installed Firefox version and one result per checklist item, or "not run" naming the absent Firefox
    And the run file names the Firefox of the lane machine and holds the walk

    Examples:
      | row              | env                             |
      | DH-E-UIKIT-5     | DSH_S22_UIKIT5_FIREFOX_WALK     |
      | DH-E-UICONV-1    | DSH_S22_UICONV1_FIREFOX_WALK    |
      | DH-E-API-1       | DSH_S22_API1_FIREFOX_WALK       |
      | DH-E-GOUISTACK-1 | DSH_S22_GOUISTACK1_FIREFOX_WALK |
      | DH-E-GOUISTACK-2 | DSH_S22_GOUISTACK2_FIREFOX_WALK |
      | DH-E-UICORE-2    | DSH_S22_UICORE2_FIREFOX_WALK    |
      | DH-E-UICORE-3    | DSH_S22_UICORE3_FIREFOX_WALK    |

  Scenario: 22.12 stays open
    Given the manual_row fixture's DH-S-22 record with every 22.12 [firefox] leg "manual" and every [safari] leg "not run (macos-return-stage)"
    When "harness-gate ready --story harness:DSH-M3 --stage DH-S-22" runs over it
    Then it exits 1 naming exactly the 22.12 legs
    And every [firefox] leg is reported a manual run, never passed
    And every [safari] leg is reported not run
    And its exit code and stdout equal "testdata/s511_step12_open.golden"
    And the same legs reading passed make ready exit 0, so their results alone keep 22.12 open
    And over the live record step 22.12 stays open
