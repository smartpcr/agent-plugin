@story-harness:DSH-M3 @phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product @stage-directory-chooser-and-add-workspace @setup-compose
Feature: Directory chooser and add workspace
  The owner walks the host's folders with the directory chooser (ui.dirpick)
  and adds the chosen one as a workspace with workspace.add. A path that is no
  folder is refused with the Stage 2.9 mapping and nothing is stored. Without
  script the chooser is plain links and forms, pinned by a committed golden.

  # TC-06s [proof: service:tempfs] -- a t.TempDir() tree under a configured root
  # and a testkit/temphome SQLite store, served on a loopback httptest listener.
  Scenario: Add a real directory
    Given a temp tree with a folder "proj" and a file "notes.txt" under a configured root
    And a host serving the chooser and the workspace routes over a temp home store
    When the owner opens the chooser at the root
    Then the chooser answers 200 inside its island listing "proj" and not "notes.txt"
    When the owner follows the chooser's link to "proj"
    Then the chooser's add form posts to workspace.add with the path of "proj"
    When the owner submits the chooser's add form
    Then workspace.add answers 200 with a workspace at "proj"
    And workspace.list lists exactly "proj"
    When the owner opens the chooser at "notes.txt"
    Then the chooser answers 404 explaining "workspaces.refused.directory-not-found"
    When the owner posts workspace.add for "notes.txt"
    Then workspace.add answers 422 explaining "workspaces.refused.not-a-directory"
    And workspace.list lists exactly "proj"
    And after storage.db is reopened the workspace registry holds exactly "proj"

  # TC-08g [proof: golden] -- internal/ui/dirpick/testdata/chooser.golden.
  Scenario: Chooser fallback pinned
    Given the chooser at the three-level path "/srv/proj/app" with folders ".cache" (hidden) and "cmd" and more past them
    When it is rendered without script in every language
    Then the languages rendered are "en" and "zh"
    And the rendering equals the committed golden "internal/ui/dirpick/testdata/chooser.golden"
    And in each language every breadcrumb from "srv" down to "app" is a link to the chooser at its folder
    And in each language the path is a plain GET form to the chooser with no script
