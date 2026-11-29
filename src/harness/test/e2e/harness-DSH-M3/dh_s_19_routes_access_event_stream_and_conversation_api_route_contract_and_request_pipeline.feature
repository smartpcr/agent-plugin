@story-harness:DSH-M3 @phase-dh-s-19-routes-access-event-stream-and-conversation-api @stage-route-contract-and-request-pipeline @setup-compose
Feature: Route Contract and Request Pipeline
  Every route of the host.web table declares its access rule and its kind, and
  registration refuses one that does not (DH-T-API-1). Every request runs one
  pipeline: forgery check, then the access decision, then the handler; refusals
  are Problems carrying a request id, and host/web alone writes the six security
  headers (DH-T-API-2). The M2 groups /assets/ and /auth/ are routes of the same
  table (DH-T-API-3).

  # proof: in-process; deps: none -- routes built in memory, httptest.NewRecorder
  Scenario: A route with no rule cannot register
    Given a table holding the route "test.ok"
    And a route "test.noaccess" with a zero Access
    And a route "test.badmethod" of Kind Action on GET
    When Routes.Handle is called with each
    Then each is rejected with an error naming the route
    And the table is unchanged

  # proof: in-process; deps: none -- recorder only
  Scenario: Forgery refused before access and handler
    Given an Action route whose handler counts calls
    When a POST with no _token and then one with a token for another peer are driven through the pipeline
    Then both answer 403 "web/forgery" as a Problem
    And the handler count stays 0
    And a POST with the peer's own token reaches the handler once

  # proof: service:loopback-http; deps: ephemeral listener on loopback
  Scenario: Cross-origin form and oversize body on a socket
    Given the host on 127.0.0.1:0 with an Action route
    When a form POST carries Origin "http://evil.example" and then a 2 MiB body with a valid token
    Then the first answers 403 "web/forgery" and the second 413
    And each Problem carries a request id equal to its X-Request-Id header
    And the handler never ran

  # proof: golden; deps: committed host/web/testdata/csp.golden
  Scenario: Header set and CSP pinned
    Given the route table after a swap with the M2 groups, the page scripts and two island modules
    When a page response is recorded
    Then its headers equal "internal/host/web/testdata/csp.golden"
    And the CSP has no "unsafe-inline" and no nonce

  # proof: service:loopback-http; deps: ephemeral listeners, embedded SQLite home.
  # <hash> is the favicon's SHA-256 prefix; the migrated assets route also serves
  # the bundler form favicon.<hash>.svg (immutable) on the same socket.
  Scenario: M2 groups answer after migration
    Given the migrated /assets/ and /auth/ routes on a loopback listener
    When GET /assets/<hash>-favicon.svg, the embedded /assets/favicon.svg and the sign-in callback are requested
    Then they answer as in M2
    And an in-flight handler is cancelled when its group unloads

  # proof: service:go-toolchain; deps: ephemeral package loader over the module and a temp tree
  Scenario: Only host/web writes security headers
    Given the repository tree
    When archtest rule 3 runs
    Then no package other than internal/host/web sets Content-Security-Policy or the five other header names
    And a seeded fixture that sets CSP from internal/ui fails
