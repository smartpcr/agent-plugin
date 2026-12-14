@story-harness:DSH-M5 @phase-external-children-client-tools-connectors-and-authored-plugins @stage-client-declared-tools-in-go-and-python @setup-inline
Feature: Client declared tools in Go and Python
  Stage 5.3 (DH-D-SDK-7, DH-D-PYSDK-5): a client declares tools at initialize, every
  call of one passes the host's one tool pipeline (policy, guards, approval) before
  the host sends tool/call, a lost client settles an in-flight call
  tools/outcome-unknown and the session goes on from that result after
  session/resume (P-26). The Python SDK registers tools, answers tool/call on a
  worker thread, and its generated wire module stays equal to what the schema
  renders.

  The Go scenarios run the real sdkserver over in-memory pipes, a memstore session
  store and the scripted fake model. The Python scenario runs DH-T-PYSDK-14 with
  the lane's CPython against tests/fake_dsh.py.

  Scenario: Client tool goes through the pipeline
    Given an SDK host with client tools on and the model scripted to call "lookup" with id "42"
    And an SDK client that declares the tool "lookup(id)"
    And the host's client-tools policy asks approval for every call of a client-declared tool
    When the client prompts a new session and the model calls "lookup"
    Then the first host request the client receives is "approval/request" for "lookup" call "call_1"
    And no "tool/call" request reached the client before the approval was answered
    When the client allows the call once
    Then the client receives "tool/call" for "lookup" call "call_1" with arguments {"id":"42"}
    When the client answers the call with the text "record 42: Ada"
    Then the model's next request carries the result "record 42: Ada" for call "call_1"

  Scenario: A rejected approval never reaches the client
    Given an SDK host with client tools on and the model scripted to call "lookup" with id "13"
    And an SDK client that declares the tool "lookup(id)"
    When the client prompts a new session and the model calls "lookup"
    Then the first host request the client receives is "approval/request" for "lookup" call "call_1"
    When the client rejects the call
    Then the model's next request carries an error result for call "call_1" naming "approval/rejected"
    And the client never received a "tool/call" request

  Scenario: Disconnect ends the turn; resume goes on from outcome-unknown (P-26)
    Given an SDK host with client tools on and the model scripted to call "lookup" with id "7"
    And an SDK client that declares the tool "lookup(id)"
    And the client prompts a new session and the model calls "lookup"
    And the client allows the call once
    And the client receives "tool/call" for "lookup" call "call_1" with arguments {"id":"7"}
    When the client transport closes without answering the call
    Then Serve returns cleanly
    And the session log records the tool/result of "call_1" with "tools/outcome-unknown"
    And the session log records exactly "step/end, turn/end" after that tool/result
    And the turn ended aborted with cause "disposed"
    And the model was asked 1 time
    When a new connection calls "session/resume" on the session and sends the prompt "go on"
    Then the model was asked 2 times
    And the first model request carries no "lookup" call
    And the second model request carries call "call_1" of "lookup" with arguments {"id":"7"} and an error result naming "tools/outcome-unknown"

  Scenario: Python dispatcher contract
    Given CPython with pip for the Python SDK and the fake peer "tests/fake_dsh.py"
    When "DH-T-PYSDK-14" runs as the unittest module "tests.test_tools"
    Then the unittest run passes
    And the unittest "test_declared_tools_appear_in_the_handshake" passed
    And the unittest "test_call_reaches_the_function_with_decoded_arguments_on_a_worker_thread" passed
    And the unittest "test_return_values_and_exceptions_become_the_documented_reply" passed
    And the unittest "test_withdrawal_and_close_set_the_cancellation_event" passed
    And the unittest "test_bad_tools_are_rejected_before_start" passed
    And no unittest of the run was skipped

  Scenario: Generated Python module unchanged
    Given the committed protocol schema "src/sdk/protocol/schema.json"
    When the Python generator runs into a temp dir
    Then the generated "src/sdk/python/dsh_sdk/wire.py" equals the committed copy
    And the generated "src/harness/internal/wire/protoschema/testdata/pysdk/wire.py.golden" equals the committed copy
    And the generated module declares "class ToolDeclaration(_Message):"
    And the generated module declares "class ToolCallParams(_Message):"
    And the generated module maps the host request "tool/call" to "ToolCallParams" and "ToolCallResult" under the capability "tools"
