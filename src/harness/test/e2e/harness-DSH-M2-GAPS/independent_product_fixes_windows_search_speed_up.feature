@story-harness:DSH-M2-GAPS @phase-independent-product-fixes @stage-windows-search-speed-up @setup-inline
Feature: Windows search speed-up
  The search service lists directories through a cached-handle DirSource on
  Windows (os.Root elsewhere) and a walk that runs up to 8 subdirectory
  listings ahead. It must meet the DH-E-RIPGREP-1 budget on the generated
  22,247-file deepseek-harness tree, return exactly what the reference path
  (os.Root, read-ahead 0) returns, and stop cleanly when cancelled.

  Scenario: first 250 matches within budget on NTFS
    Given the generated deepseek-harness tree in a temp dir
    When the first 250 matches of each probe pattern are timed through DirSource over corpus.MinSamples searches
    Then each probe pattern returns its expected number of matching lines
    And the p95 time to the 250th match is at most 3 s for each of the four probe patterns

  Scenario: results identical to the reference path
    Given the generated deepseek-harness tree in a temp dir
    When the changed source and walker and a read-ahead-0 os.Root reference both search each probe pattern at limits 1, 250 and unlimited
    And the changed source and walker and the read-ahead-0 os.Root reference both list the tree
    Then files, lines and order are equal between the changed path and the reference
    And the reference output hashes match the committed reference hashes
    And the reference walk listed one directory at a time, each only when it entered it
    When the existing search contract cases run against the in-package reference Local with read-ahead 0
    Then every contract case gives the reference's files, lines and order through the changed source and walker

  Scenario: generator is deterministic
    Given the committed tree shape and seed
    When the generator writes the tree twice into two temp dirs
    Then both trees have the committed tree hash
    And both trees hold exactly 22247 files

  Scenario: read-ahead keeps walk order and stops on cancel
    Given a fake in-memory DirSource whose listings complete out of order
    When the walker lists it with the default read-ahead of 8
    Then files are handed on in sorted walk order
    And between 2 and 8 listings ran at once
    And every fake handle is released
    When the walker lists it again and is cancelled after 20 files
    Then the search ends as aborted
    And no file is handed on after the cancel
    And no listing is consumed after the cancel
    And no more listings begin after the cancel than the 8 in flight
    And the walk did not list the whole tree
    And every fake handle is released

  Scenario: Linux does not regress
    Given the generated deepseek-harness tree in a temp dir
    And the committed Linux baseline
    When the first 250 matches of each probe pattern are timed through DirSource over corpus.MinSamples searches
    Then the mean ns/op is within the Linux baseline times its tolerance on a Linux gate host, reported non-blocking otherwise
