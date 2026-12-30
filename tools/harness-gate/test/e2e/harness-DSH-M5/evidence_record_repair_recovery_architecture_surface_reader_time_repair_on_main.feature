@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-architecture-surface-reader-time-repair-on-main @setup-inline
Feature: Architecture Surface Reader Time Repair on Main (Stage 22.17, P-268)
  The surface reader followed a stored value anew for every call site, so the modules gate took hours.
  It now works out once what a stored value can hold and adds the same edges. C is the proof commit of
  the stage's PR and B its merge base with origin/main. The 23 long runs of C are read from the
  committed copies of their sealed run records (P-268 (2) (t5)); no reader is started on a repository
  tree and no modules gate is run. The trace's own test, the Git and PR reads and the look for Stage
  7.5's runner are live. A missing gh, network, lane machine or full history fails, never skips.

  Scenario: The repaired reader gives the same bytes for every build tag
    Given the sealed t1 run records of C, in which the readers of B and C read src/harness of c7ed00bc3 on the Windows lane machine and in its WSL distribution
    When the records are read for the default tag, dsh_bedrock, dsh_vertex, dsh_azure and dsh_testupdatekey
    Then there are twenty, each with a last line that fits its bytes, exit 0 and the expected reader, tree, host and tag
    And on each host the two files of every tag have the same byte count and SHA-256

  Scenario: The tree that took 70 minutes is read in minutes with the same bytes
    Given the sealed t2 run record of C, in which C's reader read src/harness of 38869fa0c3cb8f1fa0b9200b77e4aee616117516 on the Windows lane machine for the default tag
    When its started and ended lines and its output line are read
    Then the run ended with exit 0 within 15 minutes
    And its file has 9562526 bytes and the SHA-256 A38275644AB09A552941979319C61B4E3B05F80AB206DFBA9788FB76EC31382B

  Scenario: A stored value shared by many call sites is traced once
    Given the fixture with a cycle of stored values and many call sites and its committed edges.golden
    When TestStoredValuesAreTracedOnce runs in ./surface/ without -update
    Then it exits 0 with one PASS line and leaves the fixture and the golden file as committed
    And the edges of the new trace and those of the direct trace each equal the golden file's lines, one through the cycle among them
    And the new trace visits at most the test's bound of keys and the direct trace more

  Scenario: The modules gate ends within 30 minutes on both hosts
    Given the sealed t4 run records of C, in which the gates through modules ran in a clean checkout of C on the Windows lane machine and in its WSL distribution
    When the gate lines of both records are read
    Then each run exited 0 and printed ok for surface.Read and for the architecture rules of all five tags
    And each has one PASS modules line with at most 30 minutes
    And a lane as slow as win-50d2e0e-20261228T0835Z.txt with these times in modules and in self ends inside 400 minutes with self inside 110

  Scenario: Stage 7.5's unattended runner is ended and starts no lane (P-268 (8) (a), (b))
    Given the PR's Surface reader repair (P-268) block and the lane machine after this stage's first step
    When the block's entry about the runners is read and the marks of P-268 (8) (a) are applied to the processes of Windows and of the WSL distribution
    Then the entry names s75-i6 with ecfa5c96, s75-i7 with 2b9bc1fe and any later runner that was found, each with its script, its commit or none yet and the last lines of its runner.log
    And the fields of every process it lists as ended fit the mark it names
    And no process of either host has both the pid and the creation time of one listed as ended
    And the marks select no process of a commit without R268
    And a process that only has a path of Stage 7.5 in its command line, one of another owner, one that uses an ended pid again and a runner on a commit that holds R268 are not selected, and a runner created after the merge of R268 that still waits for a commit is
    And every process it lists as ended has all the fields that P-268 (8) (a) asks for, except the creation time of parent pid 42640 in the entry of Windows pid 166072, which says that it is not recorded and not recoverable
    And on changed copies of the entry this check fails when that explanation or any other field of pid 166072 is missing, when its pid, creation time, parent pid or mark is another one, and when any other process lacks its parent's creation time

  Scenario: Only the reader changes and the proof is quoted on the pushed commit
    Given this stage's PR head X with origin/main fetched, M its merge base with origin/main, and the PR's Surface reader repair (P-268) block with its proof commit C and B
    When the paths from M to X, the ancestry of C, the reader paths from C to X and the merge base of C with origin/main are read
    Then the file of each commit from M to X that meets every rule of P-269 (6) for a gatefail commit is left out, and no other gatefail file is there
    And on planted commits the same check leaves out a valid record of the six tests, one of the time limit and two in one stage, and fails for a record that breaks any one rule, for a third one and for one that a later commit changed
    And every path that is left, without this stage's e2e files, starts with tools/harness-gate/surface/
    And C is an ancestor of X and no reader path changed from C to X
    And the merge base of C with origin/main is B
    And ten t1 records have B as reader, the other thirteen records have C, and both t4 records have C as tree
    And the block quotes for C the ten equal pairs of hashes, the hash and the time of 38869fa0 and the modules line of both hosts, as the records have them
    And the block quotes the 23 run records with the peak memory of each run, equal to the suite's committed copies
