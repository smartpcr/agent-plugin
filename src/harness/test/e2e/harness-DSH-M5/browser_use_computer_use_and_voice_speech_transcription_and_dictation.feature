@story-harness:DSH-M5 @phase-browser-use-computer-use-and-voice @stage-speech-transcription-and-dictation @setup-inline
Feature: Speech Transcription and Dictation
  The x.speech providers, the speech.transcribe route and the dictation control
  in Chrome (Stage 6.5, PR #913), and the evidence its pull request gives.
  E is b54c8a7cca8253e29fb47a20ca763073923cfa12, the final evidence commit.

  Scenario: Command recogniser transcribes, nothing kept
    Given speechstub as command provider and a temp home
    When one recording is transcribed
    Then the text is returned
    And the home contains no audio or transcript file afterwards

  Scenario: Remote provider is a sender
    Given the remote provider selected and the fake speech endpoint configured as the speech-audio endpoint
    When transcription is requested with speech-audio disabled
    Then the error's own reason is "speech/sharing-off", the gate's "sharing/disabled" is its cause and the endpoint recorded zero requests
    When transcription is requested with the master sharing switch off instead
    Then the error's own reason is "speech/sharing-off", the gate's "sharing/off" is its cause and the endpoint recorded zero requests
    And with speech-audio shared the same request reaches the endpoint once

  Scenario: Every speech code has an exit status (P-18)
    Given x/speech declaring "speech/sharing-off" and its other reasons
    When "go -C src/harness test ./internal/cli/output -run TestEveryReasonHasAStatus" runs
    Then it passes and every speech reason is known to the output package
    And the status of a bare "speech/sharing-off" error is Denied
    And the status of each wrapped refusal of the remote provider equals its gate cause's, Denied

  Scenario: Both speech census entries hold under main's sender rule (P-205 (5))
    Given a clean checkout of the stage's PR head, and its squash commit on main
    When "GOWORK=off go -C src/harness test -count=1 -run 'Census|Sender' ./internal/archtest" runs on the PR head
    Then it exits 0
    And at both commits the supply of "internal/x/speech/remote" holds "permit:speech-audio"
    And at both commits the supply of "internal/x/speech/core" starts with "never dials:" and names "x/speech/remote" and "permit:speech-audio"

  Scenario: Stale draft revision not overwritten
    Given Chrome on a session page with the composer island and a draft at revision 4
    When a recording starts there and the composer's save of the text it was recorded over lands as revision 5 before it is stopped
    Then the recording's transcript arrives tagged revision 4
    And the draft on the page and in the store is unchanged at revision 5
    And the text is offered with Insert and Discard, and nothing was sent
    And the page's send button, once pressed, does reach the watched prompt route

  Scenario: Dictation in Chrome
    Given Chrome with the fake media device and x.speech on, and "before after" in the composer
    Then the voice control is inside "#composer-controls" after the model picker, and nowhere else
    When the user puts the caret after "before ", dictates and stops
    Then the text appears at the caret
    And one undo removes exactly that text
    And the send button was not triggered

  Scenario: Composer seat opened, composer unchanged
    Given ui/composer with composer.controls declared and only the model picker contributing
    When "go -C src/harness test ./internal/ui/composer" runs
    Then it exits 0 and the goldens idle-en, idle-zh, running-en and running-zh are the committed ones, byte for byte
    And the shell's regions list composer.controls as List, drawing the model picker alone

  Scenario: Insert without the composer island
    Given Chrome on a session page whose composer island is not loaded, with a draft at revision 3 and x.speech on
    When a transcript captured at revision 3 is accepted
    Then "dsh:insert-text" went unhandled
    And the stored draft, read back through composer.draft, ends with the text at revision 4
    When another tab moves the draft on during the next recording and its transcript is accepted at the stale revision
    Then composer.draft answers 409 and leaves the draft as the other tab saved it
    And the fragment shows Insert and Discard, and nothing was sent

  Scenario: Probe clip committed and readable (P-34)
    Given the checkout
    When "go -C src/harness test -count=1 -v -run '^TestXCUA4ProbeClip$' ./internal/testkit/scenario" runs
    And "GOWORK=off go -C src/harness test '-tags=' -list . ./internal/testkit/scenarios/..." runs
    Then both exit 0, the first prints "--- PASS: TestXCUA4ProbeClip" and no line of the second starts with "Test"
    And the committed probe.wav is RIFF WAVE, 16 000 Hz, 1 channel, 16 bits and at most 2 s
    And the first line of probe.txt is "hello world"
    And no Go file under src/harness but the check test names the retired clip variable

  Scenario: A failed start is tried once more (P-202 (2) to (4))
    Given the command provider whose first start never starts with "sandbox/launch-failed" and whose second runs speechstub
    When one recording is transcribed
    Then the text is returned
    And the run function and Plan were each called exactly twice
    And the second start had another recording directory with the same bytes, the first one being gone, and the same deadline
    And the run directory is empty

  Scenario: Two failed starts end the call (P-202 (5))
    Given the command provider whose every start never starts with "sandbox/launch-failed"
    When speech.transcribe is called through its route
    Then the run function was called exactly twice
    And the error's own reason is "speech/unavailable" with "sandbox/launch-failed" kept as a cause
    And the answer is 503 with a Retry-After header
    And the run directory is empty

  Scenario: Nothing else is started again (P-202 (2), (4), (6))
    Given the command provider scripted for a non-zero exit, no text, sandbox/exec-failed, survivors, a caller that cancels, a provider that closes and a deadline that passes
    When each recording is transcribed
    Then the run function was called exactly once in every case
    And the deadline case is "speech/timeout", the close case is "speech/unavailable" and every other case is "speech/failed"
    And no other provider was asked and every run directory is empty

  Scenario: Audio and token never leave in clear text (P-202 (11))
    Given remote.Config with a credential
    When WithDefaults runs over the six URLs of P-202 (11)
    Then "http://speech.example/v1" and "http://192.0.2.10/v1" are refused with an error that does not hold the credential reference
    And "http://127.0.0.1:8080/v1", "http://[::1]:8080/v1", "http://localhost:8080/v1" and "https://speech.example/v1" are accepted

  Scenario: The security review covers the PR head (P-202 (8) to (12))
    Given PR #913, its reviews and its completion head
    When the P-202 review id is computed for the passing review's commit and for the completion head
    Then one COMMENT review by an independent reviewer agent passes items (1) to (6), each with a path and line or a test name at its commit
    And no later review holds a fail line
    And both ids are equal and not empty
    And the PR's "Security review (P-202)" block names the files, the six items and Forge's review crew, and asks for no human sign-off

  Scenario: The security review covers the code that merged (P-202 (13), P-275 (7))
    Given PR #913, its reviews and its completion head
    When the P-202 review id is computed for the passing review's commit and for the merge commit GitHub gives for the PR
    Then one COMMENT review by an independent reviewer agent passes items (1) to (6), each with a path and line or a test name at its commit
    And no later review holds a fail line
    And both ids are equal and not empty
    And the one "Security review after the merge (P-202)" block of PR #913, in the evidence comment its pointer line names, gives that merge commit, both ids and "covered by review" with that review's id

  Scenario: The model picker is held to the floor, not to its old pin (P-222 (1), (2))
    Given E and its two qualifying lane records
    When "GOWORK=off go -C tools/harness-gate test -count=1 -run 'Coverage|Debt|Changed' ." runs on E
    Then it exits 0
    And no entry of coverage.go at E names internal/ui/modelpicker
    And the diff of coverage.go up to E deletes that one entry line and adds none, or is empty
    And neither record holds a "remove its CoverageDebt entry" line

  Scenario: The catalogue test waits until a stopped host's files are free (P-222 (3))
    Given E checked out on the Windows lane host, and PR #913's description
    When "GOWORK=off go -C src/harness test '-tags=' -race -v -count=3 -timeout 30m -run '^(TestReleaseWebServesTheCatalogue|TestRemoveHomeWaitsForAHeldDatabase)$' ./internal/boot/builtin" runs on E
    Then it exits 0 with three passes of each test
    And the "Other failures seen (P-194)" block quotes the second test failing with "temphome: removing" without its removeHome call
    And at E the catalogue test calls removeHome between temphome.New and launcher.Spawn
    And the diff of release_catalogue_test.go up to E removes no line

  Scenario: The final evidence commit holds #944 with its repair (P-223 (5))
    Given E, and R223 found on origin/main as P-223 (3) finds it
    When "GOWORK=off go -C src/harness test -count=1 -run '^TestEveryReasonHasAStatus$' ./internal/cli/output" runs on E
    And "GOWORK=off go -C src/harness test -count=1 ./internal/ui/msg/ ./internal/ui/settings/" runs on E
    Then both exit 0 and R223 is an ancestor of E
    And status.go at E holds the "hooks/trust-refused" row once, and E is not d25d7c52

  Scenario: The final evidence commit holds the repaired tests and fresh generated files (P-230 (5))
    Given E, and R230 found on origin/main as P-230 (3) finds it
    When "DSH_GATE_SELF=1 GOWORK=off go -C tools/harness-gate test -count=1 -v -run '^TestS17InputsValueShapes$' ." runs on E
    And "GOWORK=off go -C src/harness test '-tags=' -count=1 ./internal/boot/catalog/ ./tools/catalog/" runs on E
    And "GOWORK=off go -C src/harness test '-tags=' -v -count=3 -timeout 30m -run '^TestServerThatStopsReadingCannotHoldTheClient$' ./internal/connect/lsp/stdio" runs on E
    Then all three exit 0 with one pass of the shapes test and three of the last, and R230 is an ancestor of E
    And the numstat up to E shows no deleted line in the four generated files
    And optional.yml at E holds each of the four x.speech and x.voice-input entries exactly once
    And preflight_reread_test.go at E is blob 276fc8cbd44a83ff668cc6fc774938842ebef0cf, and E is none of 06b4aa3f, 5521e8e0 and 91584a77

  Scenario: The recorded asset audit passes on the final evidence commit (P-237 (2), (6))
    Given E, which PR #913's "Lanes and records" block names, and the "Audit run (P-237)" block
    When the recorded audit is read against E's audit test, its feature file and voice.js
    Then the block runs P-237 (2)'s audit command on a clean checkout of E with those three file ids
    And its output passes both scenarios without a skip, a failure, a panic or "voice.js is embedded", and ends "exit: 0"
    And the audit test at E holds "voiceinput.Island()" and the diff of harness-DSH-M3 up to E deletes no line

  Scenario: The dictation test that GitHub's jobs failed passes on the final evidence commit (P-237 (2))
    Given clean checkouts of E on the Windows lane host and, on ext4, in the lane's WSL distribution
    When P-237 (2)'s dictation command runs once on each host
    Then each run exits 0 with one "--- PASS: TestLaneDictationIntoTheComposer" line, no skip and no "sandbox/exec-failed"
    And the run left no "dsh-lane-speech-" directory in the WSL user cache

  Scenario: Every lane record belongs to the final evidence commit now in force (P-237 (1), (2), (3), (3a), (5), P-254 (6), P-261, P-268)
    Given PR #913's head and description, and E, which its "Lanes and records" block names
    When git reads the commits after E, this stage's own lane files and the lines of history the block quotes
    Then 6e014af8, 2e5d37d2, R223, R230, R254, R261, R268 and both commits of the first conflict are ancestors of E
    And no agent commit after E changes a file outside the runs directory
    And no own record is on a commit that holds b8c4ec9d without R254, or on 5521e8e0 or 91584a77, and the block lists each one and names only E's two qualifying records as lane proof
    And the block replaces 6e014af8, 2e5d37d2, db807f25, 2db348df and 38869fa0 in that order, up to E
    And each source repair of rule (a) has its failure and its cause, and is an ancestor of E
    And each conflict of rule (c) has its two commits, Forge's merge and what was put back, and git merge-tree lists every file it changed
    And rule (d) holds for 2e5d37d2: its three files have P-261's hashes, one commit added only them before E's first record, and TestThreeConcurrentStreams failed alone
    And rule (e) holds for 38869fa0: one interrupted run, its files alone in the interrupted folder, added by an ancestor of E
    And the block gives every check of P-237 (2) on E, with the shapes log of a clean E that ended before E's first record
    And E counts from zero, 5521e8e0 and 91584a77 are ended, and the plan gaps settled by P-237 and P-261 are named

  Scenario: After the bound, the lanes go on by standing launches (P-241)
    Given PR #913's head and description, and the commit of main that added P-241
    When the launches of "Standing launches (P-241)" are read with their launcher logs at the head
    Then the eleven refusal logs of 6e014af are unchanged since b56e26f1, and the sixth held refusal's entry ends "Settled by P-241 (#970)."
    And every stamp of 6e014af is 20261226T1214Z or earlier, or later than P-241's own minute
    And each launch has one invocation with "--stand 1440m" and no "--wait", and the stamps of one lane and E rise
    And each launcher log has a valid seal, stands 24 hours right after its lock line, took the lock, and ended in its command's exit or at its hold
    And the lane and the evidence commit in each launch's heading are those of its ticket, its checkout, its log's name and the command its filed log gives
    And so each launch is one run, attempt 1 of 3, with its sealed end and its filed log, and nothing is lost, refused or a plan gap
    And no refusal log is stamped after the bound, and each run on a clean merge has one gates line with its record
    And E's "Filing" list is exactly E's lane files, each with its hash and one adding commit, and no commit adds more than 20 files
    And no commit of the stage was made while a launch was running

  Scenario: Every pointer on the PR fits its comment and the three redacted records changed in nothing else (P-275)
    Given PR #913's description and evidence comments, and commit 2a043670 with its parent
    When the three files of P-275 are redacted again in memory from the parent's bytes
    Then every pointer fits its comment, and the one for comment 8211723112 is P-275 (1)'s
    And the built description holds both headings of that comment, and the corrections with the three files, the hashes, the seals and the outdated sentences
    And the description has at most 62000 characters, the three frozen comments are P-275 (8)'s, and every other one has at most 60000
    And commit 2a043670 changes exactly those three files
    And 3, 1 and 1 tokens are replaced, and each result is byte for byte the file at 2a043670 and on origin/main, with the table's hashes
    And only the last file has a seal, valid and new
    And with one more byte changed the check fails for each file
    And no text on #913, the quoted output of this suite included, holds one of the tokens
    And nothing this run has printed holds one of the tokens or a launch token of any other host
