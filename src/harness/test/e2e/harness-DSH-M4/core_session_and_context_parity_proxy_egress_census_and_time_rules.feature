@story-harness:DSH-M4 @phase-core-session-and-context-parity @stage-proxy-egress-census-and-time-rules @setup-inline
Feature: Proxy egress census and time rules
  Every package of the dsh import graph that can open a connection is listed in
  the reviewed egress census; a proxy set only in the operating system's
  settings is used, below every other source; and a wall-time recurrence has one
  stated meaning across a daylight-saving gap.

  Scenario: Census equals the dial-capable dependency set
    Given HEAD of the harness module
    When the census test lists packages in "go list -deps ./cmd/dsh" that import "net", "net/http" or "crypto/tls"
    Then the list equals "testdata/egress/census.golden"
    And a package added without a census entry fails naming it

  Scenario: Proxy set only in OS settings is used
    Given a fake settings reader returning "http://proxy.test:3128" and an empty environment
    When the egress dialer resolves a route to "api.example.test"
    Then the proxy URL is chosen
    And the bypass list exempts "localhost"

  Scenario: Recurrence across a DST gap has one meaning
    Given rule "daily 02:30" in "America/New_York" and a fake clock at the spring-forward date
    When the next three occurrences are computed
    Then the gap day yields "03:30" local per the stated rule and the other days "02:30"
