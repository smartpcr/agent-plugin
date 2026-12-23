@story-harness:DSH-M5 @phase-external-children-client-tools-connectors-and-authored-plugins @stage-claude-code-and-codex-children @setup-inline
Feature: Claude Code and Codex children
  Stage 5.2 (DH-D-SUBAGENT-7, DH-D-SUBAGENT-8, P-58): the codex and
  claude-code providers run Codex and Claude Code as subagents, the acp and
  dsh-sdk providers mount from a layer, and subagent/settled records an
  external child's usage and how its start was confined. Each scenario runs
  the real subagent manager in this process over real children:
  service:stub-children (testkit/stubchildren: the Codex stand-in,
  claudestandin and stubacp in one program) built into a temp dir and named
  by the provider's child-command setting, never PATH, and a dsh built from
  this checkout (testkit/dshbin) on a temp home. Nothing is skipped.

  Scenario: Codex usage settled into the parent
    Given the stub-children program is built into a temporary directory
    And a root agent "lead" under the real subagent manager on an in-memory session store
    And the Codex stand-in scripted to answer "done" and emit usage 120 in, 40 out
    And lead's token total is 0
    When lead delegates a task to the Codex stand-in and the delegated task finishes
    Then the run settles "completed" with the answer "done" under provider "codex"
    And lead's subagent/settled record carries usage 120 in, 40 out and 160 total
    And lead's token total rises by 160
    And the stand-in ran one unsaved thread of approval policy "never" whose prompt is the task

  Scenario: Claude Code child cancel cleans up
    Given the stub-children program is built into a temporary directory
    And a root agent "lead" under the real subagent manager on an in-memory session store
    And claudestandin replaying "no-result.jsonl" and then sleeping mid-answer
    When lead delegates a task to claudestandin
    And claudestandin reports it is sleeping mid-answer
    And the parent cancels the run
    Then the run settles "aborted" with the diagnostic "stopped: parent", no output and cleanup "ok"
    And procwait sees no process of the stand-in survive within 20 seconds

  Scenario: Codex approval reaches the person
    Given the stub-children program is built into a temporary directory
    And a root agent "lead" under the real subagent manager on an in-memory session store
    And lead's person answers each approval on channel "ui" with "denied"
    And the Codex stand-in scripted to ask to run "make clean" and then answer "done"
    When lead delegates a task to the Codex stand-in in mode "ask"
    Then the person is asked once, for the child's session, to approve "make clean" from origin "codex"
    And the stand-in receives the decision "decline" and records no command run
    And the run settles "completed" with the answer "done" and Codex's declined-request line

  Scenario: ACP and dsh-sdk children mount from a layer (P-58 (2))
    Given the stub-children program is built into a temporary directory
    And the dsh binary is built with tags "testhook"
    And a temporary dsh home whose sdk profile routes the fake model to a loopback server answering "sdk done"
    And a user layer that mounts subagent.acp over stubacp answering "acp done" and subagent.sdk-child over that dsh behind the tool.subagent targets "acpkid" and "sdkkid"
    When the layer is booted without --safe and lead's model sends one task to each target
    Then both runs settle "completed" with subagent/started naming providers "acp" and "dsh-sdk" in that order
    And the targets answer "acp done" and "sdk done"
    And the host's sandbox seam planned 2 child starts
    When the same layer is booted with --safe and lead's model sends one task to each target
    Then both delegations are refused "subagent/unavailable"
    And no child process was started: the seam planned none, lead's log has no subagent/started record and stubacp never ran

  Scenario: The settled record says how the external run was confined (P-58 (3))
    Given the stub-children program is built into a temporary directory
    And a root agent "lead" under the real subagent manager on an in-memory session store, its fake model answering "done"
    When the Codex stand-in runs once under a plan the host confirms unconfined, once under a test sandbox seam whose stage confirms full, and a local child runs, each to its settlement
    Then the unconfined run's subagent/settled record holds confined "by-product"
    And the seam's run's subagent/settled record holds confined "full"
    And the local run's subagent/settled record has no confined field
    And "GOWORK=off go -C src/harness test -count=1 ./internal/session/store/allevents" passes
    And persisted.notes holds exactly one "subagent/settled 1->1" line, whose hash is persisted.golden's subagent/settled hash

  # service:repo-files: the rows below read PR 759's description with gh, the
  # git history of this full-history checkout and the records committed under
  # docs/stories/harness-DSH-M1/evidence/runs/; the crew-fix and fleet rows
  # also run go in fresh detached worktrees. A shallow clone fails
  # "fail (preflight: full-history checkout)".

  @repo-files
  Scenario: Both lanes prove the stage on the head holding Stage 3.12's repairs (P-71)
    Given a full-history checkout with origin/main fetched and PR 759's head, squash commit and description read with gh
    When S, S9, M, E, N and the records commit are read from origin/main's log and the PR's blocks
    Then E is "388d5f91" and the records commit is "729f1497", as the "Lanes end (P-140)" block sets them
    And M holds S, its first parent lacks S, and it is a clean Forge merge or an agent merge of exactly the "Agent merge (P-66 (3))" block's files
    And E is a single-parent forge-engineer@local commit with a change, never M, f1498b86, FR or FRb, holding S9, N, M, c41ad80e, a7219175, f1498b86, FR and Rf
    And N adds only its lanebase note naming S9, FR and Rf, and E holds that note unchanged
    And the E entry names a7219175 and its cause "Review fix of 943d539 (P-134)", Forge's gates on E passed and no "P-101 (5) only (P-106 (4))" label is given to E
    And E's coverage.go holds no soffice entry, a7219175's numstat is "0 1 tools/harness-gate/coverage.go" and the "Main repairs (P-99)" block's six-test check exits 0
    And FR and FRb lack S9 and are listed "not E (lacks S9, P-113)", and no lane record names c41ad80e or 9ed10c7a on its commit line
    And every first-parent commit from E to the head is a clean Forge merge, a runs/ log commit of E or of a candidate E superseded, or after the records commit a lanes-end fix or a crew fix
    And every first-parent commit from M to 729f1497 has one row in the "Stage 5.2 lanes (P-71)" block's commit tables, oldest first, with git's parents, trees and name-status lines, each clean merge ungated, each refusal, record or gate-run log commit with no Forge result and each other iteration commit, E included, with the Forge result of its own iteration
    And the "Lock refusals (P-64)" block holds at most 6 held refusals of E within 1440 minutes, matching the committed refusal logs, each launcher build lying between Q 975f3c46 and origin/main and each holder named by the refusal's sealed log and holding at its stamp
    And every lockbusy, lockturn and outer lanerun log the PR adds is listed under the commit it refused with its holder and its build, "build: none (pre-rollout)" before Q at the blob its commit added, the c41ad80e and 9ed10c7a refusals not counted on E
    And each run of E in runs/ has an outer lanerun log holding "lanerun: lock C:\ProgramData\dsh-lanes\lanes.lock" and one "lanerun: acquired after <s> s" with <s> below 1, and a WSL inner log of E has its outer log and takes no lock

  @repo-files
  Scenario: Stage 5.2's diff touches `coverage.go` only by P-99's deletion
    Given a full-history checkout with origin/main fetched and PR 759's head, squash commit and description read with gh
    When the stage's tools/harness-gate diff is listed from origin/main's last merged commit to the head, with Forge's clean merges of main excluded
    Then it names nothing, or only "tools/harness-gate/coverage.go" with numstat "0 1"
    And the stage's only own commit touching tools/harness-gate is a7219175, whose -U0 diff deletes the "testkit/fakesoffice/cmd/soffice" line and adds none

  @repo-files
  Scenario: N's `tools/harness-gate` run is proved by Forge's section or a passing `gatetest-` log (P-130)
    Given a full-history checkout with origin/main fetched and PR 759's head, squash commit and description read with gh
    When E's Forge result is read from the "Stage 5.2 lanes (P-71)" block and E's gate-run log commits are listed from E to the head
    Then E's test log quotes no tools/harness-gate section, at most two "gatetest-388d5f9-" logs exist and exactly one, the later, passes under P-124 (3) within 1800 seconds
    And each of E's gate-run logs is added alone by a single-parent commit
    And the "Main repairs (P-99)" block lists every Stage 5.2 gatetest log under its candidate with its pid, verdict, commit, tree, ended, exit, root line, started and elapsed seconds matching the file
    And every lane record and lockbusy or lockturn log of E is stamped no earlier than the passing log's ended line
    And no superseded candidate's log qualifies E, and "gatetest-0671f13-20261219T1309Z.txt" is the only log of N, byte-identical to d0f83191's and listed "non-passing; superseded by 943d5396 (P-134)"
    And no first-parent commit from N to the head other than a clean Forge merge has an empty diff

  @repo-files
  Scenario: A review fix after green gates is a new candidate that supersedes N (P-134)
    Given a full-history checkout with origin/main fetched and PR 759's head, squash commit and description read with gh
    When the "Review fixes (P-134)" block is read and each review fix it names is checked against git
    Then the block names "943d5396c0a6efe8a3889671e0263ea27ec7481b" as the review fix that supersedes N "0671f136"
    And each review fix has one parent and the author forge-engineer@local, descends from N and keeps N's lanebase note and Rf's fleet_branches_test.go unchanged
    And each review fix changes only M or A lines under src/harness/ or docs/, outside runs/ and tools/harness-gate, each file listed with the finding it fixes, and 943d5396 exactly its six M lines
    And every first-parent commit from N to each review fix's parent is a clean Forge merge, a gate-run log commit, an earlier candidate or a refusal or record commit
    And the "Stage 5.2 lanes (P-71)" block names E's cause as the review fix of the candidate E superseded, and no commit after 729f1497 is named in the "Review fixes (P-134)" block or is E

  @repo-files
  Scenario: Review-crew fixes are named and tested on the squash commit, never candidates (P-134 (5))
    Given a full-history checkout with origin/main fetched and PR 759's head, squash commit and description read with gh
    When the first-parent commits from N to the head are read and each package a crew fix changes is checked in a fresh worktree of the squash commit
    Then every forge-architect@local commit from N to the head lies after the records commit 729f1497, is not E and is not named in the "Review fixes (P-134)" block
    And every first-parent commit after 729f1497 is a clean Forge merge, a lanes-end fix the "Lanes-end fixes (P-140)" block names, or a crew fix of P-134 (5d)'s shape, none changing tools/harness-gate or fleet_branches_test.go
    And each changed Go file's selection is read from the untagged and "-tags scenario" go list of its package
    And each package's go vet and go test -json exit 0 with no test's final action "fail", every changed test file passing a test or reading "compiled and vetted only"
    And exactly one comment of PR 759 begins with "Crew fixes index (P-144)", each of its lines names an existing comment of PR 759 that begins with that heading, each heading once and each block's parts 1 to n in order, and the "Crew fixes (P-134 (5))" block those comments publish names each commit after 729f1497 once, oldest first, holds no command output, every output part fits 60,000 characters and rebuilds to its stated sha256 and count, each rerun reproduces its published exit code and output, and its selections and verdicts are the ones the published outputs give

  @repo-files
  Scenario: Windows attempt 1 on `388d5f91` ends Stage 5.2's lanes (P-137, P-140)
    Given a full-history checkout with origin/main fetched and PR 759's head, squash commit and description read with gh
    When "win-388d5f9-20261219T1954Z.txt" is read at the head, the runs/ tree is listed and the "Earlier records (P-111)", "Lock refusals (P-64)", "Lanes end (P-140)" and "Lanes-end fixes (P-140)" blocks are read
    Then the record's trailer is "sha256: 1c2b31e4ac0f6347526f3e933484e027c211f5cf90ac7c2973a2d2d672ced2d2" and seals the record, whose only failed gates are coverage and budget
    And the coverage gate's only failure is the world/ssh binary failing "TestRemoteWatchPollResyncsAfterADropBetweenPolls", and the budget gate's only top-level failure is "TestBudgetDirSourceFirstMatches"
    And the "Earlier records (P-111)" block holds session (a)'s try 1 refused with "launcher exit: 121" and its try 2 failing 3 runs with "launcher exit: 1", and session (b) "not run (P-137 (3) (d))"
    And attempt 1 is listed "not qualifying, not covered, not accepted (P-140)" and nowhere as "covered attempt"
    And the "Lock refusals (P-64)" block lists "lockbusy-win-388d5f9-20261219T1814Z.txt" and session (a)'s try 1 marked session, with held refusals 2 of 6
    And the runs/ files whose names hold "388d5f9" are exactly E's gatetest, lanerun, lockbusy and win files, and no commit adds a runs/ file after 729f1497
    And the "Lanes end (P-140)" block names E, the record, 729f1497, both tries of (a), (b) not run, the counts and its closing sentence
    And the "Lanes-end fixes (P-140)" block lists exactly the forge-engineer@local commits after 729f1497, oldest first, each of P-140 (1a)'s shape, the newest one's Forge result passed
    And the "Stage 5.2 lanes (P-71)" block still names E and 729f1497, no lanes-end fix is named there or in the "Review fixes (P-134)" block, and no "Accepted failures" block names a record of 388d5f91

  @repo-files
  Scenario: Fleet repair FR adds one test file and supersedes `f1498b86` (P-111)
    Given a full-history checkout with origin/main fetched and PR 759's head, squash commit and description read with gh
    When FR, B and Rf are read from the "Main repairs (P-99)" block and FR's diff and the records of f1498b86 are read
    Then FR adds only fleet_branches_test.go, each corrective commit changes only that file, and from B to Rf the fleet package gains only it
    And f1498b86 is an ancestor of FR and Rf, only "win-f1498b8-20261217T0552Z.txt" names it on its commit line, and that record and its lanerun log are the blobs 660dff2c added
    And the "Stage 5.2 lanes (P-71)" block lists f1498b86 as superseded with that record causing FR, and N's lanebase Rf is the block's "Rf at N"
    And "GOWORK=off go -C src/harness test -count=1 -v -run '^TestFleetBranch' ./internal/connect/mcp/fleet" passes on Rf with no skip
    And P-111 (2)'s profiles of B and Rf give the figure the block records, at least 15, over exactly the block's newly covered blocks, citing no go tool cover -func line
