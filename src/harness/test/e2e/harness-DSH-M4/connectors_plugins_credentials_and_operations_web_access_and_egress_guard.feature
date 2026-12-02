@story-harness:DSH-M4 @phase-connectors-plugins-credentials-and-operations @stage-web-access-and-egress-guard @setup-inline
Feature: Web Access and Egress Guard
  web_fetch and web_search run through the real tool pipeline over the real
  providers; the egress guard (internal/connect/web/guard) is the one rule for
  a forbidden destination, checked on the first address, on every redirect hop
  and in the dialler.

  # TC-19 [proof: service:loopback-http]
  Scenario: Hostile redirect refused
    Given an httptest server whose page redirects to "http://169.254.169.254/"
    When web_fetch follows it with the loopback page approved once
    Then the fetch fails "web/forbidden-address" at the redirect hop naming "169.254.169.254"
    And the first server saw exactly 1 request
    And no request reaches the second address

  # [proof: in-process]
  Scenario: Classifier table
    Given the addresses
      | address        | class      |
      | 10.0.0.1       | private    |
      | ::1            | loopback   |
      | fe80::1        | link-local |
      | 100.64.0.1     | private    |
      | 93.184.216.34  | public     |
    When they are classified under the default policy
    Then each address has its expected class
    And "10.0.0.1", "::1", "fe80::1" and "100.64.0.1" are forbidden with "web/forbidden-address"
    And "93.184.216.34" is allowed

  # [proof: golden + service:loopback-http]
  Scenario: Same result shape across backends
    Given two fake search backends on httptest with different wire formats, "alpha" preferred on "route/a" and "beta" on "route/b"
    When web_search runs the queries "go generics" and "rust traits" with region "de" on each route
    Then each backend answered only its own route's 2 queries
    And both results equal "testdata/web/search-result.golden" after normalization
