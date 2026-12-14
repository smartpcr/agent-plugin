"""Client tests against tests/fake_dsh.py (DH-T-PYSDK-1..6, 12 subsets)."""

import json
import os
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path

from dsh_sdk import (Harness, HarnessError, ProtocolError, RpcError, RuntimeNotFoundError, SlowConsumerError,
                     TransportClosedError, VersionMismatchError, wire)
from dsh_sdk import runtime as rt
from dsh_sdk import transport as tp
from dsh_sdk.client import RunResult, Session, _Run, _SessionBuf, check_build

FAKE = [sys.executable, str(Path(__file__).with_name("fake_dsh.py"))]
# Bounds a hang only. A wait that uses it ends on an event (a handler was entered,
# a run returned, a handler left) and no passing run comes near it, so it can be
# far above what a loaded machine needs. It is not a budget for the stand-in's
# start: that is a whole interpreter start-up, and the client's own handshake
# timeout bounds it.
HANG = 60.0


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


class RobustnessTest(unittest.TestCase):
    def test_malformed_frames_are_reported_and_reader_survives(self):
        with harness() as h:
            self.assertEqual(h._transport.request("test/badframes", {}, timeout=5), {"ok": True})
            self.assertGreaterEqual(len([e for e in h._transport.protocol_errors if "bad frame" in e]), 5)
            with self.assertRaisesRegex(ProtocolError, "malformed error object"):
                h._transport.request("test/badcode", {}, timeout=5)
            self.assertEqual(h.run("after").final_response, "echo:after")

    def test_local_timeout_does_not_cancel_host_work(self):
        with harness() as h:
            s = h.session()
            with self.assertRaises(TimeoutError):
                h._transport.request("session/wait", {"sessionId": s.id}, timeout=0.2)
            time.sleep(1.6)
            self.assertEqual(h._transport.request("test/cancels", {}, timeout=5), {"count": 0})

    def test_peer_that_stops_reading_cannot_hang_request_run_or_close(self):
        h = harness("deaf", grace=1.0)
        h.start()
        big = "x" * (8 << 20)
        t0 = time.monotonic()
        with self.assertRaises(TimeoutError):
            h._transport.request("session/history", {"sessionId": "s1", "pad": big}, timeout=1.0)
        with self.assertRaises(TimeoutError):
            Session(h, "s1", ".").run("stuck", timeout=1.0)
        h.close()
        self.assertLess(time.monotonic() - t0, 15.0)

    def test_host_requests_over_the_bound_are_refused(self):
        def approve(req, cancelled):
            cancelled.wait(2.0)
            return wire.ApprovalResult(outcome="allowed-once")

        with harness(on_approval=approve) as h:
            replies = json.loads(h.run("flood", timeout=20).final_response)
        self.assertEqual(replies.count("allowed-once"), tp.MAX_HANDLERS)
        self.assertEqual(replies.count("jsonrpc/busy"), 12 - tp.MAX_HANDLERS)

    def test_cancelled_request_gets_no_late_answer(self):
        def approve(req, cancelled):
            self.assertTrue(cancelled.wait(5.0))
            return wire.ApprovalResult(outcome="allowed-once")

        with harness(on_approval=approve) as h:
            self.assertEqual(h.run("askcancel", timeout=10).final_response, "no-reply")

    def test_run_events_are_isolated_per_run(self):
        with harness() as h:
            a, b = h.session(session_id="a"), h.session(session_id="b")
            results = {}
            threads = [threading.Thread(target=lambda s=s, n=n: results.__setitem__((s.id, n), s.run(f"events:{n}", timeout=10)))
                       for s, n in ((a, 5), (b, 3), (a, 2))]
            for t in threads:
                t.start()
            for t in threads:
                t.join()
            self.assertEqual(len(results), 3)
            for (sid, n), r in results.items():
                self.assertEqual(len(r.events), n)
                self.assertEqual([e.seq for e in r.events], list(range(r.first_seq, r.last_seq + 1)))

    def test_run_over_its_event_bound_fails_alone(self):
        with harness(run_event_limit=4) as h:
            a, b = h.session(session_id="a"), h.session(session_id="b")
            with self.assertRaises(SlowConsumerError):
                a.run("events:10", timeout=10)
            self.assertEqual(len(b.run("events:3", timeout=10).events), 3)
            self.assertEqual(a.run("events:10", timeout=10, collect_events=False).events, ())

    def test_slow_subscriber_fails_only_its_subscription(self):
        release = threading.Event()
        saved, tp.NOTIFY_QUEUE = tp.NOTIFY_QUEUE, 2
        try:
            with harness(on_event=lambda note: release.wait(10)) as h:
                self.assertEqual(len(h.run("events:10", timeout=10).events), 10)
                self.assertIsInstance(h._transport.subscriber_error, SlowConsumerError)
                release.set()
        finally:
            tp.NOTIFY_QUEUE = saved
            release.set()

    def test_completion_followed_by_exit_returns_the_result(self):
        for _ in range(5):
            h = harness()
            try:
                self.assertEqual(h.run("exit", timeout=10).final_response, "echo:exit")
            finally:
                h.close()


