@story-harness:DSH-M5 @phase-later-framework-pieces-and-small-tools @stage-vendor-search-range-image-and-typescript-client @setup-inline
Feature: Vendor search, range image and TypeScript client (harness:DSH-M5 Stage 2.4)
  Model-backed search (web.vendor.search, DH-D-CONNECT-11, C170) logs its
  auxiliary request in the session before it is sent and labels an answer
  without structured sources "unsourced", warning on the third in a row. A
  worksheet range renders to one image (DH-D-MEDIA-7, C171): the sheet and cells
  are checked before soffice starts and the workbook is never written. The
  TypeScript client (DH-D-SDK-11, C172) is generated from the protocol schema
  and checked in. The stage's integrated head keeps the stated conflict
  resolution, and the lane records of Stage 2.7, its Lane Proof stage, stand
  on an evidence commit that holds it (P-57, P-71, P-72). Every service is
  started by the test: the vendor search is a loopback httptest fake, soffice
  is the fake program built into a temp directory, and git reads this clone.

  # proof: service:loopback-http; deps: httptest fake started by the test
  Scenario: Search request logged before send
    Given the fake vendor search on loopback, stamping each request it receives from the shared sequence
    And the vendor API key is stored in a temporary secret store
    And web.vendor.search over the fake is the web service's search provider
    And a fresh in-memory session whose log stamps each append from the shared sequence
    When the model calls web_search with the query "go release notes"
    Then the session log holds one "search/request" event for the query "go release notes" with the credential kind "api-key"
    And the fake recorded one HTTP request for the query "go release notes"
    And the "search/request" event was appended before the fake recorded the HTTP request
    And the "search/request" event carries no API key
    And the web_search result lists the fake's sources

  # proof: service:loopback-http; deps: httptest fake
  Scenario: Unsourced answers labelled and warned
    Given the fake vendor search on loopback, answering every query without sources
    And the vendor API key is stored in a temporary secret store
    And web.vendor.search over the fake is the web service's search provider
    And a fresh in-memory session whose log stamps each append from the shared sequence
    When the model calls web_search 3 times, with the queries "q1", "q2" and "q3"
    Then each of the 3 results carries "unsourced" with its answer's text and no source
    And results 1 and 2 carry no warning
    And result 3 carries the unsourced-run warning
    And the provider raised the warning on its status once
    And the session log holds 3 "search/request" events

  # proof: service:fake-soffice; deps: testkit/fakesoffice and t.TempDir()
  Scenario: Invalid range refused before soffice starts
    Given the fake soffice, recording each start
    And a workbook "book.xlsx" with the sheets "Summary" and "Data" in the workspace
    And office_render over office.service on the fake soffice, for a model with image input
    And the workbook's sha256 is noted
    When office_render renders the range "Missing!A1:B2" of "book.xlsx"
    Then it fails with "office/range"
    And the fake soffice recorded 0 starts
    When office_render renders the range "Data!A1:B2" of "book.xlsx", saving the image to "out"
    Then the result is one image of the range "Data!A1:B2"
    And the saved image is the fake soffice's fixed range PNG
    And the fake soffice recorded at least 1 start
    And the workbook's sha256 is unchanged

  # proof: golden; deps: committed generated client
  Scenario: Generated TypeScript client equals the checked-in copy
    Given the protocol schema at HEAD
    And the tsgen command built from internal/wire/tsgen/cmd/tsgen
    When tsgen runs on a temporary root holding only that schema
    Then it writes "client.ts" and "protocol.ts" into the root's client directory
    And every file it writes equals its copy in src/harness/clients/typescript/ byte for byte
    And every file it writes equals its copy committed at HEAD byte for byte
    And src/harness/clients/typescript/ holds only the generated files and the hand-written "transport.ts"

  # The last two scenarios read Stage 2.7, which has not merged. They carry
  # @p72-lane-proof, which the default run excludes so they cannot fail the
  # package's shared run. Stage 2.4 stays open (P-72 Status) until both pass in
  # a run with DSH_M5_VSR_LANE_PROOF=1.

  # proof: golden; deps: committed tools/harness-trace limit pages and allevents/testdata at Stage 2.7's E (P-72), read from a full-history checkout of origin/main holding Stage 2.7's squash, E fetched from its PR head, lane Go toolchain (service:go-toolchain)
  @p72-lane-proof
  Scenario: Integrated head keeps planned marks and notes consistent
    Given git is on PATH and this clone has full history
    And origin/main is fetched fresh with "git fetch origin main"
    And Stage 2.4's squash commit "b3b6c71c" of PR #714 has the tree of its PR head "73fedad9"
    And that PR head is Forge's two-parent merge of origin/main holding the stated resolution
    And Stage 2.7's merged PR "Vendor Search Range Image and TypeScript Client Lane Proof" is fetched from origin
    And its final evidence commit E, named by its lane records, holds "b3b6c71c"
    And E is checked out in a temporary worktree
    When "GOWORK=off go -C tools/harness-trace test ./..." runs on E
    And "GOWORK=off go -C src/harness test -count=1 ./internal/session/store/allevents" runs on E
    Then both commands pass
    And E's limitPlanned holds none of the marks "web.web-search-deepseek.", "lsp.", "browser-use." and "computer-use."
    And E's persisted.notes holds main's two "subagent/started" lines and the stage's "search/request" line

  # proof: service:repo-files; deps: git, a full-history checkout of origin/main holding Stage 2.7's squash, Stage 2.7's PR head fetched with git fetch origin refs/pull/<n>/head, its committed lane records under docs/stories/harness-DSH-M1/evidence/runs/, its PR description read with gh pr view
  @p72-lane-proof
  Scenario: Lane records stand on the integrated head
    Given git is on PATH and this clone has full history
    And origin/main is fetched fresh with "git fetch origin main"
    And Stage 2.4's squash commit "b3b6c71c" of PR #714 has the tree of its PR head "73fedad9"
    And Stage 2.7's merged PR "Vendor Search Range Image and TypeScript Client Lane Proof" is fetched from origin
    And its final evidence commit E, named by its lane records, holds "b3b6c71c"
    When its "Stage 2.4 lane proof (P-72)" block is read with gh pr view
    And the commits after E and each lane's latest complete run of E are read
    Then the block names #714, "b3b6c71c", "73fedad9", S and E
    And "git merge-base --is-ancestor b3b6c71c E" and "git merge-base --is-ancestor S E" exit 0
    And every commit after E on that PR's first-parent chain is a clean Forge merge of main or a refusal or record commit of E
    And each lane's latest complete run of E names E's full hash on its commit line, with every gate exit 0 and a clean tree, or is accepted under P-33 or P-45 as the block names
