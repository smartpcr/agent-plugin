"""Tools defined in Python against tests/fake_dsh.py (DH-T-PYSDK-14)."""

import json
import sys
import tempfile
import threading
import unittest
from pathlib import Path

from dsh_sdk import Harness, HarnessError, Tool, TransportClosedError, tool, wire

FAKE = [sys.executable, str(Path(__file__).with_name("fake_dsh.py"))]
SCHEMA = {"type": "object", "properties": {"id": {"type": "string"}}, "required": ["id"]}


def approve(req, cancelled):
    return wire.ApprovalResult(outcome="allowed-once")


def harness(tools, mode="ok", **kw):
    kw.setdefault("on_approval", approve)
    return Harness(tempfile.gettempdir(), argv=FAKE, env={"FAKE_MODE": mode}, shutdown_grace=kw.pop("grace", 5.0),
                   tools=tools, **kw)


def reply(res):
    return wire.ToolCallResult.from_wire(json.loads(res.final_response))


class ToolsTest(unittest.TestCase):
    def test_declared_tools_appear_in_the_handshake(self):
        @tool(input_schema=SCHEMA)
        def lookup(args, cancelled):
            """Looks a record up by id."""
            return args["id"]

        with harness([lookup]) as h:
            self.assertTrue(h.server_info.capabilities.client_tools)
            caps = h._transport.request("test/caps", {}, timeout=5)
        self.assertEqual(caps["tools"], [{"name": "lookup", "description": "Looks a record up by id.", "inputSchema": SCHEMA}])

    def test_call_reaches_the_function_with_decoded_arguments_on_a_worker_thread(self):
        seen = {}

        def lookup(args, cancelled):
            seen["args"], seen["thread"] = args, threading.current_thread().name
            return "record " + args["id"]

        with harness([Tool("lookup", "Looks a record up.", SCHEMA, lookup)]) as h:
            got = reply(h.run('tool:lookup:{"id":"42"}', timeout=10))
        self.assertEqual(seen["args"], {"id": "42"})
        self.assertTrue(seen["thread"].startswith("dsh-handler"), seen["thread"])
        self.assertEqual(got, wire.ToolCallResult(content=[wire.ContentBlock(type="text", text="record 42")]))

    def test_return_values_and_exceptions_become_the_documented_reply(self):
        def structured(args, cancelled):
            return {"id": args["id"], "found": True}

        def blocks(args, cancelled):
            return [wire.ContentBlock(type="text", text="a"), wire.ContentBlock(type="text", text="b")]

        def failing(args, cancelled):
            raise ValueError("no record " + args["id"])

        tools = [Tool(f.__name__, "A tool.", SCHEMA, f) for f in (structured, blocks, failing)]
        with harness(tools) as h:
            s = h.session()
            self.assertEqual(json.loads(reply(s.run('tool:structured:{"id":"7"}', timeout=10)).content[0].text),
                             {"id": "7", "found": True})
            self.assertEqual([b.text for b in reply(s.run('tool:blocks:{"id":"7"}', timeout=10)).content], ["a", "b"])
            err = reply(s.run('tool:failing:{"id":"7"}', timeout=10))
            unknown = reply(s.run('tool:missing:{}', timeout=10))
        self.assertTrue(err.is_error)
        self.assertEqual(err.content[0].text, "ValueError: no record 7")
        self.assertTrue(unknown.is_error)
        self.assertIn("'missing'", unknown.content[0].text)

    def test_withdrawal_and_close_set_the_cancellation_event(self):
        entered, seen = threading.Event(), {}

        def wait(args, cancelled):
            entered.set()
            seen["set"] = cancelled.wait(5)
            return "late"

        with harness([Tool("wait", "Waits.", {"type": "object"}, wait)]) as h:
            self.assertEqual(h.run("toolcancel:wait", timeout=10).final_response, "no-reply")
        self.assertTrue(seen.pop("set"))

        entered.clear()
        h = harness([Tool("wait", "Waits.", {"type": "object"}, wait)], grace=1.0)
        s = h.session()
        errs = []
        runner = threading.Thread(target=lambda: errs.append(self._fails(lambda: s.run("tool:wait", timeout=20))))
        runner.start()
        self.assertTrue(entered.wait(5))
        h.close()
        runner.join(10)
        self.assertTrue(seen.get("set"))
        self.assertEqual(errs, [True])

    @staticmethod
    def _fails(fn):
        try:
            fn()
        except TransportClosedError:
            return True
        return False

    def test_bad_tools_are_rejected_before_start(self):
        t = Tool("lookup", "Looks a record up.", SCHEMA, lambda a, c: "")
        for bad in ([t, t], [Tool("look up", "x", SCHEMA, t.function)], [Tool("lookup\n", "x", SCHEMA, t.function)],
                    [Tool("lookup", " ", SCHEMA, t.function)],
                    [Tool("lookup", "x", "{}", t.function)], [Tool("lookup", "x", SCHEMA, None)], ["lookup"]):
            with self.assertRaises(HarnessError):
                harness(bad)
        with self.assertRaises(HarnessError) as cm:
            harness([t], on_approval=None)
        self.assertIn("on_approval", str(cm.exception))
        harness([], on_approval=None)

    def test_a_host_that_accepts_no_client_tools_fails_start(self):
        h = harness([Tool("lookup", "Looks a record up.", SCHEMA, lambda a, c: "")], mode="notools")
        with self.assertRaises(HarnessError) as cm:
            h.start()
        self.assertIn("clientTools", str(cm.exception))
        self.assertIsNone(h._transport)


if __name__ == "__main__":
    unittest.main()
