@story-harness:DSH-M4 @phase-core-session-and-context-parity @stage-keyed-providers-catalogue-and-default-model @setup-inline
Feature: Keyed providers, the model catalogue and the saved default model
  Stage 2.1 of DSH-M4: catalogue routes resolve by exact id only, every keyed
  wire streams a tool call through its real driver against a loopback fake,
  hostile images are refused before decode while valid ones are stored once,
  and the user's saved default model outlives a restart.

  # proof: in-process; deps: none
  Scenario: Route validated by exact id
    Given a catalogue holding "vendor/model-a" and "vendor/model-a-mini"
    When the catalogue looks up "vendor/model-a", "vendor/model-" and "VENDOR/model-a"
    Then only "vendor/model-a" resolves, to model "model-a"
    And "vendor/model-" returns the typed unknown-route error
    And "VENDOR/model-a" returns the typed unknown-route error

  # proof: service:loopback-http; deps: httptest servers started and closed by the test
  Scenario: Every keyed wire streams a tool call
    Given one httptest fake provider per keyed wire, each scripted with a recorded turn that ends in a tool call
    When each wire's driver runs the turn with a key from the secret store
    Then every wire's stream finishes once with reason tool calls and settles one successful attempt
    And every wire's normalized stream frames equal "testdata/llm/<wire>-toolcall.golden"
    And every fake saw the key only in its wire's auth header
    And no settled attempt holds the key
    And every fake provider is closed when the scenario ends

  # proof: golden; deps: committed testdata/attachments/*.golden blob; t.TempDir() home
  Scenario: Hostile image refused, valid image stored once
    Given a fresh attachment store in a temp home
    And a decompression-bomb PNG and a 4000x3000 JPEG from testkit/corpus
    When both images are admitted into the store
    # image-too-large is the plan's name for the image-size refusal; the design's
    # stable code for it is attachment/too-large (docs/harness/areas/storage.md §6.2).
    Then the PNG is refused with image-too-large before any full decode
    And the image-too-large refusal names the PNG's header size "100000x100000", not the byte limit
    And the JPEG is stored once, downscaled from 4000x3000
    And the stored JPEG's facts equal the impl golden "testdata/attachments/photo-4000x3000.golden"
    And the stored JPEG's bytes equal the committed golden blob "testdata/attachments/photo-4000x3000.jpg.golden"

  # proof: service:sqlite-embedded; deps: modernc SQLite in-process on a testkit/temphome home
  Scenario: Saved default model survives restart
    Given a temp home whose SQLite database is opened in-process
    And a catalogue holding "vendor/model-a" and "vendor/model-b" with default "vendor/model-b"
    When the user saves "vendor/model-a" as the default model
    And the store is closed and reopened
    And a fresh agent is created on the reopened store
    Then the agent resolves "vendor/model-a" from the default
    When the user clears the saved default model
    And the store is closed and reopened
    And a fresh agent is created on the reopened store
    Then the agent resolves "vendor/model-b" from the default
