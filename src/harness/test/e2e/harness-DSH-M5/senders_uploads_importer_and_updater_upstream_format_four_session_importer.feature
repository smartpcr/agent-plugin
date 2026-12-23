@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-upstream-format-four-session-importer @setup-inline
Feature: Upstream format-4 session importer (harness:DSH-M5 Stage 3.4)
  "dsh import upstream <dir> [--dry-run]" translates upstream format-4 session
  files into the home's store, each session's attachments first and then its
  events in one transaction (DH-D-STORE-10, INV-M5-4). A file of any other format
  is refused whole, a dry run writes nothing, and only the importer and
  host/listen may import the zstd decoder (Stage 1.3's M5 rule 4).

  # proof: golden; deps: committed fixture and golden; modernc store on a temp home
  Scenario: Format-4 fixture imports to the committed dump
    Given a temporary dsh home
    And the dsh binary is built
    And a copy of the committed format-4 fixture
    When dsh import upstream runs on that directory
    Then dsh exits with code 0
    And the event dump of the home's sessions equals the committed "testdata/format4/expected.golden"
    And the home's blob store holds the fixture's attachment

  # proof: service:sqlite-embedded; deps: temp home store
  Scenario: Older format refused whole
    Given a temporary dsh home
    And the dsh binary is built
    And the home's store holds the session "kept-before-import" with 3 events
    And an upstream directory holding one format-3 session file
    When dsh import upstream runs on that directory
    Then dsh exits non-zero naming "upstream/format-unsupported"
    And the home's session list is unchanged

  # proof: service:dsh-process; deps: testkit/dshbin + launcher on one temp home
  Scenario: Crash mid-import leaves no partial session
    Given a temporary dsh home
    And the dsh binary is built
    And an upstream directory holding the fixture's "sess-a" and a second session of 6000 turns
    When dsh import upstream runs on that directory
    And the launcher kills dsh once the first session's attachment is in the blob store
    Then the reopened store holds either no session or exactly the complete "sess-a"
    And the reopened store holds no orphan event and no reference to a missing object

  # proof: service:sqlite-embedded; deps: temp home store
  Scenario: Dry run writes nothing
    Given a temporary dsh home
    And the dsh binary is built
    And the home's database exists and its file hash is recorded
    And an upstream directory holding the fixture's "sess-b" and one format-2 session file
    When dsh import upstream runs on that directory with "--dry-run --json"
    Then dsh exits non-zero naming "upstream/format-unsupported"
    And the dry run lists the import of "sess-b" and the refusal "upstream/format-unsupported" of the format-2 file, and nothing else
    And the home's database file hash is unchanged
    And the home's session list is empty

  # proof: service:go-toolchain; deps: lane Go 1.27.4; full-history checkout (fetch-depth: 0)
  Scenario: The importer is a zstd owner under Stage 1.3's rule
    Given the harness module at HEAD with "origin/main" fetched
    When "go test -count=1 -run ^TestImportDirection$ ./internal/archtest" runs in the harness module with the workspace off
    And "git diff --name-only origin/main...HEAD -- src/harness/internal/archtest" runs
    Then the archtest run passes
    And "internal/session/upstreamimport" imports "github.com/klauspost/compress/zstd"
    And "internal/archtest/rules.go" holds the "M5 rule 4: single importer" entry naming "zstd only in internal/session/upstreamimport"
    And over the real package graph that rule reports nothing, and one violation for a third zstd importer "internal/x/zstdthief"
    And the archtest diff prints nothing
