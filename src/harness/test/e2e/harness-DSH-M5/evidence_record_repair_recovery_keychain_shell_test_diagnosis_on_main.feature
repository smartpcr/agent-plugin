@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-keychain-shell-test-diagnosis-on-main @setup-inline
Feature: Keychain Shell Test Diagnosis on Main (Stage 22.9, P-252 (9))
  Stage 22.9 makes TestReleaseKeychainKeyNeverReachesAShellChild check for a leak of the provider key before anything
  else can end it, say when output was dropped, show what the shell call returned when no dump was written, and print no
  credential. "This stage's PR" is the stage's merged pull request. <keychain test> is
  src/harness/internal/boot/builtin/release_keychain_test.go and <the test command> is
  "GOWORK=off go -C src/harness test -overlay <file> -count=1 -v -run '^TestReleaseKeychainKeyNeverReachesAShellChild$' ./internal/boot/builtin/".
  Each copy of <keychain test> lies outside the checkout with an overlay file of its own and changes only what its step
  says. A copy whose anchor is gone fails, and so does an overlay that go does not read.
  Scenarios 1 to 5 need git, Go and the host's shell only: the PR is merged, so the suite holds its head as a constant,
  and scenario 6 checks that against the live PR, read as P-87 (3) (a) to (d) says. A missing gh fails, it never skips.
  P-252 (9)'s table has rows for searches with failed runs. This stage's search had none, so scenarios 6 and 7 name the
  row that holds, and refuse a block that shows any other.

  Scenario: A missing dump now shows what the shell call returned
    Given a clean checkout of this stage's PR head
    And a copy of <keychain test> that reads its dump from a path no process writes and adds the value of DSHTEST_TOKEN to out
    When <the test command> runs there with that copy and "DSHTEST_TOKEN=canary-token-value"
    Then it exits 1
    And its output holds "the shell child wrote no environment dump" and "<DSHTEST_TOKEN>"
    And the second vendor request it shows holds "toolu_env"
    And it holds neither the provider key nor "canary-token-value"

  Scenario: A bad or leaking dump is reported without its content (P-252 (9))
    Given a clean checkout of this stage's PR head
    And copy A, whose dump is a "PATH=x" line and a line "DSHTEST_LEAK=" with the provider key and "-canary-value"
    And copy B, whose dump is the one line "DSHTEST_ONLY=canary-value"
    When <the test command> runs there once with each copy
    Then every run exits 1
    And A's one error line holds "the shell child's environment holds the provider key" and "DSHTEST_LEAK"
    And B's one error line holds "the dump is not an environment listing"
    And no output holds the provider key or "canary-value"

  Scenario: A leak is reported as a leak whatever else fails in the run (P-252 (9))
    Given a clean checkout of this stage's PR head
    And copy C, whose dump is the one line "DSHTEST_LEAK=" with the provider key and "-canary-value"
    And copy D, with the same dump, a layer file that does not exist, and the provider key in the output of dsh secret set, in out and in one more request body
    When <the test command> runs there once with each copy
    Then every run exits 1
    And C's error lines are "the shell child's environment holds the provider key" with "DSHTEST_LEAK", then "the dump is not an environment listing"
    And D's error lines are the four leak lines, for the output of dsh secret set, the run's output, the child's environment and a vendor request body, then one that starts with "exit "
    And P-252 (9) gives every run the class "leak"
    And no output holds the provider key or "canary-value"

  Scenario: Output past the launcher's limit is reported and is no proof of absence (P-252 (9))
    Given a clean checkout of this stage's PR head
    And copy E, which spends the limit of h.Stdout directly before out is built and then writes "x" and the provider key to it
    And copy F, which does the same to h.Stderr
    When <the test command> runs there once with each copy
    Then every run exits 1
    And E's one error line is "the run's stdout is incomplete: <n> bytes dropped", n being above 0, and its output holds "the run's stderr is incomplete: " nowhere
    And F's one error line is "the run's stderr is incomplete: <n> bytes dropped", n being above 0, and its output holds "the run's stdout is incomplete: " nowhere
    And no output holds "the run's output shows the key" or the provider key
    And P-252 (9) gives every run the class "incomplete output"

  Scenario: The keychain test keeps its checks and passes
    Given a clean checkout of this stage's PR head
    And origin/main is fetched
    When "GOWORK=off go -C src/harness test -count=3 -v -run '^TestReleaseKeychainKeyNeverReachesAShellChild$' ./internal/boot/builtin/" runs there
    And "git diff --name-only origin/main...HEAD" runs there, leaving out this stage's e2e files
    And <keychain test> is read there and at the merge base
    Then the test command exits 0 with three "--- PASS: " lines and no "--- SKIP: " line
    And the only path is <keychain test>
    And every check of the merge base is still there
    And between launcher.Run and the first t.Fatalf after it, which is for the launcher's error, stand the t.Errorf checks of out, the dump and each request body for the key, of both Dropped counts and of the launcher's error for completeness, and no other
    And the checks of the exit code, the vendor calls and the dump's format come after that t.Fatalf
    And the check of the output of dsh secret set comes before that command's error is looked at
    And the test's layer has "launchTimeout: 60000000000" for sandbox.local
    And "git diff origin/main...HEAD -- src/harness/internal/world" prints nothing there

  Scenario: The search is bounded and reported
    Given this stage's PR, read live, whose head is the one the other scenarios check out
    When its Keychain test (P-252) block is read
    Then it holds the line "repaired before the search: the 5 s start limit, internal/world/sandbox/launch/host.go:126" once
    And it names one to three launches, each with its commit, a passed and a failed count that add up to 60, and its log's name and SHA-256
    And each launch's commit is an ancestor of the PR head and holds the PR head's <keychain test>
    And it holds one "cause:" line, the one P-252 (9)'s table gives for the number and the result of the last launch
    And with "cause: not seen in 60 runs" the last launch has 60 passes
    And it lists no failed run, as the failed counts say
    And it says none of "log incomplete", "search interrupted", "no launch after it" and "plan gap raised"
    And it holds no "<NAME>=<value>" listing of an environment and no provider key

  Scenario: A failure whose cause stays unknown ends the search with a stated result (P-252 (9))
    Given this stage's PR, read live, whose head is the one the other scenarios check out
    And its Keychain test (P-252) block is read
    And a clean checkout of this stage's PR head
    When the block's launches and its "cause:" line are compared with P-252 (9)'s table
    Then case (d) holds: no run failed, and the line does not hold "not established"
    And cases (a), (b) and (c) do not: the block shows no leak, no plan gap, no failed run and no interrupted search
    And the test at the PR head has no t.Skip and no retry
