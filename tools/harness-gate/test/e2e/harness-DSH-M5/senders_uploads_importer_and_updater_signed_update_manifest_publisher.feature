@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-signed-update-manifest-publisher @setup-inline
Feature: Signed update manifest publisher
  The separately invoked update-metadata step of harness-gate publish (C243) writes, per
  channel, update.json and SHA256SUMS from the candidate's archives and signs both with
  the Ed25519 update key into update.json.sig and SHA256SUMS.sig. Every public M5 release
  runs without it and records "update metadata: none (D-M5-6)"; once invoked it fails
  closed without a key, the test key is refused for a public release, and a harness-gate
  built without dsh_testupdatekey (as release.yml builds it) refuses the test key (P-15).
  Forge's review crew records its security review of the update-signing files in
  DH-S-50.md against a commit after which none of those files changed (P-16).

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

  Scenario: Security review recorded against the merged files (P-16)
    Given this stage's PR head with "origin/main" fetched and the outcome row in docs/stories/harness-DSH-M5/evidence/DH-S-50.md
    When the row is read and "git diff --name-only <reviewed commit>..HEAD" runs
    Then the row names reviewer "Forge review crew" with the review's link or id
    And the row names a reviewed commit, as a full hash, that is an ancestor of HEAD
    And the row lists every P-16 file
    And the row gives verdict "pass" for each of the four P-16 checklist items and overall verdict "approved"
    And the diff lists none of the P-16 files
