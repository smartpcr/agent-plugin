@story-harness:DSH-M4 @phase-core-session-and-context-parity @stage-provider-held-open-closure-and-storage-guarded-batch @setup-inline
Feature: Provider held-open closure and the guarded storage batch
  Stage 2.5 of DSH-M4 (impl.md DH-S-23 steps 23.13 and 23.14): the release dsh
  checks SDK routes against the model catalogue by exact id and admits inline
  images into the attachment store (H-2, H-3); dsh web serves that catalogue and
  refuses an unknown model id (H-5); and an attached image survives a kill in
  the middle of an upload, a restart, collection and the deletion of a forked
  parent (DH-E-STORAGE-2).

  # proof: service:dsh-process; deps: release dsh built from ./cmd/dsh, modernc SQLite on a testkit/temphome home
  Scenario: SDK refuses an inexact route and admits an inline image
    Given the release dsh serving the SDK over stdio on a temp home whose catalogue holds "vendor/model-a" and "vendor/model-b"
    When a client starts a session with route "vendor/model-"
    And a client starts a session with route "vendor/model-a" and prompts it with a 2 MB inline PNG named "big.png"
    Then the first start fails with "unknown-route"
    And the home's blob store holds one object, named "big.png"
    And the second session's stored attachment row references that one blob as "image/png"

  # proof: service:dsh-process, service:loopback-http; deps: release dsh web on a 127.0.0.1 port under testkit/termhost
  Scenario: Web host serves the catalogue
    Given the release dsh web on loopback whose catalogue holds "vendor/model-a" and "vendor/model-b" with default "vendor/model-a"
    And a loopback HTTP client signed in through the launch link
    When the client gets the model list
    And the client creates a session and puts model "vendor/model-" on it
    Then the model list equals the catalogue with default "vendor/model-a"
    And the put returns 400 naming "vendor/model-"
    And putting model "vendor/model-b" on the same session returns 200

  # The guarded record of 23.14 is job s23 of harness-scenarios.yml on the lab
  # venue (signed-in claude-code), which the operator triggers; this gate run
  # drives the same driver verbs on the keyless replay route so the scenario
  # executes and asserts on every host.
  # proof: service:dsh-process; deps: testhook dsh and dsh-scenario-driver (testhook,e2e), scratch home from testkit/temphome
  Scenario: Guarded DH-E-STORAGE-2 on a scratch home
    Given a scratch home holding one bystander session, listed before the run
    And the guarded runner serving a testhook dsh with the upload hold on that home
    And a session with an attached 20 megapixel JPEG and a forked child
    When the runner kills dsh while the session's second upload is held mid-write
    And the runner restarts dsh and asks the session about the image
    And the runner deletes the forked parent and runs collection
    Then the attachment is readable through the child
    And the child still opens and its request carries the attachment's bytes
    And the interrupted upload's object was collected
    And the after-listing differs from the before-listing only by the run's own rows
