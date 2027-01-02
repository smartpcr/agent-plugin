@story-harness:DSH-M5 @phase-inspector-timeline-recall-and-chat-import @stage-chat-import-upload-form-and-bundle @setup-inline
Feature: Chat import upload form and bundle (harness:DSH-M5 Stage 9.7)
  The optional bundle x.chat-import (C227, P-284) mounts an upload form that
  only the owner can use. It keeps the uploaded export in a private staging
  folder while x/chatimport stores its conversations, and leaves nothing there.

  # proof: service:sqlite-embedded; deps: the component's routes over a test-created home
  Scenario: Only the owner can import
    Given a composition with "x.chatimport" on
    When a guest and a share viewer request "chatimport.status" and "chatimport.upload"
    Then each answer is 403
    And nothing is staged and no session is written
    And only the owner's navigation shows the entry, and the owner's page answers 200
    And "TestFormIsTheOwnersOnly" of "internal/x/chatimport" passes, which counts no read of the refused files

  # proof: service:tempfs; deps: a generated body, the staging folder in a test-created home
  Scenario: An archive over the limit is cut at the limit
    Given a host whose "maxArchiveBytes" is 1 MiB
    When an upload with no declared length sends a file part of 2 MiB
    Then the answer is 413
    And the staging file reached the limit and never held more than 1 MiB
    And the staging folder is empty and no import was started
    And an export of exactly 1 MiB is imported
    And "TestUploadIsCutAtTheLimit" of "internal/x/chatimport" passes, which measures the file at its removal

  # proof: service:sqlite-embedded; deps: test-created home; a store wrapper that fails on the third import
  Scenario: A failed import still lists what it wrote
    Given a synthetic export of three conversations and a store that fails at the third
    When it is imported through the form
    Then the status region ends as "failed" and names the error
    And it lists exactly the 2 sessions that the store holds
    And a later request for the page shows the same result

  # proof: service:sqlite-embedded; deps: the route behind the real pipeline; the import held by a channel
  Scenario: A second import is busy
    Given a form import held inside its second conversation
    When three more uploads arrive in turn
    Then the one within the limit gets 409 "chatimport/busy" and the two over it, with and without a declared length, get 413
    And after each there is no second staging file, operation or session
    And the held import then ends with its full result
    And "TestUploadDuringAnImport" of "internal/x/chatimport" passes, which counts no read of their file parts in the handler

  # proof: service:tempfs; deps: test-created homes, the guard held through a second fsx.Lock of the test
  Scenario: The staging file is gone on every exit path
    Given the cases of an upload that ends, each with the guard free and with another holder on it:
      | broken upload       |
      | unreadable archive  |
      | failed store write  |
      | stopped component   |
      | finished import     |
    When each case ends
    Then the staging folder is empty and the slot is free in both, with the same answer and result
    And a file put there before the component starts is gone when its routes answer
    And "TestEveryExitRemovesTheStagingFile" of "internal/x/chatimport" passes, which holds the guard at each exit itself
    And "TestBrokenUpload" of "internal/x/chatimport" passes, which cuts the body at each place of the form

  # proof: service:tempfs; deps: the package's seams for the remove function, its time and the log
  Scenario: A staging file that cannot be removed is reported and swept later
    Given the staging code's remove function is replaced and its time lowered only inside "internal/x/chatimport"
    Then "TestE2ECopyLeft" of "internal/x/chatimport" passes, which this suite adds: after a finished import and after a refused upload, the log has one line with no path, file name or title, and the next form import removes the copy before it creates its own file
    And "TestImportWithACopyLeft" of "internal/x/chatimport" passes, which reads the notice, the log, the free lock and slot and the next import
    And "TestRefusedUploadWithACopyLeft" of "internal/x/chatimport" passes, which reads the unchanged refusal and the next upload's sweep
    And "TestRemovalThatFails" of "internal/x/chatimport" passes, which logs one line without a path

  # proof: service:sqlite-embedded; deps: the route behind the real pipeline on an HTTP test server
  Scenario: A body that fails after the file starts no import
    Given a host whose "maxArchiveBytes" is 64 KiB
    When these uploads are sent, each is refused as follows, starts no operation, writes no session, leaves no file and keeps no slot:
      | body                                                          | answer |
      | a further part after the file                                 | 400    |
      | cut off before its closing boundary                           | 400    |
      | a whole form and bytes beyond the limit, no declared length   | 413    |
      | a whole form and bytes beyond the limit, with declared length | 413    |
    Then a whole form followed by bytes within the limit is imported
    And "TestStalledUpload" of "internal/x/chatimport" passes, which stalls in the file part past a lowered handler time
    And "TestRefusedForms" of "internal/x/chatimport" passes, which checks the same after each refused form

  # proof: service:loopback-http; deps: pipeline_test.go's test server with the real pipeline
  Scenario: A handler knows that its body is accepted
    Given the real pipeline on a test server of "internal/host/web"
    Then "TestReadBodyVerdictReachesTheHandler" of "internal/host/web" passes, which sends a whole form and bytes beyond the limit to a route with ReadBody and one without, and a good body to one that answers late
    And "TestReadBodyRefusesAnUnfinishedBody" of "internal/host/web" passes, which cuts, stalls and removes a route under its body

  # proof: service:dsh-process; deps: two built dsh on one test-created home
  Scenario: Two hosts on one home keep each other's imports
    Given the built "dsh" with its test hooks
    Then "TestTwoHostsImportOnOneHome" of "internal/x/chatimport" passes, which runs the second host's start and retention sweep during the first host's import

  # proof: service:github-test-repo; deps: gh api, git patch-id
  Scenario: The upload path's security review passed before the lanes
    Given the merged pull request 1082, its reviews and its "Security review (P-284)" block
    When the review ids over the block's files are computed
    Then review 6584911518 is one COMMENT review by the independent reviewer agent with a pass and evidence for each of the 5 items
    And it was submitted before the first lane of the final evidence commit started
    And the review id at its commit equals the one at the completion head, as the block says
    And a later review of all 5 items passes on a commit whose review id equals the squash commit's, as the block after the merge says

  # proof: service:chromium; deps: preflight browser.Require; the built dsh web
  Scenario: The form works in a browser
    Given a browser that passes the preflight
    Then the browser test "TestLaneChatImportForm" of "internal/testkit/web" passes, which imports the synthetic export from the navigation twice and compares titles and dates with the golden

  # proof: service:dsh-process; deps: the built dsh killed on one test-created home
  Scenario: A host killed half-way leaves nothing half-written
    Given the built "dsh" with its test hooks
    Then "TestKilledImportIsCompletedByTheNext" of "internal/x/chatimport" passes, which kills the host between its first and its last conversation and imports the missing ones after a restart

  # proof: golden; deps: the catalogue golden, the composed-bundle table; a test-created home for the command
  Scenario: Nothing is mounted without the bundle
    Given the shipped web profile as it is, started on a temp home
    When its routes and navigation are listed
    Then neither a chat import route nor the entry exists, and no staging folder is created
    And the catalogue golden has "x.chatimport" and the composed web golden does not
    And "TestOptionalBundlesAreDefaultOff" of "internal/boot/profile/bundles" passes, which composes the profile without the bundle and with it
    And "TestShippedProfilesComposeNoExperimentalEntry" of "internal/boot/profile/bundles" passes, which composes every shipped profile
    And the built "dsh import chat" still imports the synthetic export and makes no staging folder
