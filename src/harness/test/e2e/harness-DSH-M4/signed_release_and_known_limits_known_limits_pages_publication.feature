@story-harness:DSH-M4 @phase-signed-release-and-known-limits @stage-known-limits-pages-publication @setup-inline
Feature: Known limits pages publication (Stage 9.5, DH-S-47 47.16)
  `harness-trace limits` generates every known-limits page and the index from the
  DH-S-47 publication set, link-checks every id to an anchor on its group's page,
  and, given the evidence record, holds the set to the recorded publication total
  and runs the closure check over the exit table.

  Counts: the operator decided `s47-publication-total` on 2026-12-06 (recorded in
  evidence/DH-S-47.md and in the amended plan): after DH-ADR-41 resolved one row,
  the set holds 177 DH-S-47 rows plus 2 D-7 rows, 179 ids. Where the Stage 9.5
  brief says 180, these scenarios use 179.

  Acceptance is asserted on what is committed and deployed, never on a stand-in.
  Every scenario but "Pages live" is @venue:gate (Phase 14: nothing reaches
  GitHub Releases or Pages) and runs on every `go test -tags e2e`; "Pages live"
  is @venue:guarded (Phase 15), selected as in Stage 9.4 by DSH_E2E_VENUES, else
  by a set DSH_PAGES_URL:
  - "Every row was observed on its platform" holds the committed exit table to the
    full rule: every row cites a recorded run of each platform it needs, or reads
    "not run (macos-return-stage)" as a macos row (or for the macOS half of a
    macos+windows row), and the tool's closure check passes. Until the
    release-candidate observations of the Stage 9.5 exit-table step are recorded,
    it fails naming each row still pending (M4-C-21).
  - "Pages live" fetches the real site (DSH_PAGES_URL, else hugo.toml's baseURL)
    and requires the deployed commit (commit.txt, written by docs.yml) to carry
    this checkout's known-limits pages, to equal the commit the "Pages live
    (Stage 9.5)" row of evidence/DH-S-47.md records (DSH_E2E_PAGES_COMMIT
    overrides it, as in Stage 9.4) and to differ from the first deployment's in
    evidence/DH-S-46.md; the first deployment's operator guide must still answer
    200. When its venue is selected it is required and never skipped: until the
    Pages redeployment of Stage 9.5 is live it fails at the preflight HEAD.
  - "The closure check rejects wrong evidence" and the loopback artifact host
    prove the checker and the site build; they do not stand in for the two above.

  @TC-38 @proof:golden @venue:gate
  Scenario: Every publication row has a page
    Given the committed ledger, the generated pages under "docs/harness/limits" and the evidence record "docs/stories/harness-DSH-M4/evidence/DH-S-47.md"
    And the record states the publication total 179
    When the harness-trace link check runs over the committed tree, alone and with the evidence record
    Then the link check alone exits 0 and reports "179 of 179 ids resolve to a page anchor"
    And with the record it holds the total 179 and names no link problem
    And the set listing equals the committed golden "tools/harness-trace/testdata/limits/set.golden"
    And each of the 179 ids of the listing has exactly one anchor, on its group's page
    And the index lists the 16 groups, the D-7 group among them, with their counts and the total 179
    When the pages are regenerated from the set in a scratch copy whose pages hold only their hand-written text
    Then the regeneration exits 0 and each of the 16 group pages and the index equals its committed file
    When the "UP-DEBT-found.Q3.1" anchor is removed from "sandbox-ssh.md" in the scratch copy and the link check runs there with the evidence record
    Then the link check fails
    And it names "UP-DEBT-found.Q3.1 resolves to no anchor on docs/harness/limits/sandbox-ssh.md"
    And it names no other id as unresolved
    And it names "the record states a publication total of 179; the set has 179 ids and 178 resolve"
    And it does not report "179 of 179 ids resolve to a page anchor"

  @TC-38 @proof:golden @venue:gate
  Scenario: Every row was observed on its platform
    Given the committed exit table of "docs/stories/harness-DSH-M4/evidence/DH-S-47.md"
    When the closure check runs over every step of the committed record
    Then the exit table holds each of the 179 ids of the set listing exactly once, on the step and platform the set gives it
    And each row's page is one relative link that resolves to its group's page, which holds the row's anchor
    And each row with a product surface names asserting tests that exist in the repository
    And each "macos" row reads "not run (macos-return-stage)" and cites no run
    And every other row cites a run of the record's observations on each platform it needs, a "macos+windows" row reading "not run (macos-return-stage)" for its macOS half
    And the closure check passes over all 179 rows

  @TC-38 @proof:golden @proof:service:tempfs @venue:gate
  Scenario: The closure check rejects wrong evidence
    Given the committed exit table of "docs/stories/harness-DSH-M4/evidence/DH-S-47.md"
    When the closure check runs over every step of the committed record
    And in a scratch copy every row still awaiting its release-candidate run cites a synthetic run of its own platform, recorded in the copy's observations
    And the closure check runs over the copy
    Then the closure check passes over all 179 rows
    When in the copy the "windows" row "UP-DEBT-limit.packages.sandbox.sandbox-windows-acl.8" cites "`s47-wsl-4`"
    And in the copy the "linux+windows" row "UP-DEBT-limit.packages.ssh.sandbox-ssh.1" cites "`s47-win-4`"
    And in the copy the "macos" row "UP-DEBT-limit.packages.sandbox.sandbox-local.4" cites "`s47-win-4`"
    And in the copy the "any" row "UP-DEBT-limit.packages.core.tool-executor-native.1" cites "`s47-wsl-3`, `e2e-kpp-ghost`"
    And in the copy the surfaced row "UP-DEBT-found.Q3.1" names the tests "`TestSandboxReportListsExposuresAndTheStatement`, `TestAdminTreeBuildsNoAgentRenamed`"
    And in the copy the row "UP-DEBT-marker.packages/account/deepseek-account/src/protocol.ts:245" is deleted
    And the closure check runs over the copy
    Then the closure check fails with exactly 7 problems
    And a problem reads "UP-DEBT-limit.packages.sandbox.sandbox-windows-acl.8: a windows row with no windows run"
    And a problem reads "UP-DEBT-limit.packages.ssh.sandbox-ssh.1: a linux+windows row with no linux run"
    And a problem starts "UP-DEBT-limit.packages.sandbox.sandbox-local.4: a macos row reads"
    And a problem reads "UP-DEBT-limit.packages.core.tool-executor-native.1: run e2e-kpp-ghost is not in the observations"
    And a problem reads "UP-DEBT-found.Q3.1: test TestAdminTreeBuildsNoAgentRenamed is not in the repository"
    And a problem reads "UP-DEBT-found.Q3.1: the Test column does not name TestAdminTreeBuildsNoAgent, which asserts the surface"
    And a problem reads "UP-DEBT-marker.packages/account/deepseek-account/src/protocol.ts:245 is not in the exit table"

  @TC-38 @proof:service:loopback-http @venue:gate
  Scenario: Deployment artifact serves the known-limits index (local host, not the live deployment)
    Given the site docs.yml deploys, built from this checkout and served by an in-process host under the baseURL path
    And the preflight HEAD on its known-limits index answers 200
    When the known-limits index is fetched
    Then it returns 200
    And it lists every area group 47.1 to 47.15 and the "Vendor contract gaps (D-7)" group, each linked to its page
    And every group page returns 200 and carries one anchor for each id the set lists in its group
    And the home page links the known-limits index

  @TC-38 @proof:service:website-host @venue:guarded
  Scenario: Pages live
    Given the redeployed site at DSH_PAGES_URL, else the baseURL of "website/hugo.toml"
    And the preflight HEAD on its known-limits index answers 200
    When the known-limits index is fetched
    Then it returns 200
    And it lists every area group 47.1 to 47.15 and the "Vendor contract gaps (D-7)" group, each linked to its page
    And every group page returns 200 and carries one anchor for each id the set lists in its group
    And the home page links the known-limits index
    And the commit it records in commit.txt is the deployed build of this checkout's known-limits pages
    And the deployed commit differs from the first deployment's in evidence/DH-S-46.md and equals the one recorded in evidence/DH-S-47.md
    And the operator guide from the first deployment is still served
