@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-consented-session-upload-and-feedback-upload @setup-inline
Feature: Consented Session Upload and Feedback Upload
  A session leaves the machine only as the redacted records of a preview the
  user authorised; a restart resumes that upload only while its redactor
  fingerprint is unchanged; feedback attaches only a confirmed upload. The
  stage's branch history and its lane evidence are read from its PR head.

  Scenario: Nothing before Authorise, exactly the preview after
    Given a temporary dsh home
    And an upload sink on loopback
    And the temp home's session "s-up" holds 40 events in its modernc store
    When the upload of events 0..30 is previewed
    And 10 more events are appended to "s-up"
    Then the upload sink has received 0 requests
    When the preview is authorised
    Then the upload ends "completed"
    And the upload sink received the records of events 0..30, each once and in order
    And the digest of what the upload sink received equals the preview digest

  Scenario: Restart resumes only on unchanged fingerprint
    Given a temporary dsh home
    And the dsh binary is built
    And an upload sink on loopback that holds every request after the first
    And an upload host process authorised the upload of events 0..30 of 40 in batches of 10
    When the launcher kills the upload host once the second batch is held
    Then the killed upload is still authorised with its watermark after the first batch of 10
    When the shipped dsh web starts on the same home with session-upload on toward the upload sink
    Then dsh's upload ends "completed"
    And the upload sink received the records of events 0..30, each once and in order
    And the digest of what the upload sink received equals the preview digest
    Given instead a fresh temporary dsh home and an upload sink on loopback that holds every request after the first
    And an upload host process authorised the upload of events 0..30 of 40 in batches of 10
    When the launcher kills the upload host once the second batch is held
    And the upload host restarts with a redactor added on the same home
    Then the restarted upload ends "needs-reconfirmation"
    And the upload sink has received 1 requests

  Scenario: Feedback attaches only a confirmed upload
    Given a temporary dsh home
    And an upload sink on loopback
    And a feedback draft on the temp home's session "s-up" of 5 events with "attach session" ticked
    When the feedback is submitted without Authorise
    Then the feedback request carries no session records and no upload
    And the upload sink has received 0 requests
    When the attachment's preview is authorised and the feedback is submitted again
    Then the feedback request carries the authorised digest and no session records
    And the digest of what the upload sink received equals the preview digest

  Scenario: Upload panel shows the digest
    Given a preview of 30 records whose record 7 a redactor withheld
    When the session panel of "s1" is rendered for its owner
    Then the HTML equals testdata/upload_panel.golden
    And the panel shows the 30 records, their count, the digest and the confirm button carrying that preview
    And rendering the panel authorised nothing

  Scenario: The branch merges `main` after moving only its own lines and merging the rest under P-66 (3)
    Given this stage's PR head with full history and origin/main fetched, and its description read with gh pr view
    When the Integration (P-82) block's rounds are read against git
    Then (r)'s diff touches only persisted.notes and the e2e README.md and only moves the three session-upload lines and the Stage 3.2 README bullet
    And the three session-upload lines sit directly after feedback/withdrawn 0->1 at (r) and at the head
    And each reorder-kind commit lies within its round, has one parent and only renames feedback.open and FeedbackOpen and moves lines this stage added
    And each round's merge has <p> as parent 1 and an origin/main commit as parent 2, and merge-tree names exactly the block's files and none of msg.go, en.json, zh.json
    And every other merge after (r) on the first-parent chain is a clean Forge merge, none is a round's merge, and the one that brought S9 is listed as ungated (P-57)
    And every lockbusy- log committed before E is named in the Lock refusals (P-64) block under the commit its name carries
    And persisted.golden holds main's search/request line and the three session-upload lines in sorted order
    And the five packages' tests, skipping only Stage 5.6's TestReleaseResumeDoesNotRestoreAnAttachedPlugin (P-146 (1)), report ok on the head
    And #762's comments are read with gh api, and the one Crew fixes index (P-145) comment points to the Crew fixes (P-145) comment and its output parts
    And that comment lists each commit after cae99e9b once, oldest first, as a clean Forge merge or as a suffix commit with its name-status and its P-135 (3c) finding
    And its P-134 (5e) checks on the squash commit exited 0, each output rebuilds to its sha256sum and count, and the selections and verdicts follow from those outputs
    And it records P-145 (3)'s coverage pass for internal/session/upload and internal/ui/feedbackui, and a rerun on the squash commit passes too
    And every non-merge commit after E is a listed lanes-end fix, a crew-fix suffix commit of P-145 (1) or a records or refusal commit of E

  Scenario: E holds no stale `soffice` entry and both records measure the package
    Given this stage's PR head with full history and origin/main fetched, and its description read with gh pr view
    When E, the Main repairs (P-94) block and E's Windows record are read against git
    Then the grep of the soffice CoverageDebt entry on E prints nothing
    And the Main repairs (P-94) block names a repair of that entry which is an ancestor of E and has the shape P-94 requires
    And the Windows record prints the soffice package at 85% or more on line 1479, with no DEBT or removal line for it

  Scenario: E holds Stage 3.9's repair and passed Forge's gates; the run of `a825f821` and the red gates on (m) count for nothing (P-103)
    Given this stage's PR head with full history and origin/main fetched, and its description read with gh pr view
    When S9, K1, K2 and E are read from git and the Forge gates and Lanes blocks
    Then S9 is exactly one hash and S9, 3c1706b6, ee77882f, K1 and K2 are ancestors of E
    And K1 adds only the a825f821 run's outer log and record, and K2 touches only human/feedback and its CoverageDebt line
    And the Forge gates block records K2's grep and a passing proof of the kind that grep calls for
    And E is a single-parent forge-engineer commit, neither ee77882f nor a825f821, with a non-empty diff, whose parent holds S9
    And each commit of ee77882f..E is listed as ungated (P-57), as a log commit (P-104 (5)) or with its Forge result
    And Forge's gates on E passed and both red runs on ee77882f are listed as neither accepted nor lane attempts
    And the Lanes block lists the a825f821 run as superseded and committed byte for byte, and no record of E names a825f821
    And the Windows record prints no failing coverage line for human/feedback
    And no commit of ee77882f..E edits the lanediag or ackprobe tests

  Scenario: Windows attempt 1 on `0440c33f` ends Stage 3.2's lanes, and `changed-coverage` proves its packages in WSL (P-143)
    Given this stage's PR head with full history and origin/main fetched, and its description read with gh pr view
    When the -0440c33- files, the commits after cae99e9b and the P-143 blocks are read against git
    Then the head lists exactly the six -0440c33- names under runs/, each unchanged since cae99e9b
    And the Windows record's lines 2, 1637 and 1725 and its last line are E's commit, the coverage pass, the budget failure and its seal
    And no first-parent non-merge commit after cae99e9b adds a file under runs/
    And the Lanes end (P-143) block names E, the record, cae99e9b, the counts and its closing sentence
    And the Changed coverage (P-143) block's passing WSL run lists B, X(H') and F(p) as recomputed from git and go list
    And that run exited 0 with exactly one changed-coverage line per package of X(H'), each at or above F(p)
    And that run's H' is on the head's first-parent chain, every commit of H'..H0 is a clean Forge merge and H0..H is exactly the crew-fix suffix
    And when a lanes-end fix after cae99e9b changes a .go file, the block's passing Windows run passes the same B, X(H'), F(p), output-line and clean-chain checks for windows
    And every forge-engineer non-merge commit after cae99e9b is listed once in the Lanes-end fixes (P-143) block in P-143 (1a)'s shape
    And when the crew-fix suffix is on the chain, the Crew fixes (P-145) comment on #762 records P-145 (3)'s coverage pass for internal/session/upload and internal/ui/feedbackui
