@story-harness:DSH-M5 @phase-senders-uploads-importer-and-updater @stage-updater-and-page-update-status @setup-inline
Feature: Updater and Page Update Status (Stage 3.6)
  `dsh update` installs a release only when its manifest is signed by a compiled-in key and, on
  Windows, when the old and the new program carry one verified signer. A host that was started
  before the swap keeps its image and shows that a restart is pending. The scheduled check is a
  sender: it is off by default and reads the manifest and its signature only.

  The stage merged as #906. C is its final code commit, e71b1615, and H its head, f511c9cd. The
  signed run, the evidence rows and the review that the merge left open are Stage 22.10's (P-252),
  so the rows that read them need Stage 22.10's merged pull request. Four of them judge first what
  #906 itself shows. Until Stage 22.10 has merged all fail at the step that says so, never skipped.

  @proof:service:repo-files @venue:gate
  Scenario: One test key pair across publisher and updater (P-14)
    Given the publisher's test key pair in tools/harness-gate and updatefeed's copy of it
    When the updatefeed tests run, and the update tests run with the tag dsh_testupdatekey
    Then both copies are the publisher's files byte for byte
    And "TestTheTestPairIsThePublishersCopy" passes, and "TestTheTestKeyBuildTrustsOnlyTheTestKey" passes in the tagged build
    And a manifest that updatefeed signs with the copied test.key verifies under the publisher's test.pub
    And one changed byte in either copy fails the updatefeed run

  @proof:service:loopback-http @venue:gate
  Scenario: Tampered or foreign-key manifests refused
    Given dsh 0.50.7 built with the test update key, and feeds of 0.50.8 with a tampered manifest and with a foreign key
    When "dsh update --yes" runs from a fresh copy of the program against each feed
    Then each run exits non-zero naming "update/signature", having asked for the manifest and its signature only
    And each copy has its old SHA-256 and no .previous file beside it

  @proof:service:dsh-process @venue:gate
  Scenario: Running host keeps its image (off Windows, P-27)
    Given a clean checkout of this commit in the WSL distribution
    When "TestARunningHostKeepsItsImageUntilRestarted" of internal/cli runs in WSL
    Then it passes: the host reports its old build with a restart pending, and the new build after a restart

  @proof:service:dsh-process @venue:gate
  Scenario: Windows refuses two unsigned builds (P-27)
    Given the Windows lane host
    When "TestWindowsRefusesTwoUnsignedBuilds" of internal/cli runs on it
    Then it passes: the update names update/signature, the copy is unchanged and the host still reports its build

  @proof:service:tempfs @venue:gate
  Scenario: Signer branches swap or refuse on real files (P-27)
    When Install.Run replaces an old program with a new one, for a publisher reader that answers:
      | old signer | new signer | reader error | result   |
      | CN=dsh     | CN=dsh     |              | replaced |
      | CN=dsh     | CN=other   |              | refused  |
      | CN=dsh     |            |              | refused  |
      | CN=dsh     |            | unreadable   | refused  |
    Then a replaced program has the new bytes, and its old bytes are at the returned .previous path
    And a refused one fails "update/signature" with its old bytes and no other file beside it
    And the install tests of internal/update pass on this host and in WSL

  @proof:service:dsh-process @venue:gate
  Scenario: Signed swap on Windows, running host keeps its image (P-27)
    Given Stage 22.10's pull request has merged, and its head is fetched
    When the testsign run on its commit D is read
    Then "TestWindowsSignedSwapKeepsTheHostImage" passed there on the signed builds, on a windows-latest runner

  @proof:service:go-toolchain @venue:gate
  Scenario: The branch takes main with no agent merge (P-201 (1) to (5))
    Given H and the squash commit of #906
    When the merges from a06ae2bc to C are listed, and the merge M that #906 names is among them
    Then each is a merge of Forge's merger, and M made again has M's tree with no conflict
    And C's builtin.go, DH-S-50.md and status.go hold main's rows and this stage's once, and no test of the stage was loosened
    And Stage 22.10's pull request has merged, and its head is fetched
    And the two test commands of P-201 (4), as Stage 22.10 quotes them on D, pass or fail only as P-252 (8) or (9) settles

  @proof:service:go-toolchain @venue:gate
  Scenario: The openpath rows stand once, at P-212's place (P-212 (1), (4))
    Given C and Stage 6.5's commit 14a219eb
    When status.go is read at both and in the tree that git merge-tree makes of them
    Then each of the three files has the five openpath rows once, with their blank line, directly before "otlplog/closed"
    And the merge lists no conflict in status.go
    And "TestEveryReasonHasAStatus" passes on C

  @proof:service:github-test-repo @venue:gate
  Scenario: The repaired main is integrated and the superseded manual rows are replaced (P-216 (3), P-221 (8), P-223 (4))
    Given H and the squash commit of #906
    Then R and R223 are ancestors of C, and the merge that brought R in is made again with no conflict
    And #906 added one line to viewer_access.golden, "product.update.check POST /updates/check shared:403"
    And the rows of fed0beb7 and 0328a3d9 are those at 5154a87b
    And Stage 22.10's pull request has merged, and its head is fetched
    And one signed Windows row and one WSL row cite D, none cites effb26b5, and the two older rows are those at 5154a87b
    And the records, sessionshare, ui/msg and ui/settings commands exit 0 on D

  @proof:service:windows-host @venue:gate
  Scenario: Checkout of the test-signing workflow recovers, and is not counted as the signed swap (P-201 (6) to (8))
    Given H and the squash commit of #906
    When every testsign run of #906's branch is read page by page, up to its total_count
    Then run 51343008810 is among them, and each has one attempt
    And each of the two qualifying runs was on its D, a tree with no submodule and with main's workflow file
    And the record of each names its D, with a clean tree, the signed swap passed and exit 0
    And both passed checkout and signed swap, every other run is listed in #906 with its head and conclusions, and no row or record cites it

  @proof:service:github-test-repo @venue:gate
  Scenario: The Windows and hosted records close the stage, set-aside failures included, with no WSL lane (P-31 (4), P-194, P-249 (1), (4))
    Given H and the squash commit of #906
    Then the lane records of b9096dc6 have their recorded blobs at H, and one commit added them and the alone record and nothing else
    And each failing line of the gate record is listed in #906 with its proof, and no WSL lane record of b9096dc6 exists
    And Stage 22.10's pull request has merged, and its head is fetched
    And the testsign record of D names D, with a clean tree and exit 0

  @proof:service:github-test-repo @venue:gate
  Scenario: The updater is proved in WSL on the commit of its Windows record (P-249)
    Given H and the squash commit of #906
    When the block "WSL proof without a lane (P-249)" of #906 is read with the commits after the one it names
    Then every later commit is a kind that P-249 (5) allows, and the 50.7 rows are unchanged
    And the block's changed packages and pins are those of the diff
    And its Tests, Coverage and Pins runs pass on that commit for every changed package

  @proof:service:github-test-repo @venue:gate
  Scenario: The updater's security-path files have a passing review of the lines that merge (P-250 (1) to (5))
    Given Stage 22.10's pull request has merged, and its head is fetched
    When the reviews of that pull request are read
    Then the review on D passes the six items of P-250 for 9e943710, with one line "P-252 at D" for each file that changed since, and no fail line
    And the reviewer is an agent that wrote none of the files

  @proof:service:github-test-repo @venue:gate
  Scenario: The lanediag gate failure is recorded and left to its owner (P-250 (6), (9))
    Given H and the squash commit of #906
    Then #906 changed none of the five lane files, and its block names the failure, its two lines and Stage 22.7 as its owner
    And Stage 22.10's pull request has merged, and its head is fetched
    And Stage 22.10 quotes the two commands of P-252 (6) on 9e943710, the first with exit code 0 and the second with exit code 1, whose two failed tests P-264 settles

  @proof:service:windows-host @venue:gate
  Scenario: Hosted signing job records the dispatched branch head (P-32 (i), P-39)
    Given Stage 22.10's pull request has merged, and its head is fetched
    When the testsign run on its commit D is read
    Then the testsign record of D names D, with a clean tree and exit 0
    And D's tree has no .cer, .pfx or .p12 file
    And the workflow is the same at D and at W, is started by hand only, reads contents only and names no secret

  @proof:in-process @venue:gate
  Scenario: Test-signing preflight fails, never skips (P-27)
    Given a command runner that records what it is asked to run
    When authsign.Preflight and authsign.Sign run with the thumbprint unset, and then with "not-a-thumbprint"
    Then each returns an error naming "DSH_TEST_SIGN_THUMBPRINT", and the runner was asked for nothing
    And signing with a well-formed thumbprint runs signtool sign once, without "/tr"

  @proof:service:go-toolchain @venue:gate
  Scenario: Signed test is built only with dsh_testsign (P-31)
    Given a clean worktree of H on the Windows lane host, with DSH_TEST_SIGN_THUMBPRINT unset
    When the tests of internal/cli are listed without tags and with the tag dsh_testsign
    Then both lists exit 0, and only the tagged one has "TestWindowsSignedSwapKeepsTheHostImage"

  @proof:service:windows-host @venue:gate
  Scenario: Signed lane mode stops without a thumbprint (P-31)
    Given a clean worktree of H on the Windows lane host, with DSH_TEST_SIGN_THUMBPRINT unset
    When win.ps1 runs with -TestSign, and then with -TestSign -Guarded
    Then the first exits 3 naming "DSH_TEST_SIGN_THUMBPRINT", and leaves no record in the worktree
    And the second exits 2 with the usage line

  @proof:service:go-toolchain @venue:gate
  Scenario: Public build has no update source
    Given a default build of dsh, and a loopback server that counts requests as its update feed
    When "dsh update" runs plainly, with --yes and with --check
    Then each run fails with "no update source"
    And the server got no request

  @proof:service:loopback-http @venue:gate
  Scenario: Check is a sender
    Given an update feed with a newer release, and update.check on a clock that the test moves
    When a host with the check off idles past the check interval, and is taken down
    Then the feed got no request
    When a host with the check on reaches its first check
    Then the feed was asked for the manifest and its signature once each, and for no archive

  @proof:service:chromium @venue:gate
  Scenario: Update status in Chrome (M5-TC-12 browser part, P-47 part 3)
    Given the harness-browser-lane run on H
    When the lane.json of its Linux and its Windows job is read
    Then "TestLaneUpdateStatusCheckNow" passed in both, and failed or was skipped in neither
    And its file was merged as that run had it

  @proof:service:github-test-repo @venue:gate
  Scenario: The evidence made after the merge reached main through Stage 22.10 (P-252 (1))
    Given Stage 22.10's pull request has merged, and its head is fetched
    When its squash commit r is compared with its head X, and with origin/main
    Then r is on main and changes DH-S-50.md, one testsign record and Stage 22.10's own e2e files only
    And the record and the 50.7 rows are the same at X and r, and cite D
    And one comment on #906 links the pull request
