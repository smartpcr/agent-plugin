@story-harness:DSH-M3 @phase-dh-s-20-ui-shell-and-design-system @stage-dh-s-20-gallery-walk-and-stage-record @setup-compose
Feature: DH-S-20 gallery walk and stage record
  Stage 3.14 closes DH-S-20 as a build stage. The 20.15 gallery walk is a manual
  check: an operator walks /gallery by keyboard alone in en and zh, light and
  dark, per browser, and evidence/DH-S-20.md records what was seen per browser,
  never "passed" (TC-26m, M3-C-7). "harness-gate ready --stage DH-S-20 --built"
  then judges the record: steps 20.1..20.15 with commits, the owner defaults
  citing m3-unconfirmed-defaults (M3-DOD-5), DH-S-19 built (tech-spec sec. 3.1
  table (b)) and the M3 entry passing (M3-DEC-1).

  The live record is docs/stories/harness-DSH-M3/evidence/DH-S-20.md. The record
  check is first proven over the stage's fixture record
  (tools/harness-gate/testdata/closure/m3/ready_s20), named as such; the live
  record is never replaced by the fixture. While the live record is not
  committed, its steps prove only that the built check refuses the stage for it,
  and the run log says the operator's rows are not yet proven.

  # TC-26m; M3-C-7 [proof: service:chromium; deps: provided, lane machine Chrome
  # for Testing via DSH_BROWSER, else the runner's Chrome; preflight fails the run
  # when absent]. The walk on the gate is the machine half of the operator's walk:
  # it proves /gallery is walkable by keyboard in a real engine; the operator's
  # per-browser rows are the record's.
  Scenario: Gallery walk recorded per browser
    Given "browser.Preflight" passed with "DSH_BROWSER" on the lane machine
    When the operator walks "/gallery" by keyboard in "en", "zh", "light" and "dark"
    Then every control of the gallery was reached by Tab alone in each language and scheme
    And each walk drew the page in its language and scheme with no console error
    And an overlay opener opened its dialog with Enter and Escape closed it back to the opener
    And the record check accepts the fixture record "tools/harness-gate/testdata/closure/m3/ready_s20/docs/stories/harness-DSH-M3/evidence/DH-S-20.md": a Chromium "manual" row with the browser name and version, a Firefox "manual" row, a Safari "not run" row with its reason, and no row reading "passed"
    And the record check refuses a copy of the fixture record with this change, naming the browser
      | change                        | browser  |
      | chromium label reads passed   | Chromium |
      | chromium version cleared      | Chromium |
      | chromium seen cleared         | Chromium |
      | firefox row removed           | Firefox  |
      | firefox seen cleared          | Firefox  |
      | safari reason cleared         | Safari   |
      | safari label reads passed     | Safari   |
    And the live "docs/stories/harness-DSH-M3/evidence/DH-S-20.md", once committed, passes the same record check; while it is not committed the built check refuses DH-S-20 naming "no evidence record docs/stories/harness-DSH-M3/evidence/DH-S-20.md"
    And the harness-gate test "TestM3S20RecordOracleOverFixture" passes

  # [proof: golden; deps: committed live record and index are input and oracle;
  # state-relative]
  Scenario: Built check over the live record
    Given "docs/stories/harness-DSH-M3/evidence/DH-S-20.md" as committed at HEAD, or absent from both HEAD and the work tree, and the committed "test/harness/acceptance-index.yaml"
    When "harness-gate ready --story harness:DSH-M3 --stage DH-S-20 --built" runs on the repository
    Then it exits 0 if and only if 20.1..20.15 carry commits, the owner defaults cite "m3-unconfirmed-defaults", DH-S-19 is built and the M3 entry passes
    And otherwise it names each blocker
    And over the stage record entered after a closed M2 it exits 0 with the output of "testdata/dh_s_20_gallery_walk_and_stage_record_ready.golden"
    And with one condition broken it exits 1 with one blocker naming it
      | condition                 | stage   | old                                                             | new                                       | names                                                                                                                           |
      | step without commit       | DH-S-20 | \| 20.7 \| DH-D-UICORE-5 \| 0a1b2c3 \|                          | \| 20.7 \| DH-D-UICORE-5 \|  \|           | step 20.7                                                                                                                       |
      | step row removed          | DH-S-20 | \| 20.15 \| DH-D-UIKIT-10 \| 0a1b2c3 \|                         | (the line removed)                        | step 20.15 has no row                                                                                                           |
      | owner default not cited   | DH-S-20 | \| Phones best effort \| impl.md sec. 9.1; m3-unconfirmed-defaults \| | \| Phones best effort \| impl.md sec. 9.1 \| | owner default "Phones best effort" does not cite m3-unconfirmed-defaults                                                    |
      | DH-S-19 not built         | DH-S-19 | \| 19.4 \|  \| 0a1b2c3 \|                                       | \| 19.4 \|  \|  \|                        | DH-S-19 is not built (harness-gate ready --story harness:DSH-M3 --stage DH-S-19 --built; tech-spec sec. 3.1 table (b)): step 19.4 |
    And with the M3 entry unmet it exits 1 naming "records may not precede entry (M3-DEC-1)"
    And the harness-gate tests "TestM3S20ReadyNamesEachBlocker", "TestM3ReadyBuiltLiveRecordS20" and "TestM3S20CloseProtocol" pass
