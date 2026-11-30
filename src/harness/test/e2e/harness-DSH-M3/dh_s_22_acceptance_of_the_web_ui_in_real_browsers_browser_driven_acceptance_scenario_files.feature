@story-harness:DSH-M3 @phase-dh-s-22-acceptance-of-the-web-ui-in-real-browsers @stage-browser-driven-acceptance-scenario-files @setup-inline
Feature: Browser-driven acceptance scenario files: the bridge and the suite entry (Stage 5.1, C86)
  A 22.x binding runs its scenario through runScenario (bridge_test.go), which
  drives the real go toolchain over the scenario package with -json and passes
  the step only on exactly one pass of the test and no fail or skip; each run
  writes its raw output under evidence/runs/ and prints one row: line, and no
  Markdown record is written. Every 22.x suite starts with harness-gate entry
  --story harness:DSH-M3 --stage DH-S-22 and refuses to start when it exits non-zero.
  Proof: service:go-toolchain (the real go tool over testdata/bridgeprobe, a
  temp evidence tree) and golden (the committed entry fixture and its golden;
  the catalogue of the 22.x features against testdata/s22_catalogue.golden).

  Scenario: Bridge fails closed on skip and failure
    Given the bridge probe declares "TestPass", "TestFail" and "TestSkip" only under the "scenario" build tag
    And a scratch evidence tree with a DH-S-22 livedoc and an index listing the probe rows
    When runScenario runs "TestPass" of the bridge probe as "DH-E-PROBE-1"
    Then the step passed and the row result reads "passed"
    When runScenario runs "TestFail" of the bridge probe as "DH-E-PROBE-2"
    Then the step failed and the row result reads "failed"
    When runScenario runs "TestSkip" of the bridge probe as "DH-E-PROBE-3"
    Then the step failed and the row result reads "not run (skipped: preflight absent: the probe skips on purpose)"
    And each run wrote its raw output file under the scratch "evidence/runs/" with its evidence lines
    And each run printed exactly one "row:" line naming its run file
    And no Markdown file was modified

  Scenario: Suite refuses before S22 entry
    Given the committed fixture tree "testdata/entry/m3/m2_closed_s21_open" of tools/harness-gate
    When the DH-S-22 suite runner is started with --root on that tree
    Then the runner refused with harness-gate entry exit 1
    And the suite body never ran, so no browser was launched
    And the entry output equals the golden "testdata/entry/m3/m2_closed_s21_open.golden" of tools/harness-gate

  Scenario: Every 22.x row has one feature
    Given the 20 scenario ids of the DH-S-22 rows in the committed acceptance index
    When the catalogue lists the *.feature files of this suite
    Then each id maps to exactly one feature with one binding file and every scenario opens with the preflight
    And the catalogue equals the golden "testdata/s22_catalogue.golden"
