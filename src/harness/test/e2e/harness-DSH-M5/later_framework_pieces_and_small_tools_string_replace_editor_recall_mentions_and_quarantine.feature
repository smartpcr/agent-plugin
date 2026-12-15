@story-harness:DSH-M5 @phase-later-framework-pieces-and-small-tools @stage-string-replace-editor-recall-mentions-and-quarantine @setup-inline
Feature: String replace editor, recall, mentions and quarantine (harness:DSH-M5 Stage 2.2)
  str_replace_editor is one tool over the file operation service, so it has the
  workspace fence and the file records of edit (DH-D-FS-8). history_read reads
  back what a compaction replaced, from the calling session only
  (DH-D-CONTEXT-10). An "@" mention offers sessions found by words of their
  messages below every title match (DH-D-CONTEXT-12). An image whose stored
  object can no longer be read is set aside once with attachment/quarantined
  (DH-D-STORAGE-10). Every service is started by the test: workspaces are temp
  directories, and the session store is modernc SQLite with its FTS5 index on a
  testkit/temphome home. Calls run through the real tool pipeline.

  # proof: service:tempfs; deps: t.TempDir() workspace
  Scenario: Replace needs exactly one match
    Given a temp workspace fenced at its root, with str_replace_editor enabled and file records on
    And the workspace file "twice.txt" holds "foo\nbar foo\n"
    When str_replace_editor str_replace in "twice.txt" replaces "foo" with "baz"
    Then the call fails with "fs/match-count" saying "occurs 2 times"
    And the workspace file "twice.txt" still holds "foo\nbar foo\n" byte for byte
    And the session log holds 0 file write records
    Given the workspace file "once.txt" holds "one\nfoo\nthree\n"
    When str_replace_editor str_replace in "once.txt" replaces "foo" with "baz"
    Then the call succeeds and names "once.txt" with the version of its new bytes
    And the workspace file "once.txt" now holds "one\nbaz\nthree\n"
    And the session log holds 1 file write record

  # proof: service:tempfs; deps: t.TempDir()
  Scenario: Editor obeys the workspace fence
    Given a temp workspace fenced at its root, with str_replace_editor enabled and file records on
    When str_replace_editor create targets "../outside.txt" with the text "x"
    Then the call fails with "fs/invalid-path" saying "not an absolute path"
    And the refusal suggests the absolute path of "../outside.txt" from the workspace
    When str_replace_editor create targets "a.txt" with the text "x"
    Then the call fails with "fs/invalid-path" saying "not an absolute path"
    And the refusal suggests the absolute path of "a.txt" from the workspace
    When str_replace_editor create targets the absolute path of "../outside.txt" with the text "x"
    Then the call fails with "fs/sandbox-denied"
    And no file exists outside the workspace root
    And the workspace is still empty
    And neither "../outside.txt" nor "a.txt" was written relative to the process's working directory
    And the session log holds 0 file write records

  # proof: service:sqlite-embedded; deps: modernc SQLite on a testkit/temphome home
  Scenario: Recall reads only the caller's session
    Given a temp home whose SQLite session store backs the tool pipeline, with history_read registered
    And session "s1" says "plan the release", "ship on monday", "check the canary", "canary is green"
    And compaction "s1-c1" of session "s1" replaces its messages 1 to 2
    And session "s1" says "roll forward", "done"
    And compaction "s1-c2" of session "s1" replaces its messages 3 to 5
    And session "s2" says "the secret word is walrus", "noted"
    And compaction "s2-c1" of session "s2" replaces its messages 1 to 2
    When history_read runs in session "s1" asking for page 1
    Then the call succeeds
    And the result renders exactly, in order:
      | session | message | compaction | role      | text             |
      | s1      | 1       | s1-c1      | user      | plan the release |
      | s1      | 2       | s1-c1      | assistant | ship on monday   |
      | s1      | 3       | s1-c2      | user      | check the canary |
      | s1      | 4       | s1-c2      | assistant | canary is green  |
      | s1      | 5       | s1-c2      | user      | roll forward     |
    And the result ends with "[page 1 of 1; 5 replaced events]"
    And the result does not contain "walrus"
    When history_read runs in session "s1" asking for the event of message 1 of session "s2"
    Then the call fails with "recall/not-in-session"
    And the recall tools opened no session but "s1"

  # proof: service:sqlite-embedded; deps: temp home store with FTS5
  Scenario: Body words rank below titles
    Given a temp home with a SQLite session store and its FTS5 index
    And session "here" whose messages are "what changed today", "nothing yet"
    And session "sa" whose messages are "deploy", "done"
    And session "sb" whose messages are "check the logs", "deploy deploy", "the deploy failed"
    And session "sc" whose messages are "unrelated work", "nothing here"
    And the full-text index alone ranks session "sb" above session "sa" for "deploy"
    And the session list titles session "sa" "deploy" and session "sb" "check the logs"
    When the owner lists the "@" completions for "deploy" in session "here" through the session routes
    Then the session mentions are exactly, in order:
      | @[deploy](dsh-session:sa)         |
      | @[check the logs](dsh-session:sb) |

  # proof: service:sqlite-embedded; deps: temp home store and blob directory
  Scenario: Deleted image is quarantined once
    Given a temp home with a SQLite session store and an attachment store on its blob directory
    And the image "diagram.png" is saved in the attachment store
    And session "s1" carries the image in two user messages
    And a reader of the image in session "s1" gets its saved bytes
    When the image's object is deleted from the blob directory
    And two readers resolve the image in session "s1" at the same time
    Then both readers get a placeholder and no image bytes
    And both readers get the same placeholder bytes, naming "diagram.png" and the class "not-found"
    And session "s1" holds exactly 1 "attachment/quarantined" event
    And the history of session "s1" carries the placeholder in place of both images
    When session "s1" is reopened from its log
    Then the reopened history is the history before it was reopened
    When a third reader resolves the image in the reopened session "s1"
    Then it gets the same placeholder bytes
    And session "s1" holds exactly 1 "attachment/quarantined" event
