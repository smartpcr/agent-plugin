@story-harness:DSH-M3 @phase-dh-s-21-chat-transcript-approvals-and-the-assembled-web-product @stage-plain-message-composer @setup-compose
Feature: Plain message composer
  The composer (internal/ui/composer) is a plain multipart form that posts
  session.prompt and works without script, over a draft kept per session and
  principal in the kv namespace "draft" of storage.db. The draft mints the
  request id its send carries, so a repeated send is one message, and every
  save names the revision it read, so a stale save is refused with 409.

  # proof: service:sqlite-embedded; deps: ephemeral store via testkit/temphome
  @TC-13s
  Scenario: Stale draft refused
    Given a draft at Rev 3 in storage.db served by the composer draft route
    When tab A saves "from tab A" with Rev 3
    And tab B then saves "from tab B" with Rev 3
    Then tab A's save stores Rev 4
    And tab B receives 409 carrying "from tab A"
    And after storage.db is reopened the stored row holds "from tab A" at Rev 4

  # proof: service:loopback-http; deps: ephemeral listener plus service:sqlite-embedded store and replay model from testkit/model
  @TC-05s @TC-13s
  Scenario: One message for a repeated send
    Given a host on loopback over a store in a temp dir with the composer mounted
    And a conversation created in a temp workspace
    And the composer draws a draft whose request id is called "r1"
    When "POST /sessions/{sid}/prompt" with request id "r1" is sent twice
    Then both answer with the same receipt for "r1", the second marked duplicate
    And the session log holds 1 user message once the turn settles
    And the next drawn draft carries a request id other than "r1"

  # proof: in-process; deps: none -- in-memory draft store
  @TC-13a
  Scenario: Request id minted per draft
    Given an in-memory draft store
    When two fresh drafts each mint their request id
    Then the two request ids differ
    And each draft reloaded keeps its request id

  # proof: golden; deps: committed goldens under internal/ui/composer/testdata
  @TC-08g
  Scenario Outline: Composer works without script
    Given the composer partial for a <state> session
    When it is rendered in "<lang>"
    Then it equals the committed golden "internal/ui/composer/testdata/<state>-<lang>.golden"
    And it is a plain multipart form to "/sessions/s1/prompt" carrying "_token" and no script
    And while running it shows the waiting message and a cancel form

    Examples:
      | state   | lang |
      | idle    | en   |
      | idle    | zh   |
      | running | en   |
      | running | zh   |
