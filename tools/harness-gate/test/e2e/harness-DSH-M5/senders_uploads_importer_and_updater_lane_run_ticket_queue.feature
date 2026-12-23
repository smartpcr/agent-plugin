@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-lane-run-ticket-queue @setup-inline
Feature: Lane run ticket queue
  harness-gate lanerun --lock takes the shared lane lock in the first-come order of a
  ticket queue beside the lock (P-90 (C)): a queue lock guards state and the tickets,
  the oldest live ticket is the head with a 5-minute handover window, --turn-follows
  keeps the turn for a diagnosis, and the exits 124 (another ticket's turn) and 125
  (the queue lock busy for 10 s) start nothing. lanediag passes its ticket, yields its
  turn on every way out and counts a queue-busy diagnosis as no attempt.

  Scenario: The queue hands the lane lock over in first-come order and never loses a release
    Given this stage's branch
    When "GOWORK=off go -C tools/harness-gate test -count=1 -run 'LaneQueue' ./..." runs on Windows and in the lane machine's WSL distribution
    Then it reports "ok" on both, with every test it selects passing and only its helper process skipping
    And each behaviour passes in its named test on both hosts:
      | behaviour                                                                                                                                                  | test                                        |
      | a try made while a holder is releasing gets no exit until the holder lets the queue lock go and never sees the lane lock held with state released          | TestLaneQueueSerializesTheHandover          |
      | a stale release writes nothing and state still names the newer holder                                                                                      | TestLaneQueueStaleReleaseWritesNothing      |
      | a killed holder's release is written by the next try and the window counts from it                                                                         | TestLaneQueueRecoversAKilledHolder          |
      | a try that waits 10 s for the queue lock exits 125 with its build and queue-busy lines, no queue line, nothing started and state and every ticket unchanged | TestLaneQueueBusyAtATryStartsNothing        |
      | a release that waits 10 s writes release unrecorded, closes the lane lock and keeps its run's exit, 0 or the gate's code                                   | TestLaneQueueBusyAtAReleaseKeepsTheRunsExit |
      | tickets A, B and C, each claiming inside its own window, take the lock in that order                                                                       | TestLaneQueueKeepsFirstComeOrder            |
      | when A's and B's windows end unclaimed each ticket is removed at its window end and C takes the lock after B's window ends                                 | TestLaneQueueLapsesUnclaimedWindows         |
      | after A's probe releases with --turn-follows only A's runs take the lock, B's tries exit 124 naming A, and B takes the lock after A's yield or A's window  | TestLaneQueueKeepsADiagnosisTurn            |
    And the built harness-gate lanerun hands a lane lock under a temp directory to tickets A, B and C in the order they were refused, each other try exiting 124 naming the head
    And a built lanerun whose queue lock another lanerun holds exits 125 after 10 s with "lanerun: build <hash>" first and "lanerun: queue busy after 10s", no queue line, nothing started and state and every ticket byte-identical

  Scenario: lanerun names its build and its turn
    Given this stage's branch
    When "GOWORK=off go -C tools/harness-gate test -count=1 -run 'Lanerun' ./..." runs
    Then it reports "ok", with every test it selects passing and only the tests that skipped before this stage skipping
    And each behaviour passes in its named test:
      | behaviour                                                                                                  | test                                           |
      | --lock without --ticket exits 120 with its lock error line and starts nothing                              | TestLanerunNeedsATicketWithALock               |
      | a build without vcs.revision and one with vcs.modified=true each exit 120 with their line, starting nothing | TestLanerunRefusesABuildWithoutACleanRevision  |
      | the first log line of a run, of an exit 124 and of an exit 125 is lanerun: build <hash>                    | TestLanerunWritesItsBuildLineFirst             |
    And every lanerun test existing before this stage still exists, passed, and changed at most as step 7 allows
    And the built harness-gate lanerun with --lock and no --ticket, built without vcs.revision, and built from a modified tree each exits 120 with its "lanerun: lock error:" line, starts nothing and makes no queue folder
    And the built lanerun's log of a run, of an exit 124 and of an exit 125 starts with "lanerun: build <the commit it was built from>"
    And the built lanerun's exit 124 names "lanerun: turn of <sha7> <lane> until <window end>" and every live ticket oldest first

  Scenario: lanediag counts a queue-busy diagnosis as no attempt and keeps final verdicts final
    Given this stage's branch
    When "GOWORK=off go -C tools/harness-gate test -count=1 -run 'Lanediag|LaneAttempts|Check' ./..." runs
    Then it reports "ok", with every test it selects passing and only the tests that skipped before this stage skipping
    And each behaviour passes in its named test:
      | behaviour                                                                                                                                                  | test                                        |
      | own+queue-busy, undiagnosed+queue-busy, load+queue-busy and queue-busy alone give their verdicts in P-90 (C3) (b)'s order                                  | TestLanediagOrdersQueueBusyClasses          |
      | after an a1 of run queue-busy lanediag starts a2, --check exits 0 and laneAttempts counts only a2                                                          | TestLanediagRetriesAfterAQueueBusyDiagnosis |
      | after an a1 of run not-load-interrupted a second lanediag exits 2 verdict final and a committed a2 fails --check                                           | TestLanediagKeepsAFinalVerdictFinal         |
      | two consecutive run queue-busy files make --check exit 1 naming the second                                                                                 | TestLanediagCheckBoundsQueueBusy            |
      | a probe exit 124 is class undiagnosed                                                                                                                      | TestLanediagTreatsATurnRefusalAsBusy        |
      | every outer lanerun --lock holds --ticket and --turn-follows, every way out yields the turn, and a refused or busy yield leaves state byte-identical       | TestLanediagPassesItsTicketAndYields        |
      | the WSL supervisor command inside the outer one holds neither flag and equals the existing expectation                                                     | TestLanediagWSLDiagnosisCommand             |
    And TestLanediagWSLDiagnosisCommand is unchanged by this stage's commit
    And every lanediag test existing before this stage still exists, passed, and changed at most as step 7 allows

  Scenario: The queue stage changes only the launcher and its diagnosis
    Given this stage's PR head with "origin/main" fetched and its PR description read through "gh pr view"
    When the stage's changed files are listed with Forge's clean merges of main excluded and the diff of "tools/harness-gate/gates.go tools/harness-gate/lanerun_test.go tools/harness-gate/lanediag_test.go" is read
    Then the list names only files of step 1's list, none under "tools/harness-gate/lanes/" and no lane record
    And the gates.go diff is empty
    And the diff of lanerun_test.go and lanediag_test.go adds no "t.Skip" and removes no "func Test" line
    And every test existing before this stage changes only as step 7 allows and as the block names
    And the "Ticket queue (P-90 (C))" block names S, each changed file and each new test with its result on Windows and WSL
