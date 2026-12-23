@story-harness:DSH-M5 @phase-cloud-provider-lane-proof-recovery @stage-cloud-provider-lane-proof-on-main @setup-inline
Feature: Cloud Provider Lane Proof on Main
  Stage 17.1's PR proves Stage 4.2's integrated code (M5-TC-14) on both lane hosts.
  It adds no product code: only evidence lines in DH-S-51.md and lane files.
  The PRs are read live with gh and the committed files with git, both read-only.

  In these steps n is Stage 17.1's PR, h its live head, and b the merge base of h and
  origin/main. E is the commit the lanes ran on. A failed gate counts as passed only when
  P-194 sets every one of its failures aside: the test's file is outside E's diff and the
  test passed alone 3 of 3, or it is the pending search budget.

  Background:
    Given the GitHub preflight passes for PR #766 and for n, the one PR of branch "ws/harness-DSH-M5/phase-cloud-provider-lane-proof-recovery-stage-cloud-provider-lane-proof-on-main"
    And both PR descriptions are read live, each "Evidence comment <id>:" line checked by P-87 (3) (b) and replaced by that comment
    And this clone has full history, and origin/main and both PR heads are fetched at their live hashes
    And the "Cloud provider lane proof (P-163)" block records mode R, and E is the one commit that "(Stage 17.1 E 3)." picks

  Scenario: The cloud provider lane proof PR is evidence lines plus lane files
    Given b is "git merge-base h origin/main" and S42 and S21 are the merge commits GitHub gives
    When "git diff --name-status b h" and each first-parent commit of b..h are read
    Then every merge among those commits is a clean Forge merge of origin/main (P-57)
    And the PR changes only "docs/stories/harness-DSH-M5/evidence/DH-S-51.md" and adds files under "docs/stories/harness-DSH-M1/evidence/runs/"
    And "tools/harness-gate/coverage.go" loses only the fsprovider entry, or nothing because main removed that entry too (P-184 (2))
    And "DH-S-51.md" gains exactly the E 1, E 2 and E 3 lines, directly below each other, naming S42 and S21
    And each other commit has one parent and lists only what its kind may list
    And the commits that change only "DH-S-51.md" are E, E 2 "974675e98392b626ab764023486006bde3dddebd" and E 1 "88978caa8b4221f37ce9da0148ada1067e43d703", newest first, and each is the one commit that adds its own line
    And the last of them is the Records commit, with at most ten lane files and one "alone-" file for each qualifying record
    And every added file carries E's sha7, except the two superseded E 1 files and the two ended E 2 files, and the only tagged-provider files are each host's one transcript and its launcher log
    And P-200 (3) (b)'s scan prints "count 0" for the PR's added lines, each commit's added lines and the PR description

  Scenario: Both lanes prove M5-TC-14 on an E that holds Stage 4.2's squash commit
    Given the one complete gate record of E of each lane, committed at h
    When each record is read gate by gate against the "Other failures seen (P-194)" block and its "alone-" file
    Then PR #766's description says its own lane tries ended and its soffice figure moved to Stage 17.1
    And E holds S42, S16 "fb5e0f72", S18 and S21, with S18 and S21 the merges GitHub lists for their stages
    And each record shows E's full hash, a clean tree, 14 of 14 gates run, a valid seal and the exit its launcher log shows
    And every failure in a record is set aside by P-194, quoted with its line number in the P-194 block
    And each record passes the gates "cross-compile, modules, self, test", quoted in the "Cloud provider lane proof (P-163)" block
    And each test gate has an ok line for "internal/boot/builtin", home of TestCatalogueGolden, and no failure in either record is in a package of S42's diff
    And each record's coverage of "internal/testkit/fakesoffice/cmd/soffice" is at least 85%, or its figure is missing only by P-194 (4)
    And CoverageDebt at E and the debt lines of both records name neither "internal/testkit/fakesoffice/cmd/soffice" nor "internal/context/skill/fsprovider"
    And the block "Mis-started builds (P-199), no runs" shows one build that ran no test for each of "TestServerThatStopsReadingCannotHoldTheClient, TestStdioServerOutlivesStartup, TestShellProbeRunsUnderTheSessionPolicy, TestPreflightVersionFloorAndStartTimeout, TestRestrictedTokenCallsTools", and each then passed alone
    And the one "Re-pin two-lane proof (P-174 (4))" line names E, and E holds the re-pin "e8757d148cdcd75627eb14743b75cb707e5b8749"

  Scenario: The tagged provider tests pass on both hosts under the lane lock
    Given the tagged-provider transcripts of E and the launcher logs their invocation lines name
    When each transcript is split into its script, its run and its launcher lines
    Then each host has exactly one committed transcript, and it is a result by P-121 (2): exit 0 in both files and a step 5 line
    And the WSL transcript holds a sealed supervisor log that exited 0 with nothing left over, and its tree-state check prints 0
    And each ran on E with a clean tree through the lane lock, with ticket "<sha7>-<lane>", "--wait 0s" and "--hold 30m"
    And each prints an ok line with tests run for every package of the go list output the PR quotes, and no failure line
    And each launcher log took the lock exactly once
    And the PR quotes no other tagged-provider launch of E, and no two launches or pre-launch captures of a host share a number
    And each WSL launch is quoted below its one pre-launch capture, which names that launch's number and has its stamp
    And the two transcripts are the ones P-204 names, in commit "491ba9e1aec6f36b53dbebfffe5ae4647b4b9791" with nine other files, all unchanged at h

  Scenario: The cloud provider lanes ran under the lock within their bounds
    Given every file at h whose name carries E's sha7, and the "Lock refusals (P-64)" and "Earlier records (P-163)" blocks
    When the outer launcher log of each lane run of E is read
    Then each lane has at most three attempts on E, counted from every file of E as P-88 (3) counts them, and each run is complete: launcher log and gate record, and on WSL the inner log and a rehearsal record with exit 0
    And each outer log is sealed, names the lane lock and took it exactly once
    And each Windows outer log holds one hold line, exactly "lanerun: hold 6h40m0s"
    And E has no refusal: no "lockbusy-" or "lockturn-" file, every launch the PR quotes for E has its committed log, and the block counts 0
    And the WSL record of E is stamped later than the qualifying Windows record
    And no record of E is left to list in "Earlier records (P-163)"

  Scenario: Stage 17.1's records are the two-lane proof of Stage 5.2's and Stage 3.16's integrated code (P-180)
    Given S2 is the merge commit of PR #759, "e9fe714df95277c8b64b72dcfdddd29198415044", and S316 is that of PR #778
    When each lane's one qualifying record of E is read against the diffs of S2 and S316
    Then origin/main and E both hold S2 and S316
    And S316 changes nothing under src and tools but "src/harness/internal/testkit/fakessh/cmd/ssh/main.go", if that
    And no lane file of E holds "--- FAIL: TestRemoteWatchPollResyncsAfterADropBetweenPolls"
    And each record passes the gates "coverage, budget", quoted in the "Integrated proof of Stages 5.2 and 3.16 (P-180)" block
    And each test gate has a quoted ok line for "internal/world/ssh, internal/world/ssh/helper, internal/world/ssh/install, internal/world/ssh/remoteexec, internal/world/ssh/remotefs, internal/connect/mcp/fleet"
    And each record has a quoted coverage figure for "internal/connect/mcp/fleet", or its figure is missing only by P-194 (4)
    And no failure in either record is in a package of either diff
    And the block quotes each of these commands with its result, and closes with "Stage 17.1's qualifying records of E are the two-lane proof of Stage 5.2's integrated code (S2) and of Stage 3.16's (S316) (P-180)."

  Scenario: Stage 17.1's records are the two-lane proof of Stage 5.8's integrated code (P-185)
    Given Stage 5.8's commits "cf710b3cb5e45fef5d7e7f7439f81a709089db81" and "4894a60bd1a5cd20e4407c1c02c723b12884418a"
    When each lane's one qualifying record of E is read against the diff of the first
    Then E holds both commits
    And at E persisted.notes holds, directly after "schedule/seen 0->1", the lines "subagent/started 1->1 4c62226a, subagent/started 1->1 362eb8eb, approval/asked 2->2 c4742aca, grant/created 1->1 567af466, browser/state 0->1 9304a1a9" in that order, each as it was at the second commit, and then "workflow/run-start 1->1 32cb1c65"
    And each record passes the gates "coverage, budget", quoted in the "Integrated proof of Stage 5.8 (P-185)" block
    And each test gate has a quoted ok line for "internal/session/store/allevents, internal/delegate/workflow/tools, internal/delegate/workflow/engine, tools/catalog"
    And no record holds "--- FAIL: TestInventory", and no failure in either record is in a package of that diff
    And the block quotes both ancestry checks and the seven notes lines, and closes with "Stage 17.1's qualifying records of E are the two-lane proof of Stage 5.8's integrated code (P-185)."

  Scenario: Stage 17.1's records cover PR #766's review-crew commits (P-182)
    Given S42 is "2aa2af6dbbb4272706ccd8e796bfeb8e1bc92c2f" and PR #766's head is "80b9f7d772ef1906c52bdc90bf4fb36835fb0bde"
    When the seven review-crew commits of P-182 are read with git
    Then S42 has the tree of that head, and E holds S42
    And each of the seven has one parent, the author "forge-architect@local" and the review-comment subject
    And their only .go files that are not tests are "src/harness/internal/testkit/vendorlog/vendorlog.go" and "src/harness/internal/testkit/fakessh/cmd/ssh/main.go"
    And each record passes the gates "coverage", quoted in the "Review-crew commits of PR #766 (P-182)" block
    And P-182 (4) (c)'s grep finds no failure of their packages in either record
    And the block's items (e1) to (e6) hold each command with the output and exit code found here
