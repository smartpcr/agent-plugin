"""Client tests against tests/fake_dsh.py (DH-T-PYSDK-1..6, 12 subsets)."""

import json
import os
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path

from dsh_sdk import Harness, HarnessError, RpcError, RuntimeNotFoundError, TransportClosedError, VersionMismatchError, wire
from dsh_sdk import runtime as rt

FAKE = [sys.executable, str(Path(__file__).with_name("fake_dsh.py"))]


def harness(mode="ok", **kw):
    env = kw.pop("env", {})
    env["FAKE_MODE"] = mode
    return Harness(tempfile.gettempdir(), argv=FAKE, env=env, shutdown_grace=kw.pop("grace", 5.0), **kw)


class LifecycleTest(unittest.TestCase):
    def test_nothing_starts_before_first_use_and_close_is_idempotent(self):
        h = harness()
        self.assertIsNone(h._transport)
        s = h.session()
        proc = h._transport.proc
        self.assertEqual(s.id, "s1")
        self.assertEqual(h.close(), 0)
        self.assertIsNotNone(proc.poll())
        self.assertIsNone(h.close())

    def test_home_is_required_before_any_process(self):
        for home in ("", None):
            with self.assertRaises(HarnessError):
                Harness(home, argv=FAKE)

    def test_key_reaches_environment_not_arguments(self):
        with harness(env={"DSH_TEST_KEY": "sk-secret"}) as h:
            res = h.run("env")
        key, _, args = res.final_response.partition("|")
        self.assertEqual(key, "sk-secret")
        self.assertNotIn("sk-secret", args)
        self.assertIn("--profile sdk", args)
        self.assertIn("--home", args)

    def test_handshake_timeout_stops_child_with_stderr_tail(self):
        h = harness("silent", handshake_timeout=3.0)
        with self.assertRaises(TimeoutError) as cm:
            h.start()
        self.assertIn("--profile sdk", str(cm.exception))
        self.assertIn("stuck before the handshake", str(cm.exception))
        self.assertIsNone(h._transport)

    def test_request_timeout_leaves_client_usable(self):
        with harness() as h:
            s = h.session()
            with self.assertRaises(TimeoutError):
                h._transport.request("session/wait", {"sessionId": s.id}, timeout=0.2)
            self.assertEqual(s.run("again").final_response, "echo:again")

    def test_close_ladder_reaches_terminate_for_stubborn_peer(self):
        h = harness("stubborn", grace=0.5)
        h.start()
        proc = h._transport.proc
        h.close()
        self.assertIsNotNone(proc.poll())

    def test_peer_exit_fails_pending_waiters(self):
        h = harness()
        s = h.session()
        h._transport.proc.kill()
        with self.assertRaises(TransportClosedError):
            s.run("late", timeout=10)
        h.close()


class RoutingTest(unittest.TestCase):
    def test_concurrent_runs_get_their_own_results(self):
        with harness() as h:
            s = h.session()
            results = {}

            def go(text):
                results[text] = s.run(text, timeout=10)

            threads = [threading.Thread(target=go, args=(t,)) for t in ("slow:0.6", "slow:0.1", "fast")]
            for t in threads:
                t.start()
            for t in threads:
                t.join()
        for text, res in results.items():
            self.assertEqual(res.final_response, "echo:" + text)
            self.assertEqual(res.finish_reason, "stop")
        self.assertEqual(len({r.message_id for r in results.values()}), 3)

    def test_bad_line_and_id_method_collision_do_not_break_reader(self):
        with harness("noise") as h:
            self.assertEqual(h.server_info.protocol_version, 1)
            self.assertTrue(any("bad frame" in e for e in h._transport.protocol_errors))
            self.assertEqual(h.run("x").final_response, "echo:x")

    def test_unknown_host_method_answered_method_not_found(self):
        with harness() as h:
            reply = json.loads(h.run("bogus").final_response)
        self.assertEqual(reply["code"], -32601)
        self.assertEqual(reply["data"]["code"], "jsonrpc/method-not-found")

    def test_approval_handler_runs_off_reader_thread(self):
        seen = {}

        def approve(req, cancelled):
            seen["thread"] = threading.current_thread().name
            seen["tool"] = req.tool_name
            return wire.ApprovalResult(outcome="allowed-once")

        with harness(on_approval=approve) as h:
            reply = json.loads(h.run("ask").final_response)
        self.assertEqual(reply, {"outcome": "allowed-once"})
        self.assertEqual(seen["tool"], "shell")
        self.assertTrue(seen["thread"].startswith("dsh-handler"))

    def test_raising_handler_produces_error_reply(self):
        def boom(req, cancelled):
            raise ValueError("no")

        with harness(on_approval=boom) as h:
            reply = json.loads(h.run("ask").final_response)
        self.assertEqual(reply["code"], -32603)

    def test_error_response_raises_rpc_error_with_reason(self):
        with harness() as h:
            with self.assertRaises(RpcError) as cm:
                h._transport.request("session/nope", {})
        self.assertEqual(cm.exception.reason, "jsonrpc/method-not-found")


class VersionTest(unittest.TestCase):
    def test_other_protocol_version_stops_child(self):
        h = harness("badversion")
        with self.assertRaises(VersionMismatchError):
            h.start()
        self.assertIsNone(h._transport)


class ResolverTest(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp())
        self.bin = self.dir / "_bin"
        self.bin.mkdir()

    def bundle(self, data=b"#!/bin/sh\n", size=None):
        exe = self.bin / "dsh"
        exe.write_bytes(data)
        exe.chmod(0o755)
        (self.bin / "manifest.json").write_text(json.dumps(
            {"binary": "dsh", "version": "1.0.0", "target": "test", "size": size if size is not None else len(data),
             "sha256": "0" * 64}))
        return exe

    def test_order_argument_variable_bundle(self):
        exe = self.bundle()
        self.assertEqual(rt.resolve(str(exe), {"DSH_BIN": "nope"}, self.bin).path, str(exe))
        self.assertEqual(rt.resolve(None, {"DSH_BIN": str(exe)}, self.bin).bundled, False)
        got = rt.resolve(None, {}, self.bin)
        self.assertTrue(got.bundled)
        self.assertEqual(got.version, "1.0.0")

    def test_missing_wrong_size_and_unbundled_fail(self):
        with self.assertRaisesRegex(RuntimeNotFoundError, "dsh_bin"):
            rt.resolve(None, {}, self.bin)
        self.bundle(size=999)
        with self.assertRaisesRegex(RuntimeNotFoundError, "reinstall"):
            rt.resolve(None, {}, self.bin)
        with self.assertRaisesRegex(RuntimeNotFoundError, "does not exist"):
            rt.resolve(str(self.dir / "absent"), {}, self.bin)

    def test_not_executable_fails_on_posix(self):
        self.bundle().chmod(0o644)
        if os.name == "nt":
            self.assertTrue(rt.resolve(None, {}, self.bin).bundled)
            return
        with self.assertRaisesRegex(RuntimeNotFoundError, "not executable"):
            rt.resolve(None, {}, self.bin)

    def test_verify_runtime_rejects_corrupted_binary(self):
        self.bundle()
        with self.assertRaisesRegex(RuntimeNotFoundError, "sha256"):
            rt.verify_runtime(self.bin)


if __name__ == "__main__":
    unittest.main()
