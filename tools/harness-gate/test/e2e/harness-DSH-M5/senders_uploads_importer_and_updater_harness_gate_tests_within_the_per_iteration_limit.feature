@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-harness-gate-tests-within-the-per-iteration-limit @setup-inline
Feature: Harness gate tests within the per-iteration limit
  Stage 3.9 (DH-S-50; P-41, P-52, P-63, P-65, P-92, P-101, P-110, P-117 to P-122) guards the
  slow root-package tests of tools/harness-gate behind DSH_GATE_SELF so Forge's per-iteration
  command fits 1200 s, keeps the self gate within its own bound, and files every lane record
  of its evidence commits. Its PR (#757) is merged; these scenarios read its head H with full
  history, its description and evidence comments, the measurement logs the stage left on the
  shared Windows lane machine, and run the cheap parts again: the guarded tests with
  DSH_GATE_SELF unset, the order-dependence test on F, and lanediag --check.

  Scenario: Plain go test fits the per-iteration limit
    Given the scenario commit X that DH-S-50.md on E names for all three scenario results
    And X holds Stage 3.12's squash commit
    And the lane machine's run of X used a fresh clean worktree of X, lane Go 1.27.5 and DSH_GATE_SELF unset
    When the log of Forge's per-iteration command run on X is read
    Then the command run is exactly Forge's per-iteration command for the module
    And it exits 0 and the root package's ok line reports at most 1200 seconds
    And DH-S-50.md records the same root package time for X

  Scenario: Guarded tests run under the self gate
    Given the scenario commit X that DH-S-50.md on E names for all three scenario results
    And the guarded-test table recorded in DH-S-50.md, each test guarded by requireSelfGate on X
    And selfTimeout read from tools/harness-gate/gates.go on X
    When the log of the guarded-test command run on X with DSH_GATE_SELF=1 is read
    And the guarded-test command runs now in a fresh clean worktree of X with DSH_GATE_SELF unset
    Then the run used the recorded table's names and a -timeout of at least selfTimeout
    And every listed test reports --- PASS and none reports --- SKIP under DSH_GATE_SELF=1
    And no "panic: test timed out" is printed and the ok line reports at most selfTimeout in seconds
    And with the variable unset each listed test reports --- SKIP naming DSH_GATE_SELF, recorded and now
    And DH-S-50.md records the -timeout used and selfTimeout

  Scenario: The self gate fits its own bound
    Given the scenario commit X that DH-S-50.md on E names for all three scenario results
    And the lane machine's run of X used a fresh clean worktree of X, lane Go 1.27.5 and DSH_GATE_SELF unset
    And selfTimeout read from tools/harness-gate/gates.go on X
    When the log of the self gate command run on X is read
    Then the command run is the self gate command with -timeout selfTimeout
    And it exits 0 and prints no "panic: test timed out"
    And the root package's ok line reports at most two thirds of selfTimeout in seconds
    And selfTimeout is at least the bound Stage 1.4 left
    And DH-S-50.md records the self gate result and selfTimeout for X

  Scenario: Scenario runs stand on the final evidence commit
    Given the PR head with full history, origin/main fetched and the PR description
    And the scenario commit X that DH-S-50.md on E names for all three scenario results
    When DH-S-50.md on E is read and git rev-list --first-parent X..E is listed and each commit is checked
    Then all three scenario results in DH-S-50.md name the same commit X and pass
    And Stage 3.12's squash commit and F are ancestors of X, and X is an ancestor of E
    And E is G, the one commit that adds "New E (P-119): " after E', or the E selected at Z_X' once a new X after G replaces it, and S19 on origin/main is its ancestor
    And every commit of X..E is DH-S-50.md-only, a clean merge of origin/main, a record commit of a superseded E or the main repair
    And the PR description lists each commit of X..E with its case

  Scenario: The lanes on E are settled as P-92 settles them
    Given the PR head with full history, origin/main fetched and the PR description
    When lanediag --check runs by P-90 (C3)'s rule for the launcher
    Then E's coverage.go has no soffice entry and Stage 3.12's squash commit and S19 are ancestors of E
    And E''s records are byte for byte as their record commits added them and are listed in Superseded runs in two parts
    And Windows attempt 1 of E' alone has its budget gate covered by operator answer (A), with no session
    And part (b) marks Windows attempt 2 and WSL attempt 1 with the lines their records hold
    And both BudgetEnv sessions on G are entered whole in the one block P-122 (1) names, the search session failed and never passed
    And no record of G later than attempt 1 exists, none is a counted attempt and none is accepted
    And lanediag --check exits 0 and Earlier records names its command, build and exit code

  Scenario: Stage 3.9's lanes end under P-122 option A with no further record
    Given the operator's answer A to stage-3-9-g-dirsource-budget recorded under P-122
    And the PR head with full history, origin/main fetched and the PR description
    When G's records commit, the runs added after it and the runs tree at H are read
    And lanediag --check runs by P-90 (C3)'s rule for the launcher
    Then the records commit has parent G and adds exactly G's two files
    And no Stage 3.9 commit after the records commit adds any file under runs/
    And G's two files at H are byte for byte as the records commit added them
    And the runs tree at H lists no other file of G
    And every commit of E..H is the records commit, a clean merge of origin/main or a DH-S-50.md-only commit
    And attempt 1 on G is "P-92 (5) (d)'s record; not accepted" and is named in no Accepted failures block
    And the Lanes end (P-122) block follows Superseded runs, quotes no seal, names both sessions and holds the waiting capture
    And lanediag --check exits 0

  Scenario: The order-dependence test judges the replay by the product's bound
    Given the PR head with full history, origin/main fetched and the PR description
    And F, found by the Test bound check step's git log -S command
    When "git diff --numstat <F>^ <F>" and "git diff -U0 <F>^ <F>" are read
    And "GOWORK=off go -C tools/harness-gate test -count=3 -v -run '^TestLanediagKeepsAnOrderDependentDeadlockOwn$' ." runs in a fresh clean worktree of F
    Then the numstat prints exactly the one tab-separated line "1 1 tools/harness-gate/lanediag_test.go"
    And the one removed line differs from the one added line only by the missing ', "--pass-within", "15s"'
    And the run exits 0 with three "--- PASS: TestLanediagKeepsAnOrderDependentDeadlockOwn" lines and no "lanediag_test.go:" error line
    And the PR's Test bound (P-101) block names F and that output

  Scenario: Launch records of 7dbd9eb are kept and E' holds the Windows lane longer
    Given the PR head with full history, origin/main fetched and the PR description
    And R2 and E' found as P-110 (2) and (3) say
    When R2's files, the 0149Z log and E''s Windows launcher logs and gate records are read
    Then R2 has one parent and adds exactly its two files under runs/interrupted/
    And R2's launcher log was killed at its 4h0m0s hold deadline with the pwsh.exe path whole and ends with its seal
    And R2's gate record has no sha256 line at its end
    And the 0149Z log is unchanged and is the only top-level file of runs/ holding -7dbd9eb-
    And E' follows R2 on the first-parent chain and changes only DH-S-50.md
    And every Windows gate record of E' has a launcher log of its stamp with hold 6h40m0s, the pwsh.exe path whole and no set-up error
    And Superseded runs lists 7dbd9eb's launch 1 as a launch defect with no attempt and R2's run as interrupted attempt 1, not judged

  Scenario: Superseded launcher logs preserve the WSL pair
    Given the PR head with full history, origin/main fetched and the PR description
    When the runs tree at E is compared with the Superseded runs (P-92) block
    Then the three files from d898cc93 are unchanged at E
    And lanerun-win-8f5b58f-20261216T0659Z.txt is present unless listed as missing
    And the WSL launcher log and its inner log are both present or both absent
    And the block lists the three original records with their failing gates and self results
    And the block gives the hash of (L), whose diff adds exactly the present logs

  Scenario: The WSL launch defect on E' is filed without an attempt and the WSL lane starts wsl.sh
    Given the PR head with full history, origin/main fetched and the PR description
    When L and L2 are found and read and every top-level lanerun-wsl-9776dc1 launcher log and its inner log are read
    And lanediag --check runs by P-90 (C3)'s rule for the launcher
    Then L has one parent and adds exactly the two launchfail logs with their SHA-256 values
    And no file of the 0805Z launch is under runs/interrupted/ or carries a lanerun- name
    And L2 has one parent and adds exactly the two 0914Z logs with their SHA-256 values
    And each 0914Z log ends with a seal over every byte before it, after "lanerun: exit 3"
    And no file of the 0914Z run is under runs/interrupted/ or carries a launchfail- name
    And lanediag --check exits 0
    And the 0914Z log holds the unamended inner command and every other launcher log runs P-118 (3)'s inner command
    And each launcher log's outcome agrees with its inner log's, and each inner log runs wsl.sh with hold 3h55m0s
    And both WSL entries are marked in parts (a) and (b) of the E' listing and in no Earlier records line