class BuildVersionTest(unittest.TestCase):
    def bundled(self, version):
        return rt.Runtime(path="dsh", bundled=True, version=version)

    def test_versions_compare_exactly(self):
        check_build("v1.2.3", self.bundled("1.2.3"))
        check_build("1.2.30", rt.Runtime(path="dsh", bundled=False))
        for got, want in (("1.2.30", "1.2.3"), ("1.2.3", "1.2.30"), ("1.2.3-rc.1", "1.2.3"), ("", "1.2.3")):
            with self.assertRaises(VersionMismatchError):
                check_build(got, self.bundled(want))

    def test_reported_version_reads_the_token(self):
        self.assertEqual(rt.reported_version("dsh v1.2.30 (abc; go1.27; linux/amd64)\n"), "1.2.30")
        self.assertNotEqual(rt.reported_version("dsh 1.2.30 (abc)"), rt.normalize_version("1.2.3"))
        self.assertEqual(rt.reported_version("something 1.2.3"), "")

    def bundled_harness(self, build, empty_info=True):
        class Bundled(Harness):
            def _launch(self, env):
                return rt.Runtime(path=FAKE[1], bundled=True, version="1.2.3"), list(FAKE)

        env = {"FAKE_BUILD": build} | ({"FAKE_EMPTY_INFO": "1"} if empty_info else {})
        return Bundled(tempfile.gettempdir(), env=env, shutdown_grace=5.0)

    def test_start_checks_a_bundled_host_that_reports_no_build(self):
        with self.bundled_harness("v1.2.3") as h:
            self.assertEqual(h.server_info.server_info.version, "")
            self.assertEqual(h.run("x", timeout=10).final_response, "echo:x")
        for build, empty in (("v1.2.30", True), ("v1.2.30", False), ("garbage", True)):
            h = self.bundled_harness(build, empty)
            with self.assertRaises(VersionMismatchError):
                h.start()
            self.assertIsNone(h._transport)

    def test_caller_chosen_binary_is_not_checked(self):
        with harness(env={"FAKE_EMPTY_INFO": "1", "FAKE_BUILD": "v9.9.9"}) as h:
            self.assertEqual(h.server_info.server_info.version, "")


class SameSessionRunTest(unittest.TestCase):
    def run_together(self, s, texts, **kw):
        results = {}

        def go(text):
            try:
                results[text] = s.run(text, timeout=15, **kw)
            except Exception as e:  # noqa: BLE001
                results[text] = e

        threads = [threading.Thread(target=go, args=(t,)) for t in texts]
        for t in threads:
            t.start()
            time.sleep(0.05)
        for t in threads:
            t.join()
        return results

    def test_long_run_overflow_spares_queued_short_run(self):
        with harness(run_event_limit=4) as h:
            s = h.session()
            for order in (("events:10", "events:2"), ("events:2", "events:10")):
                got = self.run_together(s, order)
                self.assertIsInstance(got["events:10"], SlowConsumerError)
                short = got["events:2"]
                self.assertIsInstance(short, RunResult)
                self.assertEqual(len(short.events), 2, short)
                self.assertEqual([e.seq for e in short.events], [short.first_seq, short.last_seq])

    def test_history_returns_what_an_overflowed_run_missed(self):
        with harness(run_event_limit=4) as h:
            s = h.session()
            s.run("events:3", timeout=10)
            with self.assertRaises(SlowConsumerError) as cm:
                s.run("events:10", timeout=10)
            self.assertEqual(cm.exception.after_seq, 3)
            missed = s.history(after_seq=cm.exception.after_seq)
            self.assertEqual([e.seq for e in missed.events], list(range(4, 14)))

    def test_command_runs_complete_with_their_command_ref(self):
        with harness() as h:
            s = h.session()
            got = self.run_together(s, ("/compact", "hello"))
        cmd, prompt = got["/compact"], got["hello"]
        self.assertEqual((cmd.kind, cmd.message_id, cmd.final_response), ("command", "", "command:/compact"))
        self.assertTrue(cmd.command_id)
        self.assertEqual((prompt.kind, prompt.command_id, prompt.final_response), ("prompt", None, "echo:hello"))
        self.assertTrue(prompt.message_id)


