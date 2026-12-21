@story-harness:DSH-M5 @phase-windows-lane-main-repair-recovery @stage-windows-lane-test-repairs-on-main @setup-inline
Feature: Windows Lane Test Repairs on Main (Stage 18.1, P-164 (2))
  Stage 18.1 repairs the four failures of Stage 3.11's Windows attempt 1 on main: TestBudgetLaunchToURL's
  socket under a long TMP, internal/ui/transcript under 85%, the stub tree case of internal/testkit/web and
  the preview problem notice. "This stage's PR head" is the head of the stage's pull request, found by its
  branch with gh pr list (or, without gh, the local ref of that branch). The go commands run in a fresh
  git worktree of that head; its PR description is read as P-87 (3) (a) to (c) reconstruct it.

  Scenario: The budget test's home keeps `dsh web`'s socket within the 107-byte limit, at the boundary
    Given this stage's PR head, checked out in a fresh git worktree
    When the socket regression runs as "GOWORK=off go -C src/harness test -count=1 -v -run '^TestLaunchHomeKeepsTheSocketShortUnderALongTemp$' ./test/bench/web"
    And the same command runs again with TMP, TEMP and TMPDIR set to a directory of more than 63 bytes
    And "git diff origin/main...HEAD -- src/harness/test/bench/web" is read in that worktree
    Then the run exits 0 with its "--- PASS:" line, a "--- PASS:" line for each of its three cases and no "--- FAIL:" line
    And a 63-byte base gives a worst-case socket path of exactly 107 bytes, and the runner's temp directory one of at most 107 bytes or the refusal
    And under the long temp directory the run exits 0 the same way, its runner temp case taking the refusal that names the base's length and 63
    And the diff makes launch take its home only from shortLaunchHome(os.TempDir()) before its clock starts, failing with the helper's error before dsh is spawned
    And shortLaunchHome checks the base before it makes any directory and creates the home with home.Ensure
    And the diff changes no other line of TestBudgetLaunchToURL and no bench entry

  Scenario: `ui/transcript` meets 85% on both hosts after the last repair commit, the two Windows tests hold under repetition and the Windows budget run reaches measurement
    Given this stage's PR head and its PR description reconstructed as P-87 (3) (a) to (c) read it
    When the Windows lane repairs (P-164) block, every part of the Changed coverage (P-141) block and each Changed coverage output (P-164) output rebuilt from its parts are read
    And the stage's diff against origin/main and the first-parent chain from each quoted head to the PR head are read
    And the two O commands are re-run on each quoted head H'
    Then for the Windows host and for WSL the block quotes a changed-coverage run on a head H' that P-141 (3c) admits against the PR head
    And on each host O equals the set both rebuilt O outputs give and the set the re-run commands give, and holds internal/ui/transcript and internal/testkit/web
    And on each host the block quotes O, both O commands with exit 0 and their output headings, and each floor F(p) with the coverage.go line it comes from
    And on each host that run exits 0 with exactly one complete or partial line per package of O at or above its floor, no FAILED line, no CoverageDebt removal and no line for a package outside O
    And the Repeated runs step quotes both commands with exit 0, ok lines for internal/testkit/web and internal/ui/preview and no "--- FAIL" line, on a head from which the PR head changes no file of the three packages
    And the Windows smoke run quotes a head holding shortLaunchHome(os.TempDir()) once, tmp-bytes of at most 63, a worktree outside Forge's own, three launch-to-url samples and an exit of 0 or only the over-budget failure
    And the diff adds no t.Skip, removes no test or assertion, modifies no golden and no tools file but coverage.go's demanded removals, and lists only files P-164 (2) Limits admits

  Scenario: The repairs pass Forge's test command on the PR head, and the socket regression runs in it
    Given this stage's PR head, checked out in a fresh git worktree
    When Forge's per-iteration test command runs on the four packages as "GOWORK=off go -C src/harness test -count=1 -timeout 30m -p=8 -skip '^(TestBudget|TestStageFailureBeforeReadyReprobesOnce$|TestRepositoryPassesEveryGate$)' ./test/bench/web ./internal/ui/transcript ./internal/testkit/web ./internal/ui/preview"
    And then "GOWORK=off go -C src/harness test -count=1 -v -skip '^(TestBudget|TestStageFailureBeforeReadyReprobesOnce$|TestRepositoryPassesEveryGate$)' -run '^TestLaunchHomeKeepsTheSocketShortUnderALongTemp$' ./test/bench/web" runs
    Then the first exits 0 with an "ok" line for each of the four packages and no "--- FAIL" line
    And the second exits 0 with a "--- PASS: TestLaunchHomeKeepsTheSocketShortUnderALongTemp" line and runs no TestBudget test
