@story-harness:DSH-M4 @phase-connectors-plugins-credentials-and-operations @stage-keychain-vendor-account-and-vendor-provider @setup-inline
Feature: Keychain vendor account and vendor provider
  Stage 6.5 of DSH-M4: the managed secret store keeps its data key in the
  operating system's keychain (DH-D-HUMAN-8, DH-ADR-HUMAN-9), the DeepSeek route
  reads the vendor's model listing and sends images at parity with the recorded
  frames (DH-D-LLM-5), web.vendor.api backs off a rate limit once
  (DH-D-CONNECT-8), and a provider key never reaches a shell child (INV-6).

  Nothing is skipped: the keychain is the in-process fake (or, for the real dsh,
  the testhook build's directory-backed fake), the vendor is an httptest server.

  # proof: service:tempfs; deps: t.TempDir() home with the fake keychain seam
  @DH-T-HUMAN-13
  Scenario: Stored secret unreadable without the keychain key
    Given a fake keychain and a temp dsh home
    And the secret "secret://deepseek/api-key" is written through the keychain wrapper on that home
    Then the fake keychain holds exactly the store's data key and the home holds no key file
    And a restarted store over the same home and keychain reads the secret back with protection "keychain"
    When every file under the temp home is read raw
    Then no raw byte sequence contains the plaintext
    When the keychain item of the store is deleted
    Then reading the secret fails "key-missing"
    And the store reports the secret absent with reason "key-missing"
    And resolution falls through to the environment source
    And writing the secret again is refused as "key-lost"

  # proof: service:loopback-http; deps: httptest fake vendor
  @DH-D-LLM-5 @DH-D-CONNECT-8
  Scenario: Vendor driver at parity against a fake vendor
    Given an httptest fake vendor with listing, image input and rate-limit responses
    And the vendor's API key is held in a keychain-wrapped store
    When the vendor provider reads the model listing
    Then the listing request is a keyed "GET /models"
    And the listing frame equals the recorded frame "internal/llm/provider/deepseek/testdata/llm/deepseek-listing.golden"
    And the listing frame carries no key
    When the vendor provider sends an image to a text-only model and then to an image model the vendor rate-limits once
    Then the text-only model is refused "llm/unsupported-content" before any request
    And the image request and back-off equal the recorded frames "internal/llm/testdata/llm/deepseek-image-backoff.golden"
    When the vendor search service runs a search the vendor rate-limits once
    Then the search waits the vendor's Retry-After of 2 seconds and retries exactly once
    And the search returns the vendor's results with the key as a bearer credential

  # proof: service:dsh-process; deps: real dsh on a temp home with the fake keychain
  @INV-6
  Scenario: Plain secret never in a child environment
    Given a real testhook dsh on a temp home whose keychain is the directory-backed fake
    And the provider key is stored with "dsh secret set" in the keychain-wrapped store
    Then the store file under the home holds no plaintext key and no key file sits beside it
    And the fake keychain holds exactly the store's data key
    When a headless dsh run resolves the key for a loopback vendor that asks for one shell call dumping the child's environment
    Then the run exits 0
    And the vendor received the key on both requests
    And the child's environment dump is an environment listing
    And the child's environment dump contains no key value
    And the run's output does not show the key
