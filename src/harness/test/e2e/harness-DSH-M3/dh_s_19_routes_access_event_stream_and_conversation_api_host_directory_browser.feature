@story-harness:DSH-M3 @phase-dh-s-19-routes-access-event-stream-and-conversation-api @stage-host-directory-browser @setup-compose
Feature: Host Directory Browser
  The directory browser (DH-D-HOST-8, C63) lists one level of directories at a
  time through a bounded window sorted by case-folded name, and fences every
  path under its roots: neither ".." nor a link leaves them. Create makes one
  directory under a root.

  # proof: in-process; deps: none -- fstest.MapFS
  Scenario: Window is bounded and sorted
    Given an fstest.MapFS with 300 entries mixing files and directories
    When List asks for a window of 100 from offset 50
    Then it returns 100 directory entries in case-folded order
    And the listing carries a More marker

  # proof: service:tempfs; deps: ephemeral t.TempDir() with created directories and symlinks
  Scenario: Symlink and dot-dot escape refused
    Given a root in a temp dir containing a directory link to an outside directory
    When List is called on the link and on root/../outside
    Then both return dirbrowse/outside-roots
    And Create of "new" under the root makes the directory on disk
