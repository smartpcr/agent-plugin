@story-harness:DSH-M5 @phase-evidence-record-repair-recovery @stage-hook-trust-status-and-label-repair-on-main @setup-inline
Feature: Hook Trust Status and Label Repair on Main (Stage 22.3, P-223)
  Stage 22.3 gives the reason hooks/trust-refused its exit status and the live field
  settings.field.x.hooks.config.trusted its label and help, which #944 left out.
  "This stage's PR" is the stage's merged pull request, C the commit of the repair, which the PR's Hook trust
  repair (P-223) block names, and C^ its parent. "origin/main...C" starts at their merge base, so the diff is the
  same before and after the PR's merge.
  Scenario 1 needs git and the Go toolchain only. Scenario 2 reads the PR live as P-87 (3) (a) to (d) says; there
  a missing gh fails, it never skips.
  main held no part of the repair before C: the block says so and scenario 2 checks it at C^. So the plan's
  allowances for a part main already held, P-223 (1a)'s comment line among them, do not apply to this PR.

  Scenario: The hook approval has an exit status and a label again
    Given a clean checkout of this stage's PR head
    When "GOWORK=off go -C src/harness test -count=1 -v -run '^TestEveryReasonHasAStatus$' ./internal/cli/output" runs there
    And "GOWORK=off go -C src/harness test -count=1 -v ./internal/ui/msg/ ./internal/ui/settings/" runs there
    And "GOWORK=off go -C src/harness test -count=1 -run '^(TestCataloguesEqualCommittedFiles|TestRunWritesTheCataloguesIntoOut)$' ./tools/catalog" runs there
    Then each exits 0 with an "ok" line for each of its packages, none of them "[no tests to run]"
    And the first prints "--- PASS: TestEveryReasonHasAStatus"
    And the second prints "--- PASS: TestShippedLiveFieldsAreLabelled" and "--- PASS: TestEveryKeyHasBothLanguages"

  Scenario: The repair adds P-223's lines and nothing else
    Given this stage's PR head with origin/main fetched
    And the PR's Hook trust repair (P-223) block, which names C
    When "git merge-base --is-ancestor <C> <PR head>" is run
    And "git diff --numstat origin/main...<C>" and "git diff origin/main...<C>" are run, leaving out this stage's e2e files
    And the four files are read at C^ and at C with "git show", en.json and zh.json with a JSON reader
    Then the first exits 0
    And the numstat equals the one the block quotes
    And it names only status.go with 2 added lines, msg.go with 3, en.json with 2 and zh.json with 2, and no deleted line
    And the block says main held no part of the repair, and none of the four files at C^ holds one
    And the diff adds P-223 (1)'s lines, each at the place P-223 (1) gives, and nothing else
    And the row maps "hooks/trust-refused" to Denied
    And the label and help of "settings.field.x.hooks.config.trusted" equal P-223 (1)'s in both languages once its JSON escapes are decoded
    And the block quotes both failures at C^ with exit code 1 and the three commands at C with exit code 0
