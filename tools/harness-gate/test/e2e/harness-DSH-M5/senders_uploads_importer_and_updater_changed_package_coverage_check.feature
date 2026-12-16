@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-changed-package-coverage-check @setup-inline
Feature: Changed package coverage check
  "harness-gate changed-coverage" (Stage 3.14, P-79 (B)) measures and judges the
  coverage of the product-module packages a branch changes since its merge base, as
  the coverage gate does, within one deadline (--limit) sized so that it fits Forge's
  build gate after "--through staticcheck" (L = 40 minutes, answer (A) to Open
  Question forge-build-gate-limit). It is a fast check, never a gate: the gate list
  and the lanes are unchanged. The unit-test command runs with -json, to read each
  test's result, and DSH_GATE_SELF=1, as the self gate runs this module's tests, so no
  coverage-gate test skips. It runs as shards, at most four at once, that together run
  exactly the tests its -run selects ("go test -list"), each once and whole: one go
  test -count=1 per selected test of the harness-gate package, whose tests take
  minutes each, longest first, and one for the module's other packages, so the suite
  ends within go test's default timeout.

  Scenario: The changed-package check agrees with the coverage gate
    Given a fixture module and git repository under t.TempDir() with a base commit and a branch commit
    When "GOWORK=off go -C tools/harness-gate test -count=1 -run 'ChangedCoverage|Coverage|Floor|Debt' ./..." runs
    Then it exits 0 and every test it runs passes
    And each behaviour passes in its named test:
      | Behaviour                                                                                                   | Test                                                                         |
      | a branch with no changed path exits 0 with no changed package and runs no test binary                       | TestChangedCoverageRunsNothingWithoutAChange/no_changed_path                 |
      | a branch changing only a file in a directory with no Go package exits 0 with no changed package             | TestChangedCoverageRunsNothingWithoutAChange/a_file_in_a_directory_without_a_package |
      | a file moved from package a to package b prints both packages                                               | TestChangedCoverageMeasuresBothSidesOfAMove                                  |
      | a changed package at 50% with every binary run exits 1 with its floor 85 complete line                      | TestChangedCoverageFailsAPackageUnderItsFloor                                |
      | a package covered only by another package's tests passes with that figure                                   | TestChangedCoverageCountsOtherTestBinaries                                   |
      | a package at 86% from its own tests and 93% in the full gate is partial by default and 93% under --complete | TestChangedCoveragePartialAndCompleteFigures                                 |
      | a pinned package is held to its pin and one reaching 85% with another binary names the entry to remove      | TestChangedCoverageHoldsADebtPin                                             |
      | --limit 1ns prints not judged (limit during discovery), runs no test binary and exits 0                     | TestChangedCoverageStopsDuringDiscovery                                      |
      | a discovery child holding its output pipe still returns within 30 seconds of the limit                      | TestChangedCoverageBoundsDiscoveryWithAHeldPipe                              |
      | a cancellation after the sleeping binary's marker returns within 30 seconds, not judged (limit), exit 0     | TestChangedCoverageEndsARunningBinaryAtTheLimit                              |
      | a deadline expired after discovery prints the under-floor package not judged (limit) and exits 0            | TestChangedCoverageLeavesAPackageUnjudgedAtTheLimit                          |
      | every fixture package's verdict and --complete figure equal CheckCoverageDebt on moduleCoverage's output    | TestChangedCoverageAgreesWithTheCoverageGate                                 |
    And the coverage gate's existing tests pass, unchanged by this stage:
      | Test                                                      |
      | TestCoverageFloorOverMergedProfiles                       |
      | TestCheckFloorEdges                                       |
      | TestCoverageDeduplicatesAcrossPackagesAndKeepsEachPackage |
      | TestCoverageDebt                                          |
      | TestCoverageDebtPerPlatform                               |
      | TestCoverageDebtEntriesArePinsUnderTheFloor               |
      | TestCoverageMergesChildProcesses                          |
      | TestCoverageBinaryIsBounded                               |
    And the built harness-gate changed-coverage on the fixture's "no-change" and "notes-only" branches prints only "changed-coverage: no changed package", exits 0 and runs no fixture test binary
    And on the fixture's "move" branch it prints a line for both package "a" and package "b"
    And on the fixture's "under-floor" branch it exits 1 with "changed-coverage: example.com/e2echg/p 50% floor 85 complete", names p in its FAILED list and has run every test binary of the fixture
    And with "--limit 1ns" on the fixture's "under-floor" branch it prints only "changed-coverage: not judged (limit during discovery)", exits 0 and runs no fixture test binary

  Scenario: The check fits Forge's build gate on stage-sized diffs
    Given this stage's PR description read through "gh pr view" and its branch with "origin/main" fetched
    When its Measured time (P-79) block and the README's changed-coverage section are read, changedDefaultLimit is read from changedcov.go, "GOWORK=off go -C tools/harness-gate run . changed-coverage --root ../.." runs on the branch head, and the gates.go and lanes diffs are read
    Then the block and the README name L as 40 minutes from answer (A) to Open Question "forge-build-gate-limit"
    And both take T_s for "GOWORK=off go -C tools/harness-gate run . --root ../.. --through staticcheck" from Forge's build-gate logs of iterations 1 to the cutoff N, each with exactly one P-86 (1a) disposition and at least one included, T_s being the largest included time rounded up to a whole minute
    And both name the agent's own run on the shared host as a host-load run that is not used
    And both place the benchmark runs on the Windows lane host
    And for each of the squash commits of #707, #721 and #723 both give the expected package set, exactly one valid result line per expected package and no other, and an exit code of 1 exactly when a judged package fails a coverage rule
    And each benchmark run ends within the default limit plus 30 seconds and T_s plus its time is at most L
    And changedDefaultLimit equals the smaller of 10 minutes and L - T_s - 3m30s rounded down to whole minutes, is at least 5 minutes and is the value both name
    And the run on the branch head, which changes no package of src/go, src/sdk or src/harness, printed "changed-coverage: no changed package" and exited 0
    And the gates.go diff adds and removes no gate list line and the lanes diff is empty, on the branch head and in this stage's squash commit
