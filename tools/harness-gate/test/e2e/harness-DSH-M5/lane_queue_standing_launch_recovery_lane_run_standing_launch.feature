@story-harness:DSH-M5 @phase-lane-queue-standing-launch-recovery @stage-lane-run-standing-launch @setup-inline
Feature: Lane run standing launch
  harness-gate lanerun --lock --ticket --stand <d> (P-172 (1)) keeps its ticket through
  busy and turn refusals, tries again every laneLockPoll (30 s) until d has passed and
  claims its own turn. A stand that ends without the lock prints "stood" and "last try
  at <stamp>" and exits 121 or 124 as its last try was refused; a busy queue lock is
  still exit 125 at once; bad --stand values are usage errors. The stage changes only
  the launcher.

  Scenario: A standing launcher keeps its place and claims its own turn
    Given this stage's branch head
    When "GOWORK=off go -C tools/harness-gate test -count=1 -v -run '^TestLanerunStand(sThroughABusyLock|sThroughAnotherTicketsTurn|KeepsAnEarlierTicket|LogsOnlyChanges)$' ./..." runs on the Windows lane host and in the lane machine's WSL distribution
    Then it exits 0 on both with four "--- PASS" lines and no "--- FAIL" line
    And each behaviour passes in its named test on both hosts:
      | behaviour                                                                                                                                                              | test                                       |
      | a standing launch behind a busy lock acquires after the release and runs its command, writing exactly one standing: ticket line and an acquired after line, its ticket removed | TestLanerunStandsThroughABusyLock          |
      | a standing launch behind another ticket acquires only after that ticket's run, in first-come order, and its log names that ticket in a standing: turn of line          | TestLanerunStandsThroughAnotherTicketsTurn |
      | a ticket written by an earlier refused try keeps its first stamp, which the standing: ticket line prints                                                               | TestLanerunStandKeepsAnEarlierTicket       |
      | an unchanged holder over many tries yields one pair of queue lines                                                                                                     | TestLanerunStandLogsOnlyChanges            |
    And a built harness-gate lanerun standing for 2m0s behind another lanerun's lane lock under a temp directory acquires after the release and runs its command, logging "lanerun: stand 2m0s" right after its lock line, exactly one "lanerun: standing: ticket" line, an "lanerun: acquired after" line and no "lanerun: last try at" line, and its ticket is removed

  Scenario: A stand that ends without the lock exits as one refusal, and bad values are refused
    Given this stage's branch head
    When "GOWORK=off go -C tools/harness-gate test -count=1 -v -run '^TestLanerunStand(EndsWithoutTheLock|QueueBusyExitsAtOnce|Usage)$' ./..." and then "GOWORK=off go -C tools/harness-gate test -count=1 -run 'LaneQueue|Lanerun|Lanediag|LaneLock' ./..." run on the Windows lane host and in WSL
    Then both exit 0 on both hosts with no "--- FAIL" line
    And each behaviour passes in its named test on both hosts:
      | behaviour                                                                                                                                                                          | test                                 |
      | a stand against a lock held throughout exits 121 with stood, last try at and not acquired within in that order, keeping its ticket; against another ticket's turn it exits 124 with stood, last try at, turn and queue lines | TestLanerunStandEndsWithoutTheLock   |
      | a busy queue lock gives exit 125 at once with no stood or last try at line and state and every ticket byte-identical                                                                 | TestLanerunStandQueueBusyExitsAtOnce |
      | a launch that acquires writes no last try at line                                                                                                                                  | TestLanerunStandsThroughABusyLock    |
      | --stand 0s, --stand 24h1m0s, --stand with --wait 1s and --stand without --lock each exit 2 with no log file                                                                        | TestLanerunStandUsage                |
    And every test existing before this stage passes on both hosts with every assertion and case it had
    And a built harness-gate lanerun standing for 2s against a lane lock held throughout exits 121 with "lanerun: stood 2s without the lock", "lanerun: last try at <stamp>" and "lanerun: not acquired within 2s" in that order, keeping its ticket and running nothing
    And a built harness-gate lanerun standing for 2s against another ticket's turn throughout exits 124 with "lanerun: stood 2s without the lock", "lanerun: last try at <stamp>", "lanerun: turn of <sha7> <lane> until <window end>" and "lanerun: queue <tickets>" in that order
    And in both, the "last try at" stamp parses with laneQueueStamp and lies between the start of the launch and the launcher's exit
    And the built harness-gate lanerun with "--stand 0s", "--stand 24h1m0s", "--stand 1m --wait 1s" and "--stand 1m" without "--lock" each exits 2 with the usage line and no log file

  Scenario: The standing-launch stage changes only the launcher
    Given this stage's PR head with "origin/main" fetched and its PR description read through "gh pr view"
    When the stage's changed files are listed with Forge's clean merges of main excluded and the diff of "tools/harness-gate/lanerun_test.go tools/harness-gate/lanequeue_test.go tools/harness-gate/lanequeue.go" is read
    Then the list names only files of the first step's list, none under "tools/harness-gate/lanes/", no "lanediag.go", no "gates.go" and no lane record
    And the test diffs add no "t.Skip" and remove no "func Test" line
    And the lanequeue.go diff leaves the bodies of "keepTicket", "lapses", "settle", "decide", "releaseLaneQueue" and "yieldLaneTurn" unchanged
    And the "Standing launch (P-172)" block names Q, each changed file and each new test with its result on Windows and WSL
