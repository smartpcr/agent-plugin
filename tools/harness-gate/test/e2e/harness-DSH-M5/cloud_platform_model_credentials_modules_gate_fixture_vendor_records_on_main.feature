@story-harness:DSH-M5 @phase-cloud-platform-model-credentials @stage-modules-gate-fixture-vendor-records-on-main @setup-inline
Feature: Modules Gate Fixture Vendor Records on Main (Stage 4.4, P-167)
  Stage 4.4 changes one slice of tools/harness-gate/modules_gate_test.go so that
  TestModulesGateNamesRM4's scratch copy carries docs/harness/libs, the cloud vendor
  records the modules gate reads (M5-C-3). "The PR head" is the stage PR's head
  (refs/pull/<n>/head, found by its branch with gh pr list), fetched with full history
  beside origin/main. Every guarded run is
  DSH_GATE_SELF=1 GOWORK=off go -C tools/harness-gate test -count=1 -timeout 30m -v -run '^TestModulesGateNamesRM4$' .
  in a fresh git worktree made with git worktree add --detach and removed afterwards.

  Scenario: The guarded fixture test passes on the stage's head with the vendor records copied (P-167 (1), (4))
    Given a fresh clean checkout of the PR head
    When the stage's diff from its merge base with origin/main is listed with Forge's clean merges of main excluded
    And the guarded modules gate fixture test runs in the checkout
    Then the list is only tools/harness-gate/modules_gate_test.go
    And git grep for "docs/harness/libs" in the head's modules_gate_test.go prints the slice line
    And the test's first statement is still requireSelfGate(t)
    And the head run prints "--- PASS: TestModulesGateNamesRM4", no "--- SKIP" line, and exits 0

  Scenario: The change turns Stage 4.2's M5-C-3 failure into a pass on fabbbe88 (P-167 (1))
    Given a fresh worktree of fabbbe8857020a60fd7df26fb41e9aa7a39c4df2, whose src/harness/go.mod requires the AWS, Google and Azure modules
    When the guarded command runs unpatched and again after this stage's diff of tools/harness-gate/modules_gate_test.go is applied
    Then the unpatched run prints "--- FAIL: TestModulesGateNamesRM4" with "unchanged copy: modules gate =" and a "docs/harness/libs/... does not exist (M5-C-3)" line and exits 1
    And the patched run prints "--- PASS: TestModulesGateNamesRM4", no "--- SKIP" line, and exits 0
    And the PR's Modules gate fixture (P-167) block names the three runs as the step says