class RunBufferOrderTest(unittest.TestCase):
    """Completion orders of the real host (sdkserver/runs.go), fed straight to
    the reader's bookkeeping: no child process."""

    def setUp(self):
        self.h = harness(run_event_limit=6)
        self.buf = self.h._bufs.setdefault("s", _SessionBuf())

    def wait_for(self, kind, rid):
        run = _Run(True)
        self.buf.waiters += 1
        self.h._runs[("s", kind, rid)] = run
        return run.future

    def event(self, seq):
        self.h._frame("session.event", {"sessionId": "s", "rootSessionId": "s", "event": {
            "seq": seq, "time": "t", "type": "message", "version": 1, "ignorable": False, "data": None}})

    def done(self, mid, first, last, reason="stop"):
        self.h._frame("session.run.completed", {"sessionId": "s", "rootSessionId": "s", "run": {"kind": "prompt", "messageId": mid},
                                                "finishReason": reason, "finalResponse": "", "firstSeq": first, "lastSeq": last})

    def seqs(self, fut):
        note, events, lost = fut.result(0)
        return [e.seq for e in events], lost

    def test_discarded_queued_run_inside_the_active_turn(self):
        active, queued = self.wait_for("prompt", "m1"), self.wait_for("prompt", "m2")
        for seq in range(1, 5):
            self.event(seq)
        self.done("m2", 4, 4, "discarded")
        self.event(5)
        self.done("m1", 1, 5)
        self.assertEqual(self.seqs(queued), ([4], False))
        self.assertEqual(self.seqs(active), ([1, 2, 3, 4, 5], False))

    def test_messages_claimed_by_one_turn_share_its_events(self):
        a, b, nxt = self.wait_for("prompt", "m1"), self.wait_for("prompt", "m2"), self.wait_for("prompt", "m3")
        for seq in range(1, 4):
            self.event(seq)
        self.done("m1", 1, 3)
        self.done("m2", 1, 3)
        for seq in range(4, 6):
            self.event(seq)
        self.done("m3", 4, 5)
        self.assertEqual(self.seqs(a), ([1, 2, 3], False))
        self.assertEqual(self.seqs(b), ([1, 2, 3], False))
        self.assertEqual(self.seqs(nxt), ([4, 5], False))
        self.assertEqual([e.seq for e in self.buf.events], [4, 5])  # the first turn's events were dropped

    def test_overflow_fails_only_runs_whose_range_meets_it(self):
        long, discarded, short = self.wait_for("prompt", "m1"), self.wait_for("prompt", "m2"), self.wait_for("prompt", "m3")
        self.event(1)
        self.done("m2", 1, 1, "discarded")
        for seq in range(2, 11):
            self.event(seq)
        self.done("m1", 1, 10)
        for seq in range(11, 13):
            self.event(seq)
        self.done("m3", 11, 12)
        self.assertEqual(self.seqs(discarded), ([1], False))
        self.assertTrue(self.seqs(long)[1])
        self.assertEqual(self.seqs(short), ([11, 12], False))


