@story-harness:DSH-M5 @phase-inspector-timeline-recall-and-chat-import @stage-inspector-and-host-profiles @setup-inline
Feature: Inspector and host profiles (harness:DSH-M5 Stage 9.1)
  x.inspect shows the owner the running plugin tree and the host's outbound
  requests, whose credentials are masked before they are stored, and x.inspect's
  profile route takes a runtime profile of a host only this machine reaches.

  # proof: in-process; deps: none
  Scenario: Credentials masked before storage
    Given a recorded request with "Authorization: Bearer abc" and "?api_key=xyz"
    When "Recorder.Get" returns it, before its answer and after
    Then neither "abc" nor "xyz" appears and both are "***"

  # proof: in-process; deps: none
  Scenario: Profile refused on a remote host
    Given a host reached through the remote seam, a listener published at "https://dsh.example/"
    When its owner requests a CPU profile of 1 second
    Then it fails "inspect/local-only"
    And on a local host a 1 second CPU profile returns a non-empty pprof

  # proof: in-process; deps: none -- httptest
  Scenario: Non-owner cannot inspect
    Given a local host with every inspector route mounted and one recorded request
    When a principal who is not the owner requests each inspector route:
      | principal    |
      | share-viewer |
      | guest        |
    Then every reply is 403 and shows neither the tree, the request nor a profile
    And the recorded request is still there and the owner is served every route

  # proof: service:loopback-http; deps: net/http/httptest server on 127.0.0.1 started inside the test
  Scenario: Outbound request to a loopback server is captured masked
    Given an httptest server on 127.0.0.1 that answers 200 and records the headers it received
    When a GET with "Authorization: Bearer abc" to "/v1?api_key=xyz" there is sent through the recorder's capturing transport
    Then "Recorder.Recent(10)" holds exactly one entry: the server's "/v1?api_key=***", method "GET", status 200
    And its "Authorization" value is "***" and its JSON holds neither "abc" nor "xyz"
    And the server received "Authorization: Bearer abc" unchanged
    And "TestRecorderCapturesLoopbackRequestMasked" of "./internal/x/inspect" passes

  # proof: service:dsh-process; deps: dshbin, temp home, net/http/httptest server started inside the test
  Scenario: The built host lists its own keyed model request masked
    Given a temporary home with "x.inspect" on
    And an "llm.openai-chat" route whose baseURL is an httptest server on 127.0.0.1 and whose key is a random value behind a secret reference
    And the built "dsh web" started on that home, its owner signed in
    When one turn runs on that route and the owner reads "/debug/http" and the request's detail page
    Then the server received one model request with the key unchanged
    And the page lists it with the server's address, status 200 and a time
    And the detail shows "***"
    And the key is in neither page
    And "TestInspectListsAKeyedLoopbackModelRequest" of "./internal/cli" passes

  # proof: service:go-toolchain; deps: the Go toolchains of src/harness/go.mod and tools/harness-gate/go.mod, on a clean checkout
  Scenario: The acceptance scenario asks the operator for nothing
    Given a clean checkout of this stage's PR head
    When these commands run in it:
      | command                                                                                                                                                             |
      | GOWORK=off go -C src/harness vet -tags=scenario ./internal/testkit/scenarios                                                                                        |
      | DSH_GATE_SELF=1 GOWORK=off go -C tools/harness-gate test -count=1 -v -run '^TestS17InputsValueShapes$' .                                                            |
      | git grep -n -E 'DSH_SCENARIO_XINSPECT_\|preflightTLSProxy' -- src/harness/internal/testkit/scenarios/xinspect_browser_scenario_test.go                              |
    Then the first two exit 0
    And the second prints "--- PASS: TestS17InputsValueShapes"
    And the grep of the committed scenario file prints nothing and exits 1

  # proof: golden; deps: the committed golden file, testkit/golden.Assert, Go toolchain from src/harness/go.mod
  Scenario: Masked capture matches its golden
    Given the committed "src/harness/internal/x/inspect/testdata/masked_capture.golden"
    When these commands run in the repository:
      | command                                                                                                      |
      | GOWORK=off go -C src/harness test -count=1 -run '^TestMaskedCaptureGolden$' ./internal/x/inspect             |
      | git grep -n -F 'cred-' -- src/harness/internal/x/inspect/testdata/masked_capture.golden                      |
      | git grep -h -c -F '***' -- src/harness/internal/x/inspect/testdata/masked_capture.golden                     |
    Then the test ran without "-update" and exits 0
    And the grep for a raw credential prints nothing
    And the count of masked values is at least 5
