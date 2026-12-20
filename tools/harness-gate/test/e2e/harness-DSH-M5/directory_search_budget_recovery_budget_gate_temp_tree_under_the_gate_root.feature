@story-harness:DSH-M5 @phase-directory-search-budget-recovery @stage-budget-gate-temp-tree-under-the-gate-root @setup-inline
Feature: Budget gate temp tree under the gate root
  On Windows without RUNNER_TEMP the budget gate makes one .budget-tmp-* directory
  under the gate root, hands it to its go test child as TMP, TEMP and TMPDIR, and
  removes that one only (P-149 (2)). Stage 16.1 changes only the gate, its tests and
  its ignore rule, and its Windows session on X d30c418c ends at its failed launch L2
  (P-153 (1)).

  Scenario: The budget gate puts its Windows temp tree under the gate root and hands it to its child
    Given the PR head of this stage
    When "GOWORK=off go -C tools/harness-gate test -count=1 -v -run '^(TestBudgetEnv|TestBudgetEnvMeasuresOnTheRunnerTemp|TestTempDirOfBudgetEnvIn|TestTempDirOfBudgetGateUnderTheRoot|TestTempDirOfBudgetGateReachesTheChild)$' ." runs
    Then it exits 0, ends with the "ok" line of the harness-gate package and prints no "--- FAIL:" line
    And it prints "--- PASS:" for each of these tests:
      | test                                                  |
      | TestBudgetEnv                                         |
      | TestBudgetEnvMeasuresOnTheRunnerTemp                  |
      | TestTempDirOfBudgetEnvIn                              |
      | TestTempDirOfBudgetGateUnderTheRoot                   |
      | TestTempDirOfBudgetGateReachesTheChild                |
      | TestTempDirOfBudgetGateReachesTheChild/under_the_root |
      | TestTempDirOfBudgetGateReachesTheChild/runner_temp    |
    And the budgetGate it drives takes its directory from budgetTempDir, defers its cleanup and hands the directory on through BudgetEnvIn
    And TestTempDirOfBudgetGateReachesTheChild runs the real budgetGate on Windows with another run's ".budget-tmp-other/f" under the root and skips nothing

  Scenario: The repair changes only the gate and its ignore rule
    Given this stage's merged PR and its squash commit <s>
    When "git diff --name-only <s>~1 <s>", "git diff <s>~1 <s> -- src" and "git grep -h -c -F '// This chooses only where the files go; no budget changes.' <s> -- tools/harness-gate/gates.go" run
    And "git check-ignore -q --no-index .budget-tmp-probe/f" runs in a checkout of <s>
    Then the first lists only ".gitignore", "tools/harness-gate/gates.go" and "tools/harness-gate/gates_test.go", so no lane record
    And the second prints nothing
    And the third prints "1"
    And check-ignore exits 0
    And in that checkout "tools/harness-gate/.budget-tmp-probe/f" and "budget-tmp-probe/f" are not ignored, so the rule covers only the gate root's own directories

  Scenario: The Windows session on X is recorded whole and ends at its failed launch
    Given the PR description read with "gh pr view" and its "Windows session (P-149)" block
    And X "d30c418c04634e2ae8d1c5ef3ced14f1ec962cf6" and the branch head <h>
    When the block is read and "git log --format=%H d30c418c..<h> -- tools/harness-gate/gates.go tools/harness-gate/gates_test.go .gitignore" runs
    Then the block holds exactly two session launches, both on X
    And L1 "20261220T190203Z-L1" holds "launcher exit: 121", its log's "lanerun: not acquired within 0s" line and P-64 (5)'s facts for holder pid 95352, marked "session refused"
    And L2 "20261220T205638Z-L2" is marked "session failed (P-153)" and its "invocation:" line holds "--ticket d30c418-win", "--wait 0s" and "--hold 30m"
    And L2's log holds "lanerun: acquired after", "lanerun: hold 30m0s", the outcome line "lanerun: exit 1" and the seal "sha256: ac25d8fbee2cd6b84e23b6231a9cb4f582fcae49afd4711627fd18b95286c852"
    And L2's "step 3:" line names "E:\work\lanes\s161-d30c418-bud-20261220T205638Z-L2\.budget-tmp-20261220T205638Z-L2" for TMP, TEMP and TMPDIR
    And L2's output holds the "step 5:" line, at least one "budget_test.go:117:" line, "launcher exit: 1" and "launcher returned: 2026-12-20T21:04:14Z"
    And no launch stamped after that "launcher returned:" line is quoted
    And every commit the git log prints has no session in the block
    And the last worktree check the block quotes either ends with the line "worktree check: no allocated worktree remains", every other line it quotes being an "allocation <path>: not registered" line with no ", directory present" naming a row of the Allocations list marked "removed" (P-155 (2)), or, for each row of the Allocations list not marked "removed", only that row's own entry or "allocation <path>: not registered" line, each such row listed under Left, Unmatched or Held worktrees
    And every "git worktree remove" the block quotes names a row of the Allocations list and follows that row's entry showing its expected HEAD and "detached"
    And the block quotes no "git worktree prune" and no whole "git worktree list --porcelain" output
    And the block holds the sentence of the PR description step that names P-153 (1)
