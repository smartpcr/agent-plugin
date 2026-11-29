@story-harness:DSH-M3 @phase-dh-s-20-ui-shell-and-design-system @stage-islands-and-import-map @setup-compose
Feature: Islands and import map
  An island's module joins the route table's import map and the page CSP in one
  swap, so a page's import map and its script-src hashes come from one source and
  cannot disagree (F-5, M3-C-3); unloading the group that registered an island
  takes its hash and its fallback away with it (F8). Proofs are in-process: a
  cordis tree, the real host/web route table on httptest recorders and the real
  ui/shell, compared with the committed host/web testdata/csp.golden.

  Scenario: Import map and CSP agree
    Given the page scripts and two registered islands "dsh-alpha" and "dsh-beta"
    When the table is swapped
    Then the import map lists both modules with sha384 integrity
    And the CSP script-src contains exactly those hashes plus the stream script's, htmx's and the import map's
    And the page headers equal the committed "internal/host/web/testdata/csp.golden"
    And the page drawn through the shell carries that import map and admits each script by its integrity

  Scenario: Island unload removes its hash
    Given an island "dsh-stay" registered by group "stays"
    And an island "dsh-gone" registered by feature group "feature"
    And the import map and the CSP hold "dsh-gone" and its fallback is drawn
    When the group "feature" unloads
    Then the next swap's import map no longer contains "dsh-gone" or its hash
    And the next swap's CSP no longer contains the hash of "dsh-gone"
    And the fallback of "dsh-gone" is not rendered
    And a page drawn after the unload names no "dsh-gone" and carries the table's CSP
    And "dsh-stay" keeps its place in the import map and the CSP
