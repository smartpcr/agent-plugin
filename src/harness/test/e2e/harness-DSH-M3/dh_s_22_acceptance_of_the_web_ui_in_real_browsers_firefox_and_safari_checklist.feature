@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-firefox-and-safari-checklist @setup-inline
@TC-25m
Feature: Firefox and Safari checklist (implementation-plan Stage 5.11)
  impl.md step 22.12 (TC-25m). The DH-E-UIKIT-5 binding (s22Manual) records
  the Firefox leg of each step 22.12 row from the operator's walk of
  docs/stories/harness-DSH-M3/checklists/DH-S-22-firefox.md and every Safari
  leg "not run (macos-return-stage)". Every row goes to a scratch git tree
  holding a copy of the acceptance index and the checklist, never to the live
  evidence/.
  The manual-recording path is proved with committed fixture walks
  (testdata/s511_walks): each stands in for an operator's file and is never
  evidence, and the Firefox version is declared by the example, not probed.
  The lane machine's walk is proved against the provided service
  firefox-geckodriver (Firefox from DSH_FIREFOX and geckodriver on PATH) and
  only ever from the operator's own file, named by DSH_S22_<ROW>_FIREFOX_WALK.
  No walk is made up: with the service and the operator's file present the row
  must read "manual"; with either absent it must read "not run" naming what is
  missing, and the recording step fails. Step 22.12 is
  proved open by the harness-gate built from this checkout: over the committed
  manual_row fixture (golden) and over the live record (state-relative).

  Scenario Outline: Firefox walk recorded manual
    Given the committed fixture walk "<walk>" stands in for the operator's walk of <row> in Firefox "<firefox>"
    And the written checklist lists the items of <row>
    When the recorder records the walk into a scratch record
    Then the <row> [firefox] row is venue acceptance, leg required, with the index's evidence kind
    And the <row> [firefox] row reads "<result>"
    And the run file names Firefox "<firefox>" and holds the walk
    And the run file holds one pass or differs result for each checklist item of <row>

    Examples:
      | row              | walk                                     | firefox                 | result                                                |
      | DH-E-UIKIT-5     | testdata/s511_walks/DH-E-UIKIT-5.txt     | Mozilla Firefox 140.0.2 | manual (Firefox 140.0.2; 5 items: 4 pass, 1 differ)   |
      | DH-E-UICONV-1    | testdata/s511_walks/DH-E-UICONV-1.txt    | Mozilla Firefox 140.0.2 | manual (Firefox 140.0.2; 3 items: 2 pass, 1 differ)   |
      | DH-E-API-1       | testdata/s511_walks/DH-E-API-1.txt       | Mozilla Firefox 140.0.2 | manual (Firefox 140.0.2; 3 items: 2 pass, 1 differ)   |
      | DH-E-GOUISTACK-1 | testdata/s511_walks/DH-E-GOUISTACK-1.txt | Mozilla Firefox 140.0.2 | manual (Firefox 140.0.2; 3 items: 2 pass, 1 differ)   |
      | DH-E-GOUISTACK-2 | testdata/s511_walks/DH-E-GOUISTACK-2.txt | Mozilla Firefox 140.0.2 | manual (Firefox 140.0.2; 3 items: 2 pass, 1 differ)   |
      | DH-E-UICORE-2    | testdata/s511_walks/DH-E-UICORE-2.txt    | Mozilla Firefox 140.0.2 | manual (Firefox 140.0.2; 2 items: 1 pass, 1 differ)   |
      | DH-E-UICORE-3    | testdata/s511_walks/DH-E-UICORE-3.txt    | Mozilla Firefox 140.0.2 | manual (Firefox 140.0.2; 2 items: 2 pass, 0 differ)   |

  Scenario Outline: A walk that misses an item or names another Firefox is not recorded manual
    Given the committed fixture walk "<walk>" stands in for the operator's walk of <row> in Firefox "<firefox>"
    And the written checklist lists the items of <row>
    When the recorder records the walk into a scratch record
    Then the recording step fails
    And the <row> [firefox] row reads "<result>"
    And the run file names Firefox "<firefox>" and holds the walk

    Examples:
      | row          | walk                                            | firefox                 | result                                                                                       |
      | DH-E-UIKIT-5 | testdata/s511_walks/DH-E-UIKIT-5-incomplete.txt | Mozilla Firefox 140.0.2 | not run (the walk misses checklist items uikit5.icons)                                       |
      | DH-E-UIKIT-5 | testdata/s511_walks/DH-E-UIKIT-5.txt            | Mozilla Firefox 141.0   | not run (the walk names Firefox 140.0.2 but DSH_FIREFOX is Mozilla Firefox 141.0)            |

  Scenario Outline: The lane machine's Firefox walk is recorded from the operator's file only
    Given the firefox-geckodriver service of the lane machine is probed: Firefox from DSH_FIREFOX and geckodriver on PATH
    And the written checklist lists the items of <row>
    When the operator's walk of <row> named by <env> is recorded into a scratch record
    Then the <row> [firefox] row is venue acceptance, leg required, with the index's evidence kind
    And with the service and the operator's walk present the <row> [firefox] row reads "manual" with the installed version and one result per checklist item, else "not run" naming what is absent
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
