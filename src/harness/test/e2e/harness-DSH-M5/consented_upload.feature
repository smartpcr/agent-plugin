@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-consented-session-upload-and-feedback-upload @setup-inline
Feature: Consented session upload and feedback upload (harness:DSH-M5 Stage 3.2)
  A session leaves the machine only as the redacted records the user previewed
  and authorised (C176, DH-D-VIEW-9, architecture.md I-9): nothing is sent before
  Authorise, exactly the preview is sent after it, and a restart resumes only
  when the redactor fingerprint and the digest still match (INV-M5-2). Feedback
  attaches only a confirmed upload (C182, DH-D-HUMAN-10).

  # proof: service:loopback-http; deps: uploadsink; modernc store on testkit/temphome (service:sqlite-embedded)
  Scenario: Nothing before Authorise, exactly the preview after
    Given a temporary dsh home
    And an upload sink on loopback
    And the home's session "s-up" holds 40 events
    When the upload of events 0..30 is previewed
    And 10 more events are appended to "s-up"
    Then the upload sink has received 0 requests
    When the preview is authorised
    Then the upload ends "completed"
    And the digest of what the upload sink received equals the preview digest

  # proof: service:dsh-process; deps: testkit/dshbin + testkit/launcher on one temp home; uploadsink
  Scenario: Restart resumes only on unchanged fingerprint
    Given a temporary dsh home
    And an upload sink on loopback that holds every request after the first
    And an upload host process authorised the upload of events 0..30 of 40 in batches of 10
    When the launcher kills the upload host once the second batch is held
    And the upload host restarts unchanged on the same home
    Then the restarted upload ends "completed"
    And the digest of what the upload sink received equals the preview digest

  # proof: service:dsh-process; deps: testkit/dshbin + testkit/launcher on one temp home; uploadsink
  Scenario: Restart after a redactor is added sends nothing further
    Given a temporary dsh home
    And an upload sink on loopback that holds every request after the first
    And an upload host process authorised the upload of events 0..30 of 40 in batches of 10
    When the launcher kills the upload host once the second batch is held
    And the upload host restarts with a redactor added on the same home
    Then the restarted upload ends "needs-reconfirmation"
    And the upload sink has received 1 requests

  # proof: service:dsh-process; deps: testkit/dshbin + testkit/launcher on one temp home; uploadsink
  Scenario: The shipped dsh resumes an unchanged upload after a kill
    Given a temporary dsh home
    And the dsh binary is built
    And an upload sink on loopback that holds every request after the first
    And an upload host process authorised the upload of events 0..30 of 40 in batches of 10
    When the launcher kills the upload host once the second batch is held
    And the shipped dsh web starts on the same home with session-upload on toward the upload sink
    Then dsh's upload ends "completed"
    And the digest of what the upload sink received equals the preview digest

  # proof: service:dsh-process; deps: testkit/dshbin + testkit/launcher on one temp home; uploadsink
  Scenario: The shipped dsh refuses an upload authorised under another redactor set
    Given a temporary dsh home
    And the dsh binary is built
    And an upload sink on loopback that holds every request after the first
    And an upload host process with a redactor added authorised the upload of events 0..30 of 40 in batches of 10
    When the launcher kills the upload host once the second batch is held
    And the shipped dsh web starts on the same home with session-upload on toward the upload sink
    Then dsh's upload ends "needs-reconfirmation"
    And the upload sink has received 1 requests

  # proof: service:loopback-http; deps: uploadsink; temp home store
  Scenario: Feedback attaches only a confirmed upload
    When "TestFeedbackAttachesOnlyAConfirmedUpload" runs in "./internal/human/feedback"
    Then that test passes

  # proof: golden; deps: committed render golden internal/ui/sessionpanel/testdata/upload_panel.golden
  Scenario: Upload panel shows the digest
    When "TestUploadPanelShowsTheDigest" runs in "./internal/ui/sessionpanel"
    Then that test passes
