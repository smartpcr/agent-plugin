@story-harness:DSH-M5 @phase-harness-pin-lane-proof-recovery @stage-harness-pin-lane-proof-on-main @setup-inline
Feature: Harness Pin Lane Proof on Main (Stage 14.1)
  Stage 14.1 of harness:DSH-M5 is the lane proof of the M5 Cordis re-pin (#775)
  on main. Its PR adds only evidence commits E k and K to DH-S-49.md and lane
  files under docs/stories/harness-DSH-M1/evidence/runs/. Its lanes ended on E 3
  under P-174, and its description holds the "Lanes end (P-174)" block, so each
  scenario is read as P-174 (6) says (implementation-plan.md). Every check reads
  this clone's git history (full history, origin/main and the PR head fetched
  from origin) and the PR description through gh pr view, read-only; harness-gate
  is built from the PR head in a temporary worktree.

  Background:
    Given git is on PATH and this clone has full history
    And gh is signed in as Forge's agent
    And origin/main is fetched
    And Stage 14.1's merged PR "Harness Pin Lane Proof on Main" is found on origin/main and read with gh pr view
    And its head at merge h is fetched from origin and b is "git merge-base origin/main h"
    And the PR description holds the "Lanes end (P-174)" block, so P-174 (6)'s readings apply
    And L(k) is the line:
      """
      - Commit (c): Stage 2.6 merged as `e8757d148cdcd75627eb14743b75cb707e5b8749` (#775) with Windows attempt 1 on `a772ab28` only (implementation-plan P-138); the two-lane proof of the re-pin is Stage 14.1's lane records of its E, named in Stage 14.1's PR (Stage 14.1 E <k>).
      """
    And L(end) is the line:
      """
      - Commit (c): Stage 2.6 merged as `e8757d148cdcd75627eb14743b75cb707e5b8749` (#775) with Windows attempt 1 on `a772ab28` only (implementation-plan P-138); Stage 14.1's lanes ended at Windows attempt 1 on its E 3 `50a7f5fb` with nothing accepted (implementation-plan P-174), and the two-lane proof of the re-pin is the two qualifying lane records that Stage 17.1's PR names, on a commit that holds `e8757d14` (Stage 14.1 E 3).
      """

  Scenario: The re-pin lane proof PR is evidence commits plus lane files
    When "git diff --name-status b h" is listed
    And "git log --first-parent --no-merges --format='%H %ae %P' b..h" is read with each listed commit's name-status and -U0 diff
    And "docs/stories/harness-DSH-M5/evidence/DH-S-49.md" is read at E 1's one parent and at h
    And the subjects and ancestry of P "e8757d148cdcd75627eb14743b75cb707e5b8749", S "3c1706b6dd2d59b9b7443ae37ea68cbc5bab8511", S9 "f72d427dfcbf557948cc68531ac0fdf9a7703622" and S15 "975f3c46ab398502bab7bc90e3af33480b6ef680" are read against the final E
    Then the diff holds only "docs/stories/harness-DSH-M5/evidence/DH-S-49.md" and files under "docs/stories/harness-DSH-M1/evidence/runs/" or its "interrupted/" folder
    And every first-parent merge of b..h is a merge of origin/main, excluded under P-57
    And the commits that change DH-S-49.md are E 1, E 2 and E 3 in order and then K, each with one parent and listing only "M" for that file
    And E 1's -U0 diff removes exactly the bullet that starts "- Commit (c): one P-1 run each of" in the file at E 1's parent and adds exactly L(1)
    And each E k after E 1 removes exactly L(k-1) and adds exactly L(k), ending with "(Stage 14.1 E <k>)." byte for byte
    And K removes exactly L(3) and adds exactly L(end), and "git log --format=%H -S '(Stage 14.1 E 3).' h -- docs/stories/harness-DSH-M5/evidence/DH-S-49.md" prints E 3 alone
    And at h the Open items list holds exactly one line starting "- Commit (c):", L(end), and no line holding "one P-1 run each of" or starting "  commit (b), under"
    And every other listed commit has one parent and lists only "A" files under runs/ or "R100" moves from runs/ to runs/interrupted/, each named for a lane file of an E
    And no records commit exists and the last commit that adds files under runs/ is "e28f45aeb4c328c573f893140996637dc779093d", adding exactly "win-50a7f5f-20261222T0122Z.txt" and "lanerun-win-50a7f5f-20261222T0122Z.txt"
    And the subjects end "(#775)", "(#746)", "(#757)" and "(#779)" respectively and each ancestor check exits 0
    And the "Re-pin lane proof (P-138)" block names E 3 and K by full hash, each with Forge's gate row "gates: passed (P-169 (1))" whose quotes show P-169 (1) (a) to (c)

  Scenario: Both lanes prove the re-pin on E
    Given the committed lane records of the final E under "docs/stories/harness-DSH-M1/evidence/runs/" at h and the PR description
    When each lane's records of E are listed by "started" and their headers and "--- output ---" sections read
    And "harness-gate lanediag --check --out docs/stories/harness-DSH-M1/evidence/runs" runs with harness-gate built from h by "GOWORK=off go -C tools/harness-gate build"
    And the "Earlier records (P-138)" block is read
    And "git show <E>:src/harness/go.mod" is read
    Then the final E is E 3 "50a7f5fb7272cc25390b5827950d0f1dad71062c"
    And its only lane record is the complete Windows record "win-50a7f5f-20261222T0122Z.txt", Windows attempt 1, with E 3's full hash on its "commit:" line, a clean "tree:" line, "exit: 1" and the summary line "harness-gate: --keep-going: ran 14 of 14 gates, failed 2: coverage self"
    And no "wsl-" record and no session of E 3 exists
    And each fragment output in the "Lanes end (P-174)" block matches "git show" of that record and prints at least one line, for the fragments:
      | fragment                                                                                  |
      | FAIL src/harness/internal/world/ssh                                                       |
      | --- FAIL: TestThreeConcurrentStreams (                                                    |
      | coverage meta-data emit failed                                                            |
      | harness-gate: FAIL coverage                                                               |
      | --- FAIL: TestLanediagPassesItsTicketAndYields/the_queue_lock_is_busy_at_its_yield (      |
      | a yield at a busy queue changed state                                                     |
      | harness-gate: FAIL self                                                                   |
    And the "Accepted failures (P-45)" block reads "None"
    And the "Lanes end (P-174)" block names Stage 17.1 as the re-pin's two-lane proof (P-174 (4))
    And "lanediag --check" exits 0, though P-174 (6) does not require it
    And E's go.mod requires "github.com/smartpcr/agent-plugin/src/go v0.1.5"

  Scenario: The re-pin lanes ran under the lock in order and within their bounds
    Given the committed files under "docs/stories/harness-DSH-M1/evidence/runs/" at h whose names carry an E's sha7 and the PR description
    When every outer lanerun, lockbusy and lockturn log of an E is read with the PR's "Lock refusals (P-64)", "Earlier records (P-138)" and "Re-pin lane proof (P-138)" blocks
    Then each outer lanerun log of an acquired lane run kept under runs/ holds all seven lines of Q in Q's order, its command naming win.ps1 or wsl.sh of a worktree of E
    And each outer lanerun log under runs/interrupted/ holds an ordered prefix of Q
    And every lane launch on an E that the PR records has an invocation line holding "--lock C:\ProgramData\dsh-lanes\lanes.lock", "--ticket <sha7>-<lane>", "--wait 0s" and "--hold 240m", its ticket that of the E it is quoted under and of its --log, and each committed lane log of an E has its launch of the same E and lane
    And every quoted session launch has a "session started:" line, an invocation with the ticket of its E and lane, "--wait 0s" and "--hold 30m" for a BudgetEnv session or "--hold 45m" for a coverage session, and a "launcher exit:" line, and an acquired session log holds "lanerun: command" then the hold its invocation gives
    And every refused try holds no "lanerun: acquired after", "lanerun: command" or "lanerun: hold" line and holds the evidence of its exit
    And every session the "Lock refusals (P-64)" block quotes is marked "session refused", and every quoted session log that acquired the lock is in the "Earlier records (P-138)" block
    And no two sessions marked as interrupted or as a setup stop share a test and a record, and each has its exit evidence and end line
    And every outer lanerun and lockturn log that holds a "lanerun: build" line has its hash named in the "Lock refusals (P-64)" block
    And every launch or session on an E that acquired the lock, after the first, started later than the end line of the acquired one before it
    And every lane launch on an E is the one the retry order names at its start, Windows first and the first WSL launch after the Windows run it follows has settled, and no lane or session is started on an E after that lane's qualifying record or after the E ended
    And each refusal of an E is listed with its exit and case, the held ones of each E number at most six, and P-64 (4)'s stop holds at its earliest event
    And no two consecutive "-busy" logs share an E and a lane, and no lockturn log of exit 124 is stamped more than 60 s after the window end it names
    And no lane record, lanerun, lockbusy or lockturn file in "git diff --name-only b h" names the sha7 of a commit that is not an E of this stage
    And no "launcher started:" or "session started:" line of E 3, and no lockbusy or lockturn log carrying "-50a7f5f-", is later than "2026-12-22T03:01:03Z", the record's "ended:" time

  Scenario: E 1 ends unaccepted and the final E holds the budget repair
    Given E 1 "a87b5d9ae374834f5819462818adb560277aabcc" and the record commit "c089e21d"
    And S16 is the merge commit of the one merged PR with head "ws/harness-DSH-M5/phase-directory-search-budget-recovery-stage-budget-gate-temp-tree-under-the-gate-root"
    And S18 is the merge commit of the one merged PR with head "ws/harness-DSH-M5/phase-windows-lane-main-repair-recovery-stage-windows-lane-test-repairs-on-main"
    When "git diff --name-status c089e21d~1 c089e21d" and "git diff c089e21d h -- docs/stories/harness-DSH-M1/evidence/runs/win-a87b5d9-20261220T1210Z.txt docs/stories/harness-DSH-M1/evidence/runs/lanerun-win-a87b5d9-20261220T1210Z.txt" run
    And "git merge-base --is-ancestor <S16> <final E>" and "git merge-base --is-ancestor <S18> <final E>" run
    And the files under runs/ in "git diff --name-only b h" whose names carry "-a87b5d9-" or "-4892a5b-" are listed
    Then the first diff lists exactly "A" of those two files and the second prints nothing
    And the files carrying "-a87b5d9-" are exactly those two and "lockbusy-win-a87b5d9-20261220T0312Z.txt", "lockturn-win-a87b5d9-20261220T0405Z.txt" and "lockbusy-win-a87b5d9-20261220T0809Z.txt"
    And the final E is E 3 and both ancestor checks exit 0
    And the only file carrying "-4892a5b-" is "lockbusy-win-4892a5b-20261221T0029Z.txt", which the "Earlier records (P-138)" block names under a sub-heading "E 2 (P-165)" with the line "E 2 ends untried (P-165 (3)); nothing run, nothing accepted."
    And the "Earlier records (P-138)" block has a sub-heading "E 1 (P-149)" that quotes the 1730Z session whole, marked "session failed (P-149)", with "session started: 2026-12-20T17:30:30Z", an invocation holding "--ticket a87b5d9-win", "--wait 0s" and "--hold 30m", "launcher exit: 1" and the line "E 1 ends at Windows attempt 1 (P-149 (1)); nothing accepted."
    And no "Accepted failures (P-45)" entry names E 1
    And every BudgetEnv session quoted for a win- record of E 2 or E 3 that reached step 3 names TMP, TEMP and TMPDIR under its worktree root followed by "\.budget-tmp-", and no session quoted for a wsl- record names ".budget-tmp-" in a "step 3:" line