class HandlerTest(unittest.TestCase):
    def test_capabilities_follow_registered_handlers(self):
        approve = lambda req, cancelled: wire.ApprovalResult(outcome="allowed-once")  # noqa: E731
        answer = lambda req, cancelled: wire.QuestionResult(dismissed=True)  # noqa: E731
        for kw, want in (({}, (False, False)), ({"on_approval": approve}, (True, False)),
                         ({"on_question": answer}, (False, True)), ({"on_approval": approve, "on_question": answer}, (True, True))):
            with harness(**kw) as h:
                caps = h._transport.request("test/caps", {}, timeout=5)
            self.assertEqual((caps["approvals"], caps["questions"]), want)

    def test_handler_can_call_the_client(self):
        seen = {}
        holder = {}

        def approve(req, cancelled):
            seen["last_seq"] = Session(holder["h"], req.session_id, ".").history().last_seq
            return wire.ApprovalResult(outcome="allowed-once")

        with harness(on_approval=approve) as h:
            holder["h"] = h
            s = h.session()
            s.run("events:2", timeout=10)
            self.assertEqual(json.loads(s.run("ask", timeout=10).final_response), {"outcome": "allowed-once"})
        self.assertEqual(seen["last_seq"], 3)  # two events, then the asking run's own

    def test_question_handler_runs_off_reader_thread_and_calls_the_client(self):
        seen, holder = {}, {}

        def answer(req, cancelled):
            seen["thread"] = threading.current_thread().name
            seen["options"] = [o.id for o in req.questions[0].options]
            seen["last_seq"] = Session(holder["h"], req.session_id, ".").history().last_seq
            return wire.QuestionResult(answers=[wire.Answer(id=req.questions[0].id, selected=["b"])])

        with harness(on_question=answer) as h:
            holder["h"] = h
            s = h.session()
            s.run("events:2", timeout=10)
            reply = json.loads(s.run("question", timeout=10).final_response)
        self.assertEqual(reply, {"answers": [{"id": "q1", "selected": ["b"]}]})
        self.assertEqual(seen["options"], ["a", "b"])
        self.assertEqual(seen["last_seq"], 3)
        self.assertTrue(seen["thread"].startswith("dsh-handler"))

    def test_question_without_handler_is_method_not_found(self):
        with harness() as h:
            reply = json.loads(h.run("question", timeout=10).final_response)
        self.assertEqual(reply["data"]["code"], "jsonrpc/method-not-found")

    def check_cancelled_on(self, stop):
        # entered: the handler is waiting. progress: that, or the run returned without
        # it, so a run that failed is reported at once with its error instead of as a
        # bare timeout. left: the handler returned and recorded what its event did.
        entered, progress, left, result = threading.Event(), threading.Event(), threading.Event(), {}

        def approve(req, cancelled):
            entered.set()
            progress.set()
            result["cancelled"] = cancelled.wait(HANG)
            left.set()
            return wire.ApprovalResult(outcome="allowed-once")

        def run():
            result["run"] = self.capture(s, "ask")
            progress.set()

        h = harness(on_approval=approve, grace=1.0)
        self.addCleanup(h.close)
        # The stand-in starts here, on the test's thread, before anything is timed. It
        # used to start inside the run thread under a 10 s wait for the handler; on a
        # loaded machine the interpreter start alone outlasted that wait and the test
        # failed although nothing was wrong. A slow or failed start now raises the
        # client's own error, which names the handshake and the child's stderr.
        s = h.session()
        runner = threading.Thread(target=run)
        runner.start()
        # Cleanups run last-registered first: close ends the run, then the thread is
        # joined, so a failed assertion leaves no child process and no thread behind.
        self.addCleanup(runner.join, HANG)
        self.addCleanup(h.close)
        self.assertTrue(progress.wait(HANG), "the approval handler was not called and the run did not return")
        self.assertTrue(entered.is_set(), f"the run returned before the approval handler was called: {result.get('run')!r}")
        stop(h)
        runner.join(HANG)
        self.assertFalse(runner.is_alive(), "the run did not return after the peer was stopped")
        self.assertTrue(left.wait(HANG), "the approval handler did not return after the peer was stopped")
        self.assertTrue(result["cancelled"])
        self.assertIsInstance(result["run"], TransportClosedError)

    @staticmethod
    def capture(s, text):
        try:
            return s.run(text, timeout=HANG)
        except Exception as e:  # noqa: BLE001
            return e

    def test_close_cancels_a_waiting_handler(self):
        self.check_cancelled_on(lambda h: h.close())

    def test_peer_loss_cancels_a_waiting_handler(self):
        self.check_cancelled_on(lambda h: h._transport.proc.kill())


if __name__ == "__main__":
    unittest.main()
