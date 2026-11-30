@story-harness:DSH-M2-GAPS @phase-instruction-and-storage-wiring @stage-storage-seed-and-cache-layout @setup-inline
Feature: Storage seed and cache layout
  The home layout gains cache/ and cache/request-images/, made private by
  home.Ensure. A widened spill/ fails only the spill store (spill/not-private)
  while home.Check still refuses any other widened directory. The release
  catalogue carries storage.spill, storage.spill.policy, storage.attachments and
  fs.tools; the committed storage6-seed layer makes the standard preset usable
  so a release dsh spills an oversized read and stores an --attach image.

  Scenario: cache directories are created private
    Given an empty temp home
    When home.Ensure runs on it
    Then "cache" and "cache/request-images" exist as directories
    And both are private to the owner on this host
    And a widened "cache" makes home.Check refuse the home with "home/not-private"

  Scenario: group-writable spill fails only the spill store
    Given a temp home whose "spill" directory is widened
    When home.Check runs on it
    Then home.Check succeeds
    When a session boots with a stub catalogue of storage.spill, storage.spill.policy, the unrelated storage.attachments and a session probe
    Then storage.spill fails with "spill/not-private"
    And storage.spill.policy stays pending as its unsatisfied dependant
    And storage.attachments and the session probe are active
    And no spill store is provided
    And a release dsh headless session without spill runs one turn on that home and exits 0
    And with a release dsh web host running on that home dsh status exits 0 listing the host and the tab-separated spill line "storage spill refused spill/not-private:"
    And dsh status --json reports the spill store refused with "spill/not-private"

  Scenario Outline: other private directories still refuse the home
    Given a temp home whose "<dir>" directory is widened
    When home.Check runs on it
    Then home.Check refuses the home with "home/not-private" naming "<dir>/"

    Examples:
      | dir     |
      | secrets |
      | cache   |

  Scenario: seed path stores one spill file
    Given a release dsh built with no tags
    And the committed storage6-seed directory
    When dsh --home <tmp> --layer storage6-seed/layer.yml headless --replay storage6-seed runs
    Then the seed run exits 0
    And the standard revision was usable with "read" in the tool list
    And spill/ holds exactly one file
    And the home's dsh.db holds exactly one tool/result event citing that spill file

  Scenario: shipped standard preset unchanged by default
    Given the embedded presets, optional.yml and the release catalogue
    When the standard preset is resolved without the seed layer
    Then it reports exactly one issue "children.shellexec.tools" and is Broken
    When the standard preset is resolved with the seed layer merged
    Then it has no issue and is usable
    And TestReleaseStandardPresetChildren and TestStorage6SeedLayerMakesStandardUsable pass

  Scenario: fs.tools spill lookup is optional
    Given a release dsh built with no tags
    And the committed storage6-seed directory
    When the seed replays with fs.tools mounted and no storage.spill
    Then the seed run exits 0
    And the durable read result carries the page footer with no spill reference
    And spill/ holds no file
    When the seed replays with storage.spill mounted before fs.tools
    Then the seed run exits 0
    And the durable read result's footer cites a spill file that exists on disk

  Scenario: seed image leg stores one attachment and one request image
    Given a release dsh built with no tags
    And the committed storage6-seed directory
    When the seed runs with "--attach pixel.png"
    Then the seed run exits 0
    And the first request carries exactly 1 png image
    And blobs/v1/names/ holds one attachment "pixel.png"
    And cache/request-images/ holds one file private to the owner

  Scenario Outline: bad --attach usage is exit 64
    Given a release dsh built with no tags
    And fixture files under a temp workdir
    When release dsh headless runs with <args>
    Then the headless process exits 64 with "cli/usage"
    And no route started

    Examples:
      | args                              |
      | "--attach missing.png describe"   |
      | "--attach notes.txt describe"     |
      | "describe --attach"               |

  Scenario: --attach parsing
    Given fixture files under a temp workdir
    Then headless.Parse of "--attach" with no value fails with "cli/usage" status 64
    And headless.Parse of "--attach" with "--command" fails with "cli/usage" status 64
    And headless.Parse of two --attach flags keeps "a.png" then "b.png"
