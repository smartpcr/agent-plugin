@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-update-signing-security-review @setup-inline
Feature: Update signing security review
  Stage 3.20 (P-131) adds the P-16 review of the update-signing change: two review tests
  of the update key's handling and a review file with a cited verdict per P-16 item. It
  changes no P-16 file. HEAD below is the head of this stage's PR (#818), which main
  received as one squash commit; its own commits are read from that head's history.

  Scenario: The branch adds only the review tests and the review file and leaves the P-16 files as merged
    Given this stage's PR head in a full-history checkout with "origin/main" fetched
    When "git diff --name-status $(git merge-base origin/main HEAD) HEAD" is listed with Forge's clean merges of main excluded
    And "git diff --name-only 53ed7849 HEAD -- tools/harness-gate/publish/updatemanifest.go tools/harness-gate/publish/testupdatekey_on.go tools/harness-gate/publish/testupdatekey_off.go tools/harness-gate/publish/testdata/updatekey tools/harness-gate/publishcmd.go .github/workflows/release.yml" runs
    Then the first list holds these lines plus only paths changed by Forge's review-crew fix commits:
      | status | path                                                   |
      | A      | tools/harness-gate/publish/updatekey_review_test.go    |
      | A      | docs/stories/harness-DSH-M5/reviews/P-16.md            |
    And the second prints nothing or only P-16 paths those review-fix commits changed

  Scenario: The review tests pass on the head and fail on a breach
    Given a fresh clean worktree of this stage's PR head
    And a scratch worktree "echoed key" of it where ".github/workflows/release.yml" gains a step line `run: echo "$DSH_UPDATE_KEY"`
    And a scratch worktree "copied key" of it where "tools/harness-gate/publish/testdata/updatekey/test.key" is copied to "tools/harness-gate/key-copy.bin"
    And a scratch worktree "commented condition" of it where the DSH_UPDATE_KEY: line of ".github/workflows/release.yml" is replaced by `DSH_UPDATE_KEY: ${{ secrets.DSH_UPDATE_KEY }} # env.update_metadata == 'true'`
    When `GOWORK=off go -C tools/harness-gate test -json -count=1 -run '^(TestReleaseWorkflowScopesUpdateKey|TestCommittedUpdateKeyIsTestOnly)$' ./publish` runs in each
    Then on the head it exits 0 with a pass event and no skip or fail event for each of:
      | test                                                          |
      | TestReleaseWorkflowScopesUpdateKey                            |
      | TestReleaseWorkflowScopesUpdateKey/value/accepted             |
      | TestReleaseWorkflowScopesUpdateKey/value/unconditional        |
      | TestReleaseWorkflowScopesUpdateKey/value/condition-in-comment |
      | TestReleaseWorkflowScopesUpdateKey/value/condition-after-or   |
      | TestReleaseWorkflowScopesUpdateKey/value/negated-condition    |
      | TestReleaseWorkflowScopesUpdateKey/value/key-as-fallback      |
      | TestCommittedUpdateKeyIsTestOnly                              |
      | TestCommittedUpdateKeyIsTestOnly/stat/not-exist-skipped       |
      | TestCommittedUpdateKeyIsTestOnly/stat/permission-fails        |
      | TestCommittedUpdateKeyIsTestOnly/stat/directory-skipped       |
    And in "echoed key" it exits 1 with a fail event for "TestReleaseWorkflowScopesUpdateKey" only, whose output names `echo "$DSH_UPDATE_KEY"`
    And in "copied key" it exits 1 with a fail event for "TestCommittedUpdateKeyIsTestOnly" only, whose output names `tools/harness-gate/key-copy.bin`
    And in "commented condition" it exits 1 with a fail event for "TestReleaseWorkflowScopesUpdateKey" only, whose output names `is not conditional on env.update_metadata == 'true'`

  Scenario: The review file gives a cited verdict for each P-16 item on the tree it read
    Given this stage's PR head in a full-history checkout with "origin/main" fetched
    When <r> is the first commit after "f7939e1cabce2d6f5bf15c4a2fe02eef65837c0f" to change the review file, and <t> is the commit its four verdict lines name
    Then <r> is "b0f8a37f119e581d886320cdab77f9ce305f8c29"
    And at <r> the review file's log is exactly <r> then "f7939e1cabce2d6f5bf15c4a2fe02eef65837c0f"
    And at <r> the review test's log is exactly <t> then "bfca331bc9ad8bd632641e9f352726c82a9625b1"
    And <r> modifies only the review file and <t> modifies only the review test
    And <t> and <r0> are on the first-parent history of <r>, with only verified clean merges of main between <r0>, <t> and <r>
    And the review file at <r> holds one section per item with a pass verdict at <t>, a citation per clause in the item's files and a pass event per test:
      | item | clauses | tests                                                 | files                                                                                                                                                                                                                                                                                                                                                               |
      | 1    | 2       | TestReleaseKindCheck TestPublishUntaggedRefusesTestKey | tools/harness-gate/publish/updatemanifest.go tools/harness-gate/publish/testupdatekey_on.go tools/harness-gate/publish/testupdatekey_off.go tools/harness-gate/publishcmd.go tools/harness-gate/publish/testdata/updatekey/ tools/harness-gate/publish/updatemanifest_test.go tools/harness-gate/publishcmd_untagged_test.go                                          |
      | 2    | 1       | TestUpdateMetadataWithoutKeyFailsClosed               | tools/harness-gate/publish/updatemanifest.go tools/harness-gate/publish/testupdatekey_on.go tools/harness-gate/publish/testupdatekey_off.go tools/harness-gate/publishcmd.go tools/harness-gate/publish/testdata/updatekey/ tools/harness-gate/publish/updatemanifest_test.go                                                                                       |
      | 3    | 3       | TestReleaseWorkflowScopesUpdateKey                    | .github/workflows/release.yml tools/harness-gate/publishcmd.go tools/harness-gate/publish/updatemanifest.go tools/harness-gate/publish/updatekey_review_test.go                                                                                                                                                                                                     |
      | 4    | 4       | TestCommittedUpdateKeyIsTestOnly                      | tools/harness-gate/publish/updatemanifest.go tools/harness-gate/publish/testupdatekey_on.go tools/harness-gate/publish/testupdatekey_off.go tools/harness-gate/publishcmd.go tools/harness-gate/publish/testdata/updatekey/ src/harness/internal/testkit/updatefeed/testdata/ tools/harness-gate/publish/updatekey_review_test.go                                   |
    And no item file changed between <t> and <r>
    And each commit after <r> on the review file or the review test is a crew review-fix commit
    And each item file changed between <t> and HEAD was changed after <r> by crew review-fix commits only
