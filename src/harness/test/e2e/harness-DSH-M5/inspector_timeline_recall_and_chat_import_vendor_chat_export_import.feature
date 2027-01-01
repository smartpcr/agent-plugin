@story-harness:DSH-M5 @phase-inspector-timeline-recall-and-chat-import @stage-vendor-chat-export-import @setup-inline
Feature: Vendor chat export import (harness:DSH-M5 Stage 9.5)
  x/chatimport (C227, DH-D-XINSPECT-7) and its command "dsh import chat" store
  the conversations of a chat export as sessions of a workspace. An export
  imported again adds nothing, and one with a file over 256 MiB is refused from
  what its directory declares (M5-TC-40, DH-T-XINSPECT-12, DH-T-XINSPECT-13).

  # proof: golden; deps: committed golden; temp home store
  @M5-TC-40
  Scenario: Imported sessions match the golden
    Given the synthetic export fixture
    When it is imported into a temp home
    Then the session rows equal "testdata/chatimport.golden"
    And the home holds the image the session of "conv-files" cites
    And the built "dsh import chat" stores the same rows from the fixture's ZIP in another temp home

  # proof: service:sqlite-embedded; deps: temp home store
  @M5-TC-40 @edge
  Scenario: Second import adds nothing
    Given the fixture imported once
    When it is imported again
    Then the session list is unchanged
    And "Plan" reports every conversation "already-imported"
    And the second import stored no session and counted 3 conversations as already imported
    And the built "dsh import chat" of the fixture's ZIP also leaves the session list unchanged

  # proof: service:tempfs; deps: generated ZIP in t.TempDir()
  @M5-TC-40 @edge
  Scenario: Oversized entry refused
    Given a ZIP whose entry declares 300 MiB
    When "Plan" runs
    Then it fails "chatimport/entry-too-large" without reading the entry
    And the same ZIP with the entry's true size is read and planned
    And the built "dsh import chat" refuses the first ZIP with "chatimport/entry-too-large" and stores no session
