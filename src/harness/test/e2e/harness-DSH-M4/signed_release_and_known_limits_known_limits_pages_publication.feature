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

  Observations: no release candidate exists yet (Stage 9.2), so the rows with no
  local surface run read "pending (release candidate, M4-C-21)" and DH-S-47 stays
  open. The closure scenario holds every other row to the full rule, allows no
  other problem, and requires DH-S-47 to report closable exactly when no row is
  pending; a completed copy of the table must pass, and wrong evidence must fail.

  Venues (e2e-scenarios.md): the gate rows run on every `go test -tags e2e`. The
  live Pages row is @venue:guarded (Phase 15, lab setup): it runs when the operator
  selects the guarded venue (DSH_E2E_VENUES) or names the site (DSH_PAGES_URL),
  and then a site that fails the website-host preflight fails it; it is never
  skipped once selected. The gate proves the same index on the artifact docs.yml
  deploys, served on loopback.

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

  @TC-38 @proof:golden @proof:service:tempfs @venue:gate
  Scenario: Every row was observed on its platform
    Given the committed exit table of "docs/stories/harness-DSH-M4/evidence/DH-S-47.md"
    When the closure check runs over every step of the committed record
    Then the exit table holds each of the 179 ids of the set listing exactly once, on the step and platform the set gives it
    And each row's page is one relative link that resolves to its group's page, which holds the row's anchor
    And each row that cites a run cites only runs of the record's observations, and one on each platform its row needs
    And each "macos" row reads "not run (macos-return-stage)" and cites no run
    And each row that cites no run reads "pending (release candidate, M4-C-21)" (on a macos+windows row, for its Windows half) or is a "macos" row
    And each row with a product surface names asserting tests that exist in the repository
    And the closure check names no problem but a missing run id on a row that reads "pending (release candidate, M4-C-21)"
    And DH-S-47 is closable exactly when no row reads "pending (release candidate, M4-C-21)"
    When in a scratch copy every pending row cites a run of its own platform, recorded in the copy's observations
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
