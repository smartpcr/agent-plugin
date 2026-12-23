@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-signed-update-manifest-publisher @setup-inline
Feature: Signed update manifest publisher
  The separately invoked update-metadata step of harness-gate publish (C243) writes, per
  channel, update.json and SHA256SUMS from the candidate's archives and signs both with
  the Ed25519 update key into update.json.sig and SHA256SUMS.sig. Every public M5 release
  runs without it and records "update metadata: none (D-M5-6)"; once invoked it fails
  closed without a key, the test key is refused for a public release, and a harness-gate
  built without dsh_testupdatekey (as release.yml builds it) refuses the test key (P-15).
  DH-S-50.md records the P-16 verdict review of the update-signing files on Stage 3.20's
  PR, against a commit after which none of those files changed (P-131).

  Scenario: Manifest rendered and verifiable
    Given the committed fixed candidate and the committed test key pair
    When the publisher runs the update-metadata step for channel "stable" into a temp directory
    Then update.json equals testdata/update.json.golden
    And SHA256SUMS lists exactly the archives of the candidate's checksums.txt
    And update.json.sig and SHA256SUMS.sig both verify under the test public key
    And neither signature verifies a changed file or under a foreign public key

  Scenario: Invoked metadata step without a key fails closed
    Given a candidate, release kind "test-key" and no update key configured
    When the publish step runs for channel "stable" into a temp output directory
    Then the publish step fails naming "publish/update-key-missing" and "DSH_UPDATE_KEY"
    And none of the four update-metadata files is written under the output directory
    And no tag and no release was created
    And harness-gate publish with release kind "test-key" and no key exits 1 naming "publish/update-key-missing" and writes no release directory

  Scenario: Public M5 release succeeds without update metadata
    Given a candidate, release kind "public" and no update key configured
    And a clean release checkout whose DH-S-39 record admits the wheels, with fixture gh, go, signtool and powershell tools
    When harness-gate publish runs the release into a temp release directory and a temp evidence directory
    Then harness-gate publish exits 0 and reports "update metadata: none (D-M5-6)"
    And that run never ran the update-metadata step: it made no update directory and every update-metadata line it printed is "update metadata: none (D-M5-6)"
    And the publish step run in-process for release kind "public" with no update key publishes the release while its update-metadata spy records zero calls
    And none of the four update-metadata files is written under the release directory
    And none of the four update-metadata files is attached to the release or listed in its attached-asset manifest
    And the release evidence file contains "update metadata: none (D-M5-6)"

  Scenario: Test key refused for a public release
    Given the committed test update key and a release marked "public"
    When the publisher checks the release kind
    Then it refuses with "publish/test-key-public" whether or not harness-gate carries dsh_testupdatekey
    And the update-metadata step refuses a "public" release with "publish/update-metadata-public" and writes none of the four files
    And harness-gate publish with the test key and release kind "public" exits 1 naming "publish/test-key-public"

  Scenario: Untagged build refuses the test key (P-15)
    Given harness-gate built without the dsh_testupdatekey tag, as release.yml builds it
    And release kind "test-key" and DSH_UPDATE_KEY set to the committed testdata/updatekey/test.key
    When harness-gate publish runs into a temp release directory
    Then it exits non-zero naming "publish/test-key-untagged"
    And none of update.json, update.json.sig, SHA256SUMS, SHA256SUMS.sig exists in the release directory

  # P-131 (8) is the criterion here, not the earlier "a reviewed commit that is an ancestor of HEAD".
  # The reviewed commit is PR 818's head, which main received as a squash, so it is on no
  # branch that starts from main. The squash commit's ancestry and its identical tree prove
  # what that clause was for: HEAD descends from exactly the content that was reviewed.
  Scenario: Review-crew outcome recorded against the merged files (P-16)
    Given this stage's PR head with full history and "origin/main" fetched, and the P-16 row in docs/stories/harness-DSH-M5/evidence/DH-S-50.md
    And Stage 3.20's PR 818 read through gh with its commits, reviews, review comments and issue comments
    When the row is read against the PR and git
    And the P-131 item tests run with go test -json in a worktree of the reviewed commit
    Then PR 818 is "MERGED" and the row's reviewed commit and squash commit are its headRefOid and mergeCommit
    And the squash commit is an ancestor of HEAD and its tree is the reviewed commit's own tree
    And the row copies the PR's one verdict review, 6475331302 at "23656e654176d435aaf736831c3af22a8ba9058e" as P-131 (7) accepts it, which counts by P-131 (4) (e) with "pass" for each of the four items
    And the row names the reviewer as P-131 (4) gives it, cites the operator's acceptance and quotes who the verdict review says reviewed
    And the row's lists of issue comments, other reviews and review comments are exactly the PR's, with no open finding
    And the row's test commit <t> and review commit <r> are the ones P-131 (2a) takes from git, and <r>'s review file gives "pass" at <t> for each item
    And the row records baseline "53ed7849", the P-16 file list and the repair diff as recomputed
    And the row gives each of the four items state "pass", its review-file evidence as recomputed and its tests' pass events
    And the row's overall outcome is "approved" and no review has state "CHANGES_REQUESTED"
    And the commit that adds the row is the branch's first own commit, changes only the evidence file, and only the row's Reviewer and Provenance lines changed since
    And git diff from the reviewed commit to HEAD lists none of the P-16 files
