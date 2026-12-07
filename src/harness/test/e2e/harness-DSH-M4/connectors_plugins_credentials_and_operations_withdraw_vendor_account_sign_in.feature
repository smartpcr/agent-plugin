@story-harness:DSH-M4 @phase-connectors-plugins-credentials-and-operations @stage-withdraw-vendor-account-sign-in @setup-inline
Feature: Withdraw vendor-account sign-in
  Stage 6.12 of DSH-M4 (DH-ADR-41): the vendor-account sign-in built before the
  decision is withdrawn. No profile lists a human.authorization component, the
  web host serves no sign-in callback, and no route mounts with the "account"
  credential kind. The keychain-wrapped secret store, the API-key route and the
  optional credential field of the stored request/header event (version 3)
  stay, so a log written before the removal still loads and replays.

  Nothing is skipped: dsh is the real testhook build on a temp home, the vendor
  is an httptest server, and the older log is a committed export.

  # proof: service:dsh-process; deps: real `dsh` on a temp home
  # The plan's live hosts are headless (the default one-shot profile) and web.
  # Each boots through boot.Run, the launch path of `dsh <profile>`, with the
  # binary's catalogue, and a probe mounted in the running tree lists what that
  # tree serves: its components (the host.inventory projection), its host.web
  # route table, the credential kind each llm.runtime route sends and the
  # secret references the configuration named. The API-key route on the fake
  # vendor is the control that the listing is live, not empty. The ungated sdk
  # profile (launchable as `dsh sdk`) and the gated sdk-minimal and acp
  # profiles are not booted live here; they are checked by their composed
  # configuration only, through the `dsh config show` step below.
  @DH-ADR-41
  Scenario: No vendor sign-in surface
    Given a real testhook dsh on a temp home with no provider keys
    And a recording httptest fake vendor
    And the built-in catalogue resolves no "human.authorization" component
    When the "headless" profile boots in-process on the temp home with route "deepseek-official" on the fake vendor
    Then the booted "headless" tree lists no "human.authorization" component
    And the booted "headless" tree serves no sign-in callback route
    And the booted "headless" tree lists no "account" credential kind
    And the booted "headless" tree serves route "deepseek-official" with the "api-key" credential kind
    When the "web" profile boots in-process on the temp home with route "deepseek-official" on the fake vendor
    Then the booted "web" tree lists no "human.authorization" component
    And the booted "web" tree serves no sign-in callback route
    And the booted "web" tree lists no "account" credential kind
    And the booted "web" tree serves route "deepseek-official" with the "api-key" credential kind
    And the booted "web" tree serves the web route "GET /"
    When every shipped profile's composed configuration is listed with "dsh config show <profile> --json --defaults"
    Then no profile lists a "human.authorization" component
    And no profile configures the "account" credential kind
    When the web profile is started on the temp home and its launch link is exchanged
    Then the web host answers "GET /oauth/callback" with 404 while it answers "GET /" with 200

  # proof: service:loopback-http; deps: recording `httptest` fake vendor
  @DH-ADR-41
  Scenario: Account credential refused at mount
    Given a real testhook dsh on a temp home with no provider keys
    And a recording httptest fake vendor
    When a headless dsh run mounts route "deepseek-official" on the fake vendor with credential "account"
    Then the route's entry fails to mount with an error naming the "account" credential kind and "account/kind-withdrawn"
    And the fake vendor records no request
    When a headless dsh run mounts route "deepseek-official" on the fake vendor with credential "api-key"
    Then the route's entry mounts and the fake vendor records a model request carrying the route's key

  # proof: golden; deps: committed golden log fixture written before the removal, `httptest` fake vendor
  @DH-ADR-41 @DH-D-LLM-5
  Scenario: Older logs still load and the key route is unchanged
    Given a real testhook dsh on a temp home with no provider keys
    And the committed session log "internal/llm/testdata/session/deepseek-account-log.export.jsonl" written before the removal
    Then the log holds a version 3 "request/header" event naming the "account" credential kind
    When the log is imported with "dsh session import"
    Then "dsh store rebuild" replays it without error and "dsh store rebuild --verify" finds no difference
    And "dsh session export" writes the log back byte for byte
    Given an httptest fake vendor with listing, image input and rate-limit responses
    And the vendor's API key is held in a keychain-wrapped store
    When the vendor provider reads the model listing
    Then the listing request is a keyed "GET /models"
    And the listing frame equals the recorded frame "internal/llm/provider/deepseek/testdata/llm/deepseek-listing.golden"
    When the vendor provider sends an image to a text-only model and then to an image model the vendor rate-limits once
    Then the text-only model is refused "llm/unsupported-content" before any request
    And the image request and back-off equal the recorded frames "internal/llm/testdata/llm/deepseek-image-backoff.golden"
