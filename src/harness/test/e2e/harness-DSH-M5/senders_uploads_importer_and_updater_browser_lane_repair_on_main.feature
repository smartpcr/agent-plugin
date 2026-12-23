@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-browser-lane-repair-on-main @setup-inline
Feature: Browser Lane Repair on Main (Stage 3.11, P-47)
  Stage 3.11 repairs the lane tests of harness-browser-lane that fail on main and installs LibreOffice in
  both of its jobs. Its PR is #763, judged as merged (P-198 (3)): HEAD is ab0f5bbd, fetched as
  refs/pull/763/head, the merge base is be41d8e3, and E is G4 d6fb10f6, the last lane target. G to G4 are the
  base notes (P-114, P-154, P-164, P-178). Its lanes ended at one Windows attempt on E with nothing accepted;
  Stage 3.13's records are the two-lane proof on main, and no scenario here waits for them. The one comment
  "### Lanes end (P-198)" on #763 completes its description. The suite reads the browser run's artifacts, the
  committed records, the description and that comment, and runs the go tests and the lane test listing
  itself. A missing gh, network or full history fails, never skips.

  Scenario: The lifecycle lane test agrees with the gate test
    Given PR #763's merged head ab0f5bbd and its description, with full history and origin/main fetched
    When the three-dot diff of lane_test.go is read
    Then its added and removed lines are exactly those of the operator's diff 7f7840a4 to 52cbb5cc
    And every changed line lies in TestLaneWorkspaceAndSessionLifecycle or its doc comment
    And its archive check wants http.StatusOK "(the undo notice)" and its unarchive check http.StatusOK "(the restored notice)"
    And nothing under src/harness/internal/host/routes changed
    And the gate test TestTheSidebarArchiveOffersStopAndUndo reports ok on the PR head

  Scenario: Every lane test passes on both images
    Given PR #763's merged head ab0f5bbd and its description, with full history and origin/main fetched
    When the harness-browser-lane run of the PR head is found
    Then each job concluded success in an attempt that is at most the third
    And the lane.json of each job's artifact holds a pass of each of these tests
      | TestLaneWorkspaceAndSessionLifecycle          |
      | TestLaneS48PresetLock                         |
      | TestLaneAttentionKeptAcrossARedraw            |
      | TestLaneS48HostilePreview                     |
      | TestLaneS48TerminalSync                       |
      | TestLaneSidePanesSplit                        |
      | TestLaneS48OfficePreview/with_LibreOffice     |
    And neither lane.json holds a fail or a skip of any TestLane test

  Scenario: No lane test is lost and no gate assertion moves
    Given PR #763's merged head ab0f5bbd and its description, with full history and origin/main fetched
    When the lane tests are listed on the merge base and on the PR head
    Then every lane test of the merge base is listed on the PR head
    And the diff adds no t.Skip and removes no test function
    And the diff changes no assertion line of a test file outside the lane tests
    And coverage.go is unchanged or loses only its fakesoffice line
    And the diff adds exactly four base notes, one for each of P-114, P-154, P-164 and P-178
    And every other changed path is a lane test file, the workflow, an added lane record or a cause fix that the PR description or the Lanes end comment lists
    And the Lanes end comment quotes a pass of each of these tests and exit 0 on 4d67b90a
      | TestComposerIsReadyOnlyOnceTheEditorIsLaid |
      | TestComposerIsReadyWithoutTheEditor        |

  Scenario: Both lane jobs provision LibreOffice and fail without it
    Given PR #763's merged head ab0f5bbd and its description, with full history and origin/main fetched
    When harness-browser-lane.yml is read on the PR head
    Then TestBrowserLaneWorkflowCarriesNoSecret reports ok with workflow_test.go unchanged
    And browser-lane.golden gains exactly one LibreOffice step in each lane job and loses no line
    And each job's LibreOffice step fails unless its installed soffice reports LibreOffice, then exports DSH_SOFFICE
    And each Lane step exits 1 on an empty DSH_SOFFICE and keeps the merge base's skip and fail check
    And the workflow holds no continue-on-error, secrets. or environment:

  Scenario: E `d6fb10f6` holds no stale `soffice` entry and its lanes end with nothing accepted
    Given PR #763's merged head ab0f5bbd and its description, with full history and origin/main fetched
    When E's lane files and the Lanes end comment are read
    Then coverage.go of E holds no fakesoffice entry
    And the Main repairs block names one P-95 case, whose commit deletes only that entry and is an ancestor of E
    And exactly eight commits follow E: five clean Forge merges of main, two record commits and the review fix 26122ff0
    And no lane file of the PR head shows a WSL run, a lock refusal or a second Windows attempt on E
    And E's one Windows record is complete and sealed but does not qualify, and nothing calls it qualifying or accepted
    And that record covers fleet and the fake soffice by at least 85% and holds no debt line of the fake soffice
    And the Lanes end comment says that E ends with nothing accepted and names Stage 3.13's records as the two-lane proof

  Scenario: The record of `3e6f1f4f` is committed alone and G stands on S2
    Given PR #763's merged head ab0f5bbd and its description, with full history and origin/main fetched
    When the one base note of G is found after the commit it follows, with one of each later base
    Then the records before G are committed alone and end that target
    And G is Forge's commit of the note alone, whose one line names S2 and (m)
    And G stands on S2 and every earlier base, is an ancestor of E and holds no fakesoffice entry
    And the PR description's blocks tell how the target before G ended
    And the Main repairs block gives G its kind and its passed gates
    And no commit from there to the PR head is empty

  Scenario: E `fd7ef1fd` ends at its attempt 1 and G2 stands on Stage 16.1
    Given PR #763's merged head ab0f5bbd and its description, with full history and origin/main fetched
    When the one base note of G2 is found after the commit it follows, with one of each later base
    Then the records before G2 are committed alone and end that target
    And G2 is Forge's commit of the note alone, whose one line names S16 and G
    And G2 stands on S16 and every earlier base, is an ancestor of E and holds no fakesoffice entry
    And the PR description's blocks tell how the target before G2 ended
    And the Main repairs block gives G2 its kind and its passed gates
    And no commit from there to the PR head is empty

  Scenario: G2 `ccd72fc7` ends at its attempt 1 and G3 stands on Stage 18.1
    Given PR #763's merged head ab0f5bbd and its description, with full history and origin/main fetched
    When the one base note of G3 is found after the commit it follows, with one of each later base
    Then the records before G3 are committed alone and end that target
    And G3 is Forge's commit of the note alone, whose one line names S18 and G2
    And G3 stands on S18 and every earlier base, is an ancestor of E and holds no fakesoffice entry
    And the PR description's blocks tell how the target before G3 ended
    And the Main repairs block gives G3 its kind and its passed gates

  Scenario: G3 `97068ad0` ends at its attempt 2 and G4 stands on Stage 20.1
    Given PR #763's merged head ab0f5bbd and its description, with full history and origin/main fetched
    When the one base note of G4 is found after the commit it follows, with no later one
    Then the interrupted attempt 1 is committed whole, with no exit and no seal
    And the records before G4 are committed alone and end that target
    And G4 is Forge's commit of the note alone, whose one line names S20 and G3
    And G4 stands on S20 and every earlier base, is an ancestor of E and holds no fakesoffice entry
    And the PR description's blocks tell how the target before G4 ended
    And the Main repairs block gives G4 its kind and its passed gates

  Scenario: G4 `d6fb10f6` ends at its Windows attempt 1 after both alone runs failed, and no G5 follows
    Given PR #763's merged head ab0f5bbd and its description, with full history and origin/main fetched
    When E's lane files and the Lanes end comment are read
    Then 6a5a7b74 adds only the Windows record and its outer log, and e79808ae only the alone-run file
    And the record is sealed, names G4 and exits 1 after "failed 3: test coverage budget"
    And G4's diff holds no file of the failing tests or of fsprovider
    And the alone-run file holds one section for each of the two tests, run three times on G4 from a clean tree
    And each section exits 1 with these verdicts
      | TestTrackedTestPastItsDeadline             | FAIL, FAIL, PASS |
      | TestDisconnectDuringMCPStartupEndsTheWait  | FAIL, PASS, PASS |
    And the PR description lists the record's failing lines, each with its P-194 reading
    And its Earlier records block ends G4 at Windows attempt 1 with nothing accepted
    And no base note follows G4
    And the Lanes end comment holds everything that P-198 (4) lists, with the PR head's browser run 51315418152
