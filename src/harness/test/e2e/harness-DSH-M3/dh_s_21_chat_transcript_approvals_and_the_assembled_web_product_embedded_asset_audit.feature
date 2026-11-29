@story-harness:DSH-M3 @phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product @stage-embedded-asset-audit @setup-compose
Feature: Embedded asset audit (Stage 4.11, C84 ui/product, TC-14a)
  The assembled web product audits its own embedded ui/assets tree against
  its manifest and the pages it draws: every file has one matching manifest
  row with a licence, every file is referenced by a page or the manifest, no
  body names another origin, and the whole tree stays inside its 2 MiB budget.
  Proof: in-process, over the real embed.FS and pages drawn by the real routes.

  Scenario: Manifest complete and under budget
    Given the embedded ui/assets tree and its manifest
    And the pages the product draws over it in every language
    When the audit runs
    Then the audit passes
    And every embedded file has exactly one manifest row with a matching hash and a licence
    And every embedded file is loaded by a drawn page or is a vendored file's licence
    And no embedded file body contains "https://"
    And every "http://" in an embedded file body is listed in the committed allow-list "testdata/embedded_asset_audit/external_urls.golden"
    And every allow-listed "http://" is the SVG namespace declaration of a .svg file and no drawn page loads it
    And the summed uncompressed size of every embedded regular file, licences included, plus the serialized manifest is at most 2097152 bytes
    When a test-only fstest.MapFS copy of the tree padded to 2097153 bytes is audited
    Then the audit fails with the over-budget error alone
    And a copy padded so that its files plus the serialized manifest total 2097153 bytes fails the manifest-inclusive budget check
    And a copy padded so that its files plus the serialized manifest total 2097152 bytes passes it

  Scenario: Stray asset fails
    Given a fixture embed.FS holding "page.js" and an unreferenced "extra.js", each with a manifest row
    And a page that loads only "page.js"
    When the audit runs
    Then the audit fails naming "extra.js"
    And the failure does not name "page.js"
    When a page that also loads "extra.js" is drawn and the audit runs again
    Then the audit passes
