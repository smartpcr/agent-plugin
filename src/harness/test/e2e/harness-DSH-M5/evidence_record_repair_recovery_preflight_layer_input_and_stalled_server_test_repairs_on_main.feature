@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-preflight-layer-input-and-stalled-server-test-repairs-on-main @setup-inline
Feature: Preflight Layer Input and Stalled Server Test Repairs on Main (Stage 22.4, P-230, P-233)
  Stage 22.4 makes the hook scenario read DSH_SCENARIO_PREFLIGHT_LAYER as layer text, as its other readers do
  (the shapes repair), and makes the stalled language server test wait until its stub runs (the stdio repair).
  "This stage's PR" is the stage's merged pull request, C the commit of the edit, which the PR's Test repairs
  (P-230) block names, and <B> the commit "git merge-base origin/main <C>" prints: what main held before the stage.
  <hook scenario> is src/harness/internal/testkit/scenarios/xhooks_hook_scripts_scenario_test.go and <stdio test>
  is src/harness/internal/connect/lsp/stdio/stdio_test.go.
  Scenarios 1 and 2 need git and the Go toolchain only: the PR is merged, so the suite holds its head and C as
  constants, and scenario 3 checks both against the live PR. Scenario 3 reads that PR as P-87 (3) (a) to (d) says;
  there a missing gh fails, it never skips.
  A git grep that prints nothing and exits 1 says that a repair is missing, which is an answer and no failure. The
  steps accept either answer and then require the result that fits it. <B> holds neither repair, so P-230 (1) (c)'s
  comment line is not in this PR.

  Scenario: Every scenario input is read as one kind again
    Given a clean checkout of this stage's PR head with origin/main fetched
    When "DSH_GATE_SELF=1 GOWORK=off go -C tools/harness-gate test -count=1 -v -run '^TestS17InputsValueShapes$' ." runs there
    And the same command runs there without DSH_GATE_SELF
    And "GOWORK=off go -C src/harness vet -tags=scenario ./internal/testkit/scenarios" runs there
    And "git grep -n 'DSH_SCENARIO_PREFLIGHT_LAYER' -- src/harness/internal/testkit/scenarios" is read there
    Then each command exits 0
    And the first prints "--- PASS: TestS17InputsValueShapes" and no "read by more than one kind"
    And no line of the grep reads the input with "layerInput(", and the hook scenario reads it with "need("
    And "git diff origin/main...<PR head> -- tools/harness-gate" is empty

  Scenario: The stalled server test waits for a slow stub and still bounds the client
    Given clean checkouts of C and <B>
    And outside both, a copy of the stub's main.go with "time.Sleep(3 * time.Second)" as the first statement of main and "time" imported
    When "GOWORK=off go -C src/harness test '-tags=' -count=1 -v -timeout 10m -run '^TestServerThatStopsReadingCannotHoldTheClient$' ./internal/connect/lsp/stdio" runs in each checkout with that checkout's stub replaced through "GOFLAGS=-overlay=<file>"
    And "CGO_ENABLED=1 GOWORK=off go -C src/harness test '-tags=' -race -shuffle=on -v -count=3 -timeout 30m -run '^TestServerThatStopsReadingCannotHoldTheClient$' ./internal/connect/lsp/stdio" runs on C without the overlay
    And "GOWORK=off go -C tools/harness-gate build -o <file outside the checkout> ." and then "HARNESS_GATE_VETTOOL=1 GOWORK=off go -C src/harness vet '-tags=' -vettool=<that file> ./internal/connect/lsp/stdio" run on C without the overlay
    And "git grep -nF 'ended := make(chan error, 1)' <B> -- src/harness/internal/connect/lsp/stdio/stdio_test.go" is run
    Then the delayed run at <B> fits what the grep says of <B>: exit 1 with "messages.log" in its error when the repair is missing, exit 0 with one PASS line when it is held
    And the delayed run at C exits 0 with one "--- PASS: TestServerThatStopsReadingCannotHoldTheClient" line
    And the stdio command on C exits 0 with three such lines
    And the analyzer check exits 0 with no finding
    And the test in "git show <C>:<stdio test>" holds no time.Sleep
    And it ends the query's context 2 s after the stub has logged "initialized"
    And it requires context.Canceled as the query's error
    And it fails when the query has not ended 20 s after that
    And it still holds the 30 s bound on Close and the check that the server's process is gone

  Scenario: The repair changes two test files and nothing else
    Given this stage's PR head with origin/main fetched
    And the PR's Test repairs (P-230) block, which names C and <B>
    When "git merge-base --is-ancestor <C> <PR head>" is run
    And "git diff --numstat origin/main...<C>" is run, leaving out this stage's e2e files
    And P-230 (1) (d)'s two "git grep" commands are run on <B>, and on C
    Then the first exits 0, and the two test files are the same at C and at the PR head
    And the numstat equals the one the block quotes
    And it names exactly the files whose repair <B> does not hold: <hook scenario> with 1 added and 1 deleted line, <stdio test> with 24 added and 6 deleted lines
    And C holds both repairs
    And the block says the same of each repair at <B> as the greps
    And the block quotes for <B> the failure of each missing repair, and the pass with exit code 0 of each one held
    And the block quotes the passing commands at C
