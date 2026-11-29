@story-harness:DSH-M3 @phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product @stage-embedded-asset-audit @setup-compose
Feature: Embedded asset audit (Stage 4.11, C84 ui/product, TC-14a)
  The assembled web product audits its own embedded ui/assets tree against
  its manifest and the pages it draws: every file has one matching manifest
  row with a licence, every file is referenced by a page or the manifest, no
  body holds https:// or an http:// other than an SVG, XLink or XHTML xmlns
  declaration, and the whole tree stays inside its 2 MiB budget.
  Proof: in-process, over the real embed.FS and pages drawn by the real routes.

  Scenario: Manifest complete and under budget
    Given the embedded ui/assets tree and its manifest
    And the pages the product draws over it in every language
    When the audit runs
    Then the audit passes
    And every embedded file has exactly one manifest row with a matching hash and a licence
    And every embedded file is loaded by a drawn page or is a vendored file's licence
    And no embedded file body contains "https://", nor "http://" outside an xmlns declaration of one of these namespaces:
      | namespace                    |
      | http://www.w3.org/2000/svg   |
      | http://www.w3.org/1999/xlink |
      | http://www.w3.org/1999/xhtml |
    And every embedded .svg still decodes with its root in the namespace "http://www.w3.org/2000/svg"
    And the summed uncompressed size of every embedded regular file, licences included, plus the manifest is at most 2097152 bytes
    When a test-only fstest.MapFS copy whose files and manifest total 2097152 bytes is audited
    Then the audit passes
    When a test-only fstest.MapFS copy whose files and manifest total 2097153 bytes is audited
    Then the audit fails with the over-budget error alone
    When a copy of the tree whose "icons/glyphs.svg" root also declares ` xmlns:xlink="http://www.w3.org/1999/xlink" xmlns:h="http://www.w3.org/1999/xhtml"` is audited
    Then the audit passes
    When a copy of the tree whose "icons/glyphs.svg" root also declares ` xmlns:x="http://example.com/ns"` is audited
    Then the audit fails naming "icons/glyphs.svg names an external URL" alone
    When a copy of the tree whose "icons/glyphs.svg" root also declares ` data-src="http://www.w3.org/2000/svg"` is audited
    Then the audit fails naming "icons/glyphs.svg names an external URL" alone
    When a copy of the tree whose "icons/glyphs.svg" root also declares ` xmlns:s="https://www.w3.org/2000/svg"` is audited
    Then the audit fails naming "icons/glyphs.svg names an external URL" alone
    When a copy of the tree whose "icons/glyphs.svg" root also declares ` data-xmlns="http://www.w3.org/2000/svg"` is audited
    Then the audit fails naming "icons/glyphs.svg names an external URL" alone
    When a copy of the tree whose "icons/glyphs.svg" root also holds `<!-- xmlns="http://www.w3.org/2000/svg" -->` is audited
    Then the audit fails naming "icons/glyphs.svg names an external URL" alone
    When a copy of the tree whose "icons/glyphs.svg" root also holds `<text>xmlns:h="http://www.w3.org/1999/xhtml"</text>` is audited
    Then the audit fails naming "icons/glyphs.svg names an external URL" alone

  Scenario: Stray asset fails
    Given a fixture embed.FS holding "page.js" and an unreferenced "extra.js", each with a manifest row
    And a page that loads only "page.js"
    When the audit runs
    Then the audit fails naming "extra.js"
    And the failure does not name "page.js"
    When a page that also loads "extra.js" is drawn and the audit runs again
    Then the audit passes
