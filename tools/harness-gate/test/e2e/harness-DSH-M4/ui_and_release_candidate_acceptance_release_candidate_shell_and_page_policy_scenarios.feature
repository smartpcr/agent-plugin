@story-harness:DSH-M4 @phase-ui-and-release-candidate-acceptance @stage-release-candidate-shell-and-page-policy-scenarios @setup-inline
Feature: Release candidate shell and page policy scenarios (DH-S-48 steps 48.1 to 48.5)
  Implementation-plan Stage 10.2 runs the shell and page-policy rows of DH-S-48
  against the installed release candidate: 48.1 DH-E-BUNDLE-4, DH-E-UTIL-3 (and
  Stage 10.3's DH-E-JOBS-6, which impl.md also lists under 48.1) with
  DH-E-ELECTRONBUILDER-1 macOS-only; 48.2 DH-E-WEBAPP-1, -2; 48.3 DH-E-WEBAPP-4,
  DH-E-GOUISTACK-4; 48.4 DH-E-UICONV-2, DH-E-GOUISTACK-3; 48.5 DH-E-UICORE-4,
  DH-E-UIKIT-3. Each row is run by "harness-gate acceptance --stage DH-S-48 --step
  48.<n> --lane win|wsl" (acceptance.SelectS48), and the Chromium rows of
  48.2..48.5 are walked by hand in Firefox and recorded in the "Browser checklist
  (Firefox and Safari)" table of evidence/DH-S-48.md (closure.S48Checklist).

  # The two acceptance scenarios are lab setups. "Shell scenarios pass in Chromium"
  # (proof: service:chromium, service:windows-host, service:linux-wsl) is selected
  # only on a Windows host or WSL machine with DSH_BIN (the candidate rc-preflight
  # installed), DSH_RELEASE_TAG and DSH_BROWSER (the pinned Chrome for Testing)
  # set; it runs the real runner on this clean checkout and also needs the
  # scenario drivers (DSH_SCENARIO_WEBAPP1_UI, ..._WEBAPP2_SEED/_UI,
  # ..._WEBAPP4_SEED/_UI, ..._GOUISTACK3_SEED/_UI, ..._GOUISTACK4_UI,
  # ..._UICORE4_SEED/_UI, ..._UIKIT3_SEED/_UI, DH-E-UICONV-2's driver), the signed-in
  # claude-code route and, on win, DSH_CLEAN_VM_WIN; run it with
  # "go test -tags e2e -timeout 600m". "Firefox checklist" (proof: service:firefox)
  # is selected only where DSH_FIREFOX names the operator's Firefox; it reads the
  # committed checklist the tester walked. Elsewhere both are deselected and logged
  # as skipped, so they stay open and never report passed. On the venue a missing
  # input is pending, which the strict suite reports as a failure. The lab jobs of
  # .github/workflows/e2e-ui-and-release-candidate-acceptance.yml (and
  # test/e2e/ui-and-release-candidate-acceptance/azure-pipeline.yml) set
  # DSH_E2E_S102_VENUE=chromium or firefox, which forbids the deselection: there a
  # missing input fails the test, and the test fails unless the scenario passed and
  # printed "evidence: <scenario> passed on the <lane> lane".
  @setup-lab-release-candidate @proof:service:chromium @proof:service:windows-host @proof:service:linux-wsl
  Scenario: Shell scenarios pass in Chromium
    Given this host's lane has the installed release candidate, the pinned Chrome and the clean VM of its rows
    When "harness-gate acceptance --stage DH-S-48" runs each step from 48.1 to 48.5 on this host's lane
    Then each step selects exactly the shell rows of this host's lane
    And every row of 48.1 to 48.5 on this host's lane records "pass" and each step exits 0
    And each step's record names the installed candidate's SHA-256 and the pinned Chrome
    And "DH-E-ELECTRONBUILDER-1" is refused on this host's lane as "not run (macos-return-stage)"

  @setup-lab-firefox-checklist @proof:service:firefox
  Scenario: Firefox checklist
    Given the operator's Firefox in DSH_FIREFOX passes the DH-S-48 firefox preflight
    When the browser checklist of the committed DH-S-48 record is judged
    Then the checklist breaks no rule
    And every Firefox row on Linux and Windows records "pass" with its tester and an ISO date
    And every Safari row reads "not run (macos-return-stage)"

  # In-process stand-ins (not release acceptance; they do not close the scenarios
  # above). The first runs the real harness-gate binary built from this checkout
  # over a scratch git repository whose evidence admits a scored DH-S-48 run, with
  # every provided-service input withheld: no shell row may run or record pass. The
  # rest judge the committed checklist and fixtures derived from it with the same
  # closure.S48Checklist the stage closes on (golden: the committed record).
  Scenario: Without the candidate no shell row runs and none records pass
    Given a scratch evidence set that admits a scored DH-S-48 run
    And the candidate, the pinned Chrome, Firefox, the clean VM and the model route are withheld
    When "harness-gate acceptance --stage DH-S-48" runs each step from 48.1 to 48.5 on this host's lane
    Then each step selects exactly the shell rows of this host's lane
    And each step exits 1 and its record says "DH-S-48 stays open"
    And every row records "fail (preflight: <service>)" for the first withheld service it checks
    And every row's preflight checks "release-candidate" and only the browser rows' check "chromium"
    And no scenario test was started and no row records "pass"
    And "DH-E-ELECTRONBUILDER-1" is refused on this host's lane as "not run (macos-return-stage)"

  Scenario: The committed checklist has every row and breaks no rule
    Given the committed DH-S-48 record
    When the browser checklist of the committed DH-S-48 record is judged
    Then the checklist breaks no rule
    And it has a Firefox row per Linux and Windows half and a Safari row for each browser scenario of 48.2 to 48.5
    And every Safari row reads "not run (macos-return-stage)"
    And every Firefox row that does not read "pass" is reported open

  Scenario: A walked checklist closes
    Given the committed DH-S-48 record with every Firefox row recorded "pass" by "e2e-tester" on "2026-12-07"
    When the browser checklist of that record is judged
    Then the checklist breaks no rule
    And no Firefox row is open

  Scenario Outline: A checklist row that breaks a rule keeps it open
    Given the committed DH-S-48 record with every Firefox row recorded "pass" by "e2e-tester" on "2026-12-07"
    And its "<browser>" "<platform>" row of "<scenario>" <edit>
    When the browser checklist of that record is judged
    Then it reports <kind> naming "<scenario>" and "<why>"

    Examples:
      | scenario         | browser | platform | edit                                 | kind        | why                            |
      | DH-E-WEBAPP-1    | Firefox | linux    | reads "pass" with tester "-"         | a problem   | names no tester                |
      | DH-E-WEBAPP-2    | Firefox | windows  | reads "pass" on date "07/12/2026"    | a problem   | is not YYYY-MM-DD              |
      | DH-E-WEBAPP-4    | Firefox | linux    | reads "skipped"                      | a problem   | a Firefox row reads pass, fail |
      | DH-E-GOUISTACK-4 | Firefox | windows  | reads "not run (macos-return-stage)" | a problem   | excludes only a Safari row     |
      | DH-E-UIKIT-3     | Safari  | macos    | reads "pass"                         | a problem   | a Safari row reads "pass"      |
      | DH-E-UICORE-4    | Safari  | macos    | is removed                           | a problem   | no checklist row               |
      | DH-E-UICONV-2    | Firefox | linux    | reads "fail (focus lost)"            | an open row | fail (focus lost)              |
      | DH-E-GOUISTACK-3 | Firefox | windows  | is removed                           | an open row | no checklist row               |
