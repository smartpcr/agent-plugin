"""Tests of the generated wire module (DH-T-PYSDK-8, DH-T-PYSDK-9 in part).

Run from src/sdk/python with: python -m unittest discover -s tests
"""

from __future__ import annotations

import importlib
import json
import sys
import unittest

from dsh_sdk import wire
from dsh_sdk.errors import ProtocolError


class FakeTransport:
    def __init__(self, reply):
        self.reply = reply
        self.calls = []

    def request(self, method, params, timeout=None):
        self.calls.append(("request", method, params, timeout))
        return self.reply

    def notify(self, method, params):
        self.calls.append(("notify", method, params))


INIT_RESULT = {
    "protocolVersion": 1,
    "serverInfo": {"name": "dsh", "version": "0.4.0"},
    "capabilities": {"images": True, "commands": ["/compact"], "clientTools": False},
    "limits": {"maxFrameBytes": 1048576, "maxInlineBytes": 65536},
}


class WireTest(unittest.TestCase):
    def test_round_trip_to_equal_json(self):
        got = wire.InitializeResult.from_wire(INIT_RESULT)
        self.assertEqual(got.server_info.version, "0.4.0")
        self.assertEqual(got.capabilities.client_tools, False)
        self.assertEqual(json.dumps(got.to_wire(), sort_keys=True), json.dumps(INIT_RESULT, sort_keys=True))

    def test_optional_fields_are_left_out(self):
        p = wire.SessionPromptParams(session_id="s1", content=[wire.ContentBlock(type="text", text="hi")])
        self.assertEqual(p.to_wire(), {"sessionId": "s1", "content": [{"type": "text", "text": "hi"}]})

    def test_required_null_survives_round_trip(self):
        event = {"seq": 1, "time": "t", "type": "message", "version": 1, "ignorable": False, "data": None}
        self.assertEqual(wire.Event.from_wire(event).to_wire(), event)
        call = {"interactionId": "i", "sessionId": "s", "rootSessionId": "s", "callId": "c", "name": "t", "arguments": None}
        got = wire.ToolCallParams.from_wire({k: v for k, v in call.items()})
        self.assertIn("arguments", got.to_wire())
        self.assertIsNone(got.to_wire()["arguments"])

    def test_unknown_field_is_ignored(self):
        got = wire.Implementation.from_wire({"name": "dsh", "version": "1", "later": {"x": 1}})
        self.assertEqual(got, wire.Implementation(name="dsh", version="1"))

    def test_bad_messages_raise_protocol_error_naming_the_path(self):
        for name, cls, value, path in [
            ("missing required", wire.Implementation, {"name": "dsh"}, "'version'"),
            ("wrong type", wire.Limits, {"maxFrameBytes": "1", "maxInlineBytes": 1}, "Limits.maxFrameBytes"),
            ("bool is not int", wire.Limits, {"maxFrameBytes": True, "maxInlineBytes": 1}, "Limits.maxFrameBytes"),
            ("outside enum", wire.ApprovalResult, {"outcome": "maybe"}, "ApprovalResult.outcome"),
            ("outside range", wire.SessionHistoryParams, {"sessionId": "s", "limit": 5001}, "SessionHistoryParams.limit"),
            ("nested", wire.InitializeResult, dict(INIT_RESULT, limits={"maxFrameBytes": 1}), "InitializeResult.limits"),
            ("list item", wire.HostCapabilities, {"images": True, "commands": [1], "clientTools": True}, "commands[0]"),
            ("null required", wire.Implementation, {"name": None, "version": "1"}, "Implementation.name"),
            ("not an object", wire.Limits, [], "Limits"),
        ]:
            with self.subTest(name), self.assertRaises(ProtocolError) as caught:
                cls.from_wire(value)
            self.assertIn(path, str(caught.exception))

    def test_messages_are_frozen(self):
        with self.assertRaises(Exception):
            wire.Implementation(name="a", version="b").name = "c"

    def test_stub_sends_wire_params_and_decodes_the_result(self):
        t = FakeTransport(INIT_RESULT)
        params = wire.InitializeParams(
            protocol_versions=[wire.PROTOCOL_VERSION],
            client_info=wire.Implementation(name="dsh_sdk", version="0"),
            capabilities=wire.ClientCapabilities(approvals=True, questions=False, stream=False),
        )
        got = wire.Methods(t).initialize(params, timeout=30)
        self.assertEqual(got.protocol_version, 1)
        self.assertEqual(t.calls[0][:2], ("request", "initialize"))
        self.assertEqual(t.calls[0][2]["clientInfo"], {"name": "dsh_sdk", "version": "0"})
        self.assertEqual(t.calls[0][3], 30)
        wire.Methods(t).cancel(wire.CancelParams(id=7))
        self.assertEqual(t.calls[1], ("notify", "$/cancel", {"id": 7}))

    def test_host_methods_name_their_capability(self):
        self.assertEqual(wire.HOST_METHODS["approval/request"].capability, "approvals")
        self.assertIs(wire.HOST_METHODS["approval/request"].result, wire.ApprovalResult)
        self.assertEqual(wire.HOST_METHODS["session.run.completed"].kind, "notification")

    def test_error_codes(self):
        self.assertEqual(wire.ERROR_CODES["jsonrpc/parse-error"], -32700)


class StandardLibraryOnlyTest(unittest.TestCase):
    """Importing every module of the package needs nothing outside the standard
    library (DH-LIB-PYSDK-R1)."""

    def test_imports_with_a_hook_that_rejects_third_party_modules(self):
        allowed = set(sys.stdlib_module_names) | {"dsh_sdk"}

        class Reject:
            def find_spec(self, name, path=None, target=None):
                if name.split(".")[0] not in allowed:
                    raise ImportError(f"{name} is not in the standard library")
                return None

        saved = {k: v for k, v in sys.modules.items() if k == "dsh_sdk" or k.startswith("dsh_sdk.")}
        for k in saved:
            del sys.modules[k]
        hook = Reject()
        sys.meta_path.insert(0, hook)
        try:
            importlib.import_module("dsh_sdk")
            importlib.import_module("dsh_sdk.wire")
        finally:
            sys.meta_path.remove(hook)
            sys.modules.update(saved)


if __name__ == "__main__":
    unittest.main()
