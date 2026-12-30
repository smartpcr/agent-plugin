@story-harness:DSH-M5 @phase-rehearsal-finding-repair-recovery @stage-upload-resume-language-and-host-notice-repair-on-main @setup-inline
Feature: Upload resume language and host notice repair on main
  Stage 23.1 (P-273): a confirmed upload with a masked value goes on after a kill, the
  owner's language follows every browser, and an open page keeps its host notice.
  X is this stage's PR head, M its merge base with origin/main, C the commit of the PR's
  proof and B its merge base. The lettered cases are those of implementation-plan.md.

  # proof: service:dsh-process, service:sqlite-embedded, service:loopback-http
  Scenario: A confirmed upload with a masked value resumes after a kill
    Given the built "dsh" on a temporary home with two stored secrets of equal length, used in the reverse order of their names and overlapping in the session's raw log
    When the preview is confirmed, the process is killed while the receiver holds its answer behind the first window of 4 records, and "dsh" is started again on that home
    Then the log read after the kill has its last "session-upload/delivered" at the seq of the first window's last record and no "ended"
    And after the restart the upload ends "completed" without a new confirmation or a model request
    And the requests after the restart carry exactly the previewed records behind the watermark, each once and in order
    And the records of the held request are the only ones that arrive both before and after the kill
    And both values are masked before and after the restart, the overlap as one "[redacted]"
    And "authorised" names both references in "masked_refs", and no upload event, host log line or request holds a value

  # proof: service:dsh-process, service:sqlite-embedded, service:loopback-http, service:go-toolchain
  Scenario: A changed or missing secret sends nothing after a restart
    Given a "dsh" built at B in a detached worktree and named in "DSH_TEST_LEGACY_BIN"
    When uploads killed as above are started again after (a) one secret changed, (b) one was removed, (c) one of two that held the same value changed, and (d) B's program was the one killed
    Then each upload ends "needs-reconfirmation" and its state folds
    And the receiver's count of requests, read after the host has stopped, is the one at the kill
    And only the event of (d) has neither "masked_refs" nor "masked_at"
    And the host log gives a reason and holds no value

  # proof: service:sqlite-embedded, service:loopback-http
  Scenario: Shared and overlapping values fail closed
    Given uploads stopped after their first window, and for each a second service whose store has released nothing and lists its lookups
    When each is resumed after the change of its case, (a) to (k) and the unchanged ones
    Then in (a) to (k) the upload ends "needs-reconfirmation" and the receiver gets no further request
    And in (a), (b), (c) and (f) to (k) the digest and the fingerprint, computed again, equal the recorded ones
    And in (g) and (h) no reference was looked up, and in every other case the ones in "masked_refs" and no other
    And the unchanged ones, and those where only a value in no record changed or was used, end "completed" with the confirmed digest
    And "abcXYZdef" is sent as one "[redacted]" when its two values were released in the other order

  # proof: service:sqlite-embedded, service:loopback-http
  Scenario: A value released while the consent is computed sends nothing
    Given previewed sessions and a redactor that uses one more reference when the consent's pass hands it record 3
    When each preview is confirmed with that value placed as in (a) to (e)
    Then in (a), (b) and (c) "Authorise" returns "upload/needs-reconfirmation" for the values and not for the digest, with no "authorised", no request and no installation identifier
    And their new preview masks the value in every record, and once confirmed it ends "completed", names the reference and sends no value
    And in (d) the first confirmation ends "completed" and the event has no "masked_refs"
    And in (e) the event has no "masked_refs" and the hash of no lines, the confirmed records are sent, and a resume on the same store ends "needs-reconfirmation" with no further request

  # proof: service:sqlite-embedded, service:loopback-http
  Scenario: A secret store that changes during a pass never unmasks a record
    Given sessions with a released value in records 1 and 4 and a redactor that changes the mounted store at records 3 and 5
    When the store changes in the passes of (a) to (g)
    Then in (a), (b), (c) and (f) the upload ends "completed" with the confirmed digest
    And in (d) and (e) "Authorise" returns "upload/needs-reconfirmation" for the values and not for the digest and leaves nothing behind, and a new preview is confirmed and ends "completed"
    And (g) ends "needs-reconfirmation" and the receiver gets no further request
    And in all seven the event names the reference and the hash of both records' lines, and no preview, event or request holds the value

  # proof: service:sqlite-embedded, service:loopback-http, service:repo-files
  Scenario: A missing secret store ends only an upload that needs it
    Given uploads stopped after their first window, with the stores of (a) to (h) at consent and at the resume
    When a second service on the same log and home resumes each
    Then in (a) to (d) the event has no "masked_refs" and the hash of no lines, nothing is looked up, and the upload ends "completed" with the confirmed digest
    And in (e) to (h) it ends "needs-reconfirmation" and the receiver gets no request after the first window's
    And no request holds a value that was released at consent
    And the four existing resume tests pass, and their functions are the ones at M

  # proof: golden, service:go-toolchain, service:repo-files
  Scenario: The persisted inventory holds the new shape of the authorisation
    Given a clean checkout of X with "origin/main" fetched, and M
    When "TestInventory" runs there without "-update" and "persisted.golden" and "persisted.notes" are compared with those at M
    Then it exits 0 with one "--- PASS" line
    And "persisted.golden" has "session-upload/authorised 1" with another fingerprint than at M
    And "persisted.notes" keeps every line of M and gains one "session-upload/authorised 1->1" line with that fingerprint and "compatible:"
    And without that line "store.CheckInventory" names "session-upload/authorised"

  # proof: service:chromium
  Scenario: A second browser shows the stored language of the owner
    Given a home whose owner stored "zh" before the host started, and profiles that ask for "en" and "de"
    When both sign in, here and on a host built at B
    Then here both pages have <html lang="zh"> and a Chinese fragment arrives on the second's stream
    And at B the second page has <html lang="de">

  # proof: service:chromium
  Scenario: The owner chooses the language in Settings
    Given a running host with no stored language and profiles that ask for "en" and "de"
    When the owner chooses Chinese in Settings, General, signs in with the second, restarts the host, tries a language that is not offered and returns to the browser's language
    Then each page has the language and the card label that P-273 (3) gives it

  # proof: service:chromium
  Scenario: An open page keeps the host notice through a normal stop
    Given a page that is connected to a running host
    When the host is stopped normally 20 times, and "ui.product" is unloaded in a host that keeps running
    Then in 20 runs of 20 "#product-gone" is visible and "#nav", "#shell-header" and "#aside" are unchanged
    And the unload removes "#product-gone" from the open page

  # proof: service:go-toolchain, service:repo-files
  Scenario: The three vet findings of main are gone and no test changed (P-280)
    Given a clean checkout of X with "origin/main" fetched, and M
    When the harness gate runs there through "vet"
    Then it exits 0
    And each of P-280's three files has its line directly above the import it names, and its diff from M adds only that line or is empty
    And the vet baseline and the analyzers have no diff

  # proof: service:github-test-repo, service:repo-files
  Scenario: The proof is quoted on the pushed commit and its baselines fail
    Given the PR's Rehearsal repairs (P-273) block with B and C, read live, and X the PR's head
    When git compares C with "origin/main" and X, and the hosted run that the block names is read
    Then the merge base of C and "origin/main" is B, C is an ancestor of X, and only this stage's e2e commits under "src/harness" follow it
    And the block quotes exit code 0 for every run at C
    And it quotes one failure each at B for the resume, the second browser and the stopped host
    And it names the program built at B with its SHA-256 for "TestUploadOfAnOldHostEndsUnsent"
    And it has the check of "Stopping()" and the four review points with lines that exist at C
    And the hosted run's head is C or a clean merge of main on it, with both jobs "success" in at most 3 attempts

  # proof: service:github-test-repo, service:repo-files
  Scenario: A review fix after the proven commit moves the proof (P-276)
    Given the PR's Rehearsal repairs (P-273) block with B and C, read live, and X the PR's head
    When the replaced proof below it is read, and git lists the commits after that proof's commit
    Then a commit after the replaced C changes "src/harness", and the newest such commit is C
    And every run that the block quotes was made in a tree of the new C or B
