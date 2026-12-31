@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-upload-import-and-update-guarded-rehearsal @setup-inline
Feature: Upload, import and update guarded rehearsal
  Stage 3.8 of harness:DSH-M5 (DH-S-50, batches 50.9 and 50.9u). DH-E-STORE-3, DH-E-VIEW-4, DH-E-ELECTRONUPDATER-2
  on Linux and DH-E-WEBAPP-3 run here themselves, against the real dsh and a real browser. Nobody provided the
  upstream sessions, the vendor's endpoint and account, or a second machine. Unless the variable of such a service is
  set, a stand-in plays it: the importer's own fixtures, a recording proxy on loopback, and a Chromium in a network
  namespace of its own. Such a run shows what dsh does; it is no result for the provided service, whose row stays
  dropped in the committed record. The Windows program must be signed under a certificate the host trusts, so
  its proof is the sealed record of the hosted run.

  @proof:service:upstream-sessions
  Scenario: Real upstream sessions imported into a scratch home
    Given a session root with one format-4 session and one older file by their headers, and a scratch home
    When DH-E-STORE-3 runs
    Then it passed for the dsh of this checkout and nothing was skipped
    And the format-4 session was listed once with its events, and importing again added none
    And the older file was refused whole with "upstream/format-unsupported"
    And the listings of the home before and after the import are in the output
    And without the provided service the committed row of DH-E-STORE-3 reads "dropped (environment unavailable: upstream-sessions)" as a rehearsal

  @proof:service:vendor-upload-endpoint @proof:service:tls-proxy
  Scenario: Nothing uploaded before consent, and a confirmed upload survives a restart
    Given an upload endpoint with a test account behind a capturing TLS proxy
    And a feed of N "0.5.0" and N+1 "0.5.1" built from this checkout and signed with the test key
    When DH-E-VIEW-4 runs on Linux
    Then it passed on Linux and nothing was skipped
    And every prompt sent from the page reached the model
    And the capture holds no request to the endpoint before the consent
    And after the consent it holds exactly the confirmed records, those after the kill from the recorded watermark on
    And the upload ended "completed" after the restart
    And the planted value is masked in every record that left the machine
    And without the provided service the committed row of DH-E-VIEW-4 reads "dropped (environment unavailable: vendor-upload-endpoint)" as a rehearsal

  @proof:service:published-release @proof:service:linux-wsl
  Scenario: Binary replaced on Windows and Linux, running host left alone: Linux
    Given a feed of N "0.5.0" and N+1 "0.5.1" built from this checkout and signed with the test key
    When DH-E-ELECTRONUPDATER-2 runs on Linux
    Then it passed on Linux and nothing was skipped
    And the program was N's before the update and is N+1's after it, by checksum
    And the scenario's own checks cover "the running host still reporting N, the pending restart"
    And the tampered archive, the foreign key and the read-only copy were each refused

  @proof:service:published-release @proof:service:windows-host
  Scenario: Binary replaced on Windows and Linux, running host left alone: Windows and macOS
    Given the sealed record of the hosted Windows run at "68315be"
    Then the product and the scenario's test are the same at that commit and at the merge
    And the record passed on windows/amd64 with N "0.5.0" and N+1 "0.5.1" and two different checksums
    And the committed rows of DH-E-ELECTRONUPDATER-2 read
      | lane    | result                       | run kind  |
      | wsl     | passed                       | rehearsal |
      | windows | passed                       | rehearsal |
      | macos   | not run (macos-return-stage) | rehearsal |

  @proof:service:second-machine-browser
  Scenario: Old pages offer a reload after update
    Given a feed of N "0.5.0" and N+1 "0.5.1" built from this checkout and signed with the test key
    When DH-E-WEBAPP-3 runs on Linux with the second browser at another network address
    Then it passed on Linux and nothing was skipped
    And the program was N's before the update and is N+1's after it, by checksum
    And the scenario's own checks cover "one address over TLS, the sign-in notice, the owner's language, the stopped host, the reload offer, no reload by itself, the kept draft"
    And without the provided service the committed row of DH-E-WEBAPP-3 reads "dropped (environment unavailable: second-machine-browser)" as a rehearsal

  @proof:in-process
  Scenario: Updater lanes need a pass or a permitted exclusion, never missing or rehearsal-only evidence
    Given DH-S-48 closed and six in-memory DH-S-50 records marked "counted" whose other scenarios pass, each with a counted passed wsl row naming a batch 50.9u record
    And on lane windows the records hold
      | case | run kind  | result                                                   | preflight                         |
      | a    |           |                                                          |                                   |
      | b    | rehearsal | passed                                                   | --                                |
      | c    | counted   | passed                                                   | --                                |
      | d    | counted   | dropped (environment unavailable: service:windows-host)  | preflight-DH-E-ELECTRONUPDATER-2  |
      | e    | counted   | dropped (environment unavailable: service:windows-host)  | --                                |
      | f    | counted   | failed                                                   | --                                |
    When GuardedBatchState runs for M5GuardedBatches "50.9" on each
    Then the states are
      | case | state      | a blocker names                                         |
      | a    | incomplete | no counted row on lane windows                          |
      | b    | incomplete | is a rehearsal row; a rehearsal never counts            |
      | c    | complete   |                                                         |
      | d    | complete   |                                                         |
      | e    | incomplete | without the preflight link it is not dropped (D-M5-5)   |
      | f    | incomplete | result "failed"                                         |

  @proof:service:repo-files
  Scenario: Credential-policy row is open, not dropped
    Given the committed DH-S-50 record and the sealed 50.9 runner record at "a3ddb64"
    When harness-gate checks the harness:DSH-M5 records (C238)
    Then the row of DH-E-STORE-4 reads "open (credential policy)" in both and nothing of it was started
    And the record is accepted as a rehearsal, which never completes batch 50.9

  @proof:service:github-test-repo
  Scenario: The two lane records cover Stages 3.6, 8.5, 10.4, 22.16, 22.17 and 23.1 and the proof that was Stage 3.13's (P-249 (6), P-248 (6), P-256 (6), P-258 (2), P-266 (6), P-268 (3), P-273 (6))
    Given Stage 3.8's pull request and its final evidence commit E, read with gh and git
    Then its lanes block names for each stage the merge commit of its pull request, an ancestor of E
      | line                                       | pull request |
      | Two-lane proof of Stage 3.6 (P-249 (6))    | 906          |
      | Two-lane proof of Stage 8.5 (P-248 (6))    | 943          |
      | Two-lane proof of Stage 10.4 (P-256 (6))   | 907          |
      | Two-lane proof of Stage 3.13 (P-258 (2))   | 752          |
      | Two-lane proof of Stage 22.16 (P-266 (6))  | P-266 (1)    |
      | Two-lane proof of Stage 22.17 (P-268 (3))  | P-268 (1)    |
      | Two-lane proof of Stage 23.1 (P-273 (6))   | P-273 (1)    |
    And both lane records name E, are sealed and qualify under P-194 (1)
    And the Coverage figures list gives each record's own figure for the nineteen packages of P-258 (2)
      """
      connect/connector/skillset
      connect/mcp/fleet
      context/skill/fsprovider
      context/skill/harnessdocs
      boot
      delegate/workflow/engine
      delegate/workflow/tools
      host/inspect/inspecttest
      session/upstreamimport
      storage/retention
      testkit/fakesoffice/cmd/soffice
      testkit/scenario
      testkit/stubmcp
      testkit/stubmcp/cmd/stub-mcp
      wire/plugin/manifest
      world/sandbox/winacl
      world/ssh/remoteexec
      x/browsermcp
      x/computermcp
      """
    And the Commit cells of steps "49.12, 49.13, 49.14, 50.7, 55.8, 57.10, 57.11, 57.12" are blank at the pull request's head
