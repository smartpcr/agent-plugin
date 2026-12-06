"""Newline-delimited JSON-RPC 2.0 over a child's stdio (DH-D-PYSDK-1, python-sdk.md sec. 6.3).

One reader thread parses stdout and never runs user code or waits on a consumer:
responses complete the pending call with the same id, host requests go to a
bounded pool of handler threads (a request over the bound is refused), and
notifications go first to the client's own bookkeeping (on_frame, on the reader
thread) and then to the subscriber on a single dispatch thread through a bounded
queue. One writer thread owns stdin, so a child that stops reading cannot block a
caller past its timeout. A frame carrying both id and method is a request and
never completes a pending call.
"""

from __future__ import annotations

import collections
import itertools
import json
import queue
import subprocess
import threading
from concurrent.futures import Future, ThreadPoolExecutor
from concurrent.futures import wait as _wait_futures
from concurrent.futures import TimeoutError as _FutureTimeout
from typing import Any, Callable, Mapping, Optional, Sequence

from .errors import ProtocolError, RpcError, SlowConsumerError, TransportClosedError

METHOD_NOT_FOUND = -32601
INTERNAL_ERROR = -32603
BUSY = -32000
STDERR_TAIL_LINES = 64
NOTIFY_QUEUE = 4096
OUT_QUEUE = 1024
MAX_HANDLERS = 8
# How long close() waits for handler threads to return after their cancellation
# events are set; a handler that ignores its event is left running past this.
HANDLER_GRACE = 5.0
PROTOCOL_ERRORS_KEPT = 256

HostHandler = Callable[[Any, threading.Event], Any]


def _is_id(v: Any) -> bool:
    return isinstance(v, (int, str)) and not isinstance(v, bool)


def _event_pos(method: str, params: Any) -> tuple[Optional[str], Optional[int]]:
    """The session id and event seq of a session.event notification, else Nones."""
    if method != "session.event" or not isinstance(params, dict):
        return None, None
    sid = params.get("sessionId")
    ev = params.get("event")
    seq = ev.get("seq") if isinstance(ev, dict) else None
    return (sid if isinstance(sid, str) else None,
            seq if isinstance(seq, int) and not isinstance(seq, bool) else None)


class StdioTransport:
    """Owns the child process and its pipes; implements wire.Transport."""

    def __init__(
        self,
        argv: Sequence[str],
        *,
        env: Optional[Mapping[str, str]] = None,
        cwd: Optional[str] = None,
        handlers: Optional[Mapping[str, HostHandler]] = None,
        on_frame: Optional[Callable[[str, Any], None]] = None,
        on_notification: Optional[Callable[[str, Any], None]] = None,
        on_close: Optional[Callable[[TransportClosedError], None]] = None,
        on_subscriber_error: Optional[Callable[[Exception], None]] = None,
    ) -> None:
        self._handlers = dict(handlers or {})
        self._on_frame = on_frame
        self._on_notification = on_notification
        self._on_close = on_close
        self._on_subscriber_error = on_subscriber_error
        # Last session.event seq accepted into the subscriber queue, per session:
        # everything up to it is still delivered, so history(after_seq) resumes there.
        self._queued_seq: dict[str, int] = {}
        self._ids = itertools.count(1)
        self._pending: dict[int, Future] = {}
        self._lock = threading.Lock()
        self._inflight: dict[Any, threading.Event] = {}
        self._running: set[Future] = set()  # submitted handler calls not yet finished
        self._handler_thread = threading.local()  # marks the pool's threads while they run a handler
        self._closed: Optional[TransportClosedError] = None
        self._stderr: collections.deque[str] = collections.deque(maxlen=STDERR_TAIL_LINES)
        self._notes: queue.Queue = queue.Queue()
        self._out: queue.Queue = queue.Queue()
        self._pool = ThreadPoolExecutor(max_workers=MAX_HANDLERS, thread_name_prefix="dsh-handler")
        self.protocol_errors: collections.deque[str] = collections.deque(maxlen=PROTOCOL_ERRORS_KEPT)
        self.subscriber_error: Optional[SlowConsumerError] = None
        self.proc = subprocess.Popen(
            list(argv),
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            env=dict(env) if env is not None else None,
            cwd=cwd,
        )
        self._threads = [
            threading.Thread(target=self._read, name="dsh-reader", daemon=True),
            threading.Thread(target=self._read_stderr, name="dsh-stderr", daemon=True),
            threading.Thread(target=self._dispatch, name="dsh-dispatch", daemon=True),
            threading.Thread(target=self._write, name="dsh-writer", daemon=True),
        ]
        for t in self._threads:
            t.start()

    # -- outgoing -------------------------------------------------------------

    def _send(self, frame: dict) -> None:
        """Queues a frame for the writer thread; never blocks on the pipe."""
        data = (json.dumps(frame, separators=(",", ":"), ensure_ascii=False) + "\n").encode("utf-8")
        with self._lock:
            if self._closed is not None:
                raise self._closed
            if self._out.qsize() >= OUT_QUEUE:
                raise TimeoutError(f"dsh is not reading its input: {OUT_QUEUE} frames are waiting to be written")
            self._out.put(data)

    def _write(self) -> None:
        stdin = self.proc.stdin
        assert stdin is not None
        try:
            while True:
                data = self._out.get()
                if data is None:
                    return
                stdin.write(data)
                stdin.flush()
        except (OSError, ValueError):
            self._fail(TransportClosedError("the dsh process closed its input", exit_code=self.proc.poll(),
                                            stderr_tail="\n".join(self.stderr_tail())))
        finally:
            try:
                stdin.close()
            except (OSError, ValueError):
                pass

    def request(self, method: str, params: Any, timeout: Optional[float] = None) -> Any:
        """Sends a request and waits for its result. The timeout bounds the whole
        call, writing included. On timeout it forgets the id and raises
        TimeoutError; the work continues in the host and the transport stays usable."""
        rid = next(self._ids)
        fut: Future = Future()
        with self._lock:
            if self._closed is not None:
                raise self._closed
            self._pending[rid] = fut
        try:
            self._send({"jsonrpc": "2.0", "id": rid, "method": method, "params": params})
            return fut.result(timeout)
        except _FutureTimeout:
            raise TimeoutError(f"{method} got no response within {timeout}s") from None
        finally:
            with self._lock:
                self._pending.pop(rid, None)

    def notify(self, method: str, params: Any) -> None:
        self._send({"jsonrpc": "2.0", "method": method, "params": params})

    # -- incoming -------------------------------------------------------------

    def _read(self) -> None:
        cause: Optional[Exception] = None
        try:
            assert self.proc.stdout is not None
            for raw in self.proc.stdout:
                try:
                    msg = json.loads(raw)
                    if not isinstance(msg, dict):
                        raise ProtocolError("frame is not an object")
                    self._route(msg)
                except (ValueError, ProtocolError) as e:
                    self.protocol_errors.append(f"bad frame from dsh: {e}")
                except Exception as e:  # never let one frame end the reader
                    self.protocol_errors.append(f"frame from dsh failed: {e!r}")
        except Exception as e:
            cause = e
        finally:
            self._fail(cause)

    def _route(self, msg: dict) -> None:
        if "method" in msg:
            method = msg["method"]
            if not isinstance(method, str):
                raise ProtocolError(f"method is {method!r}, not a string")
            if "id" in msg:
                if not _is_id(msg["id"]):
                    raise ProtocolError(f"request id {msg['id']!r} is not a number or string")
                self._host_request(msg["id"], method, msg.get("params"))
            elif method == "$/cancel":
                params = msg.get("params")
                rid = params.get("id") if isinstance(params, dict) else None
                if not _is_id(rid):
                    raise ProtocolError(f"$/cancel params {params!r} name no request id")
                ev = self._inflight.get(rid)
                if ev is not None:
                    ev.set()
            else:
                params = msg.get("params")
                if self._on_frame is not None:
                    self._on_frame(method, params)
                self._queue_note(method, params)
            return
        if "id" not in msg:
            raise ProtocolError("frame has neither id nor method")
        rid = msg["id"]
        with self._lock:
            fut = self._pending.pop(rid, None) if isinstance(rid, int) and not isinstance(rid, bool) else None
        if fut is None:
            raise ProtocolError(f"response for unknown id {rid!r}")
        if ("error" in msg) == ("result" in msg):
            fut.set_exception(ProtocolError(f"response {rid} must carry exactly one of result and error"))
        elif "error" in msg:
            try:
                fut.set_exception(RpcError.from_wire(msg["error"]))
            except ProtocolError as e:
                fut.set_exception(e)
                raise
        else:
            fut.set_result(msg["result"])

    def _queue_note(self, method: str, params: Any) -> None:
        """The subscription's bounded buffer: overflow fails the subscription only.
        The error is delivered to on_subscriber_error once, after the notifications
        queued before it; it carries after_seq for the session whose event was
        dropped and after_seqs for every session seen so far."""
        if self._on_notification is None or self.subscriber_error is not None:
            return
        sid, seq = _event_pos(method, params)
        if self._notes.qsize() >= NOTIFY_QUEUE:
            after = dict(self._queued_seq)
            sid_note = f" Session {sid} resumes after seq {after.get(sid)}." if sid is not None else ""
            err = SlowConsumerError(
                f"more than {NOTIFY_QUEUE} notifications are waiting for the subscriber; it gets no more.{sid_note} "
                "Read what was missed with Session.history(after_seq), using after_seqs[session_id] per session",
                after_seq=after.get(sid) if sid is not None else None)
            err.session_id = sid  # type: ignore[attr-defined]
            err.after_seqs = after  # type: ignore[attr-defined]
            self.subscriber_error = err
            self._notes.put(err)
            return
        if sid is not None and seq is not None:
            self._queued_seq[sid] = seq
        self._notes.put((method, params))

    def _read_stderr(self) -> None:
        assert self.proc.stderr is not None
        for raw in self.proc.stderr:
            self._stderr.append(raw.decode("utf-8", "replace").rstrip("\r\n"))

    def _dispatch(self) -> None:
        while True:
            item = self._notes.get()
            if item is None:
                return
            if isinstance(item, Exception):
                self._report_subscriber_error(item)
                continue
            if self._on_notification is not None:
                try:
                    self._on_notification(*item)
                except Exception as e:  # a subscriber bug must not stop delivery
                    self.protocol_errors.append(f"notification handler for {item[0]} raised {e!r}")
                    self._report_subscriber_error(e)

    def _report_subscriber_error(self, err: Exception) -> None:
        if self._on_subscriber_error is None:
            return
        try:
            self._on_subscriber_error(err)
        except Exception as e:
            self.protocol_errors.append(f"subscriber error handler raised {e!r}")

    def _host_request(self, rid: Any, method: str, params: Any) -> None:
        handler = self._handlers.get(method)
        if handler is None:
            self._reply_error(rid, METHOD_NOT_FOUND, f"method {method!r} not found", "jsonrpc/method-not-found")
            return
        ev = threading.Event()
        with self._lock:
            busy = len(self._inflight) >= MAX_HANDLERS
            if not busy:
                self._inflight[rid] = ev
        if busy:
            self._reply_error(rid, BUSY, f"{MAX_HANDLERS} host requests are already being handled", "jsonrpc/busy")
            return

        def run() -> None:
            self._handler_thread.active = True
            try:
                result = handler(params, ev)
            except Exception as e:
                if not ev.is_set():
                    self._reply_error(rid, INTERNAL_ERROR, f"{method} handler failed: {e}", "jsonrpc/internal")
            else:
                if not ev.is_set():  # a late or cancelled answer is not sent
                    self._reply({"jsonrpc": "2.0", "id": rid, "result": result})
            finally:
                self._handler_thread.active = False
                with self._lock:
                    self._inflight.pop(rid, None)

        try:
            fut = self._pool.submit(run)
        except RuntimeError:
            with self._lock:
                self._inflight.pop(rid, None)
            return
        with self._lock:
            self._running.add(fut)
        fut.add_done_callback(self._handler_done)

    def _handler_done(self, fut: Future) -> None:
        with self._lock:
            self._running.discard(fut)

    def _reply(self, frame: dict) -> None:
        try:
            self._send(frame)
        except (TransportClosedError, TimeoutError):
            pass

    def _reply_error(self, rid: Any, code: int, message: str, reason: str) -> None:
        self._reply({"jsonrpc": "2.0", "id": rid, "error": {"code": code, "message": message, "data": {"code": reason}}})

    # -- teardown -------------------------------------------------------------

    def stderr_tail(self) -> list[str]:
        return list(self._stderr)

    def _fail(self, cause: Optional[Exception]) -> None:
        """Ends the connection once: every pending call, waiter and handler event
        fails with the cause. Notifications already accepted are still delivered."""
        with self._lock:
            if self._closed is not None:
                return
            code = self.proc.poll()
            err = cause if isinstance(cause, TransportClosedError) else TransportClosedError(
                str(cause) if cause else "the dsh process closed its output", exit_code=code, stderr_tail="\n".join(self.stderr_tail())
            )
            self._closed = err
            pending, self._pending = self._pending, {}
            inflight = list(self._inflight.values())
            self._out.put(None)
            self._notes.put(None)
        for fut in pending.values():
            if not fut.done():
                fut.set_exception(err)
        for ev in inflight:
            ev.set()
        if self._on_close is not None:
            self._on_close(err)

    @property
    def closed(self) -> Optional[TransportClosedError]:
        return self._closed

    def close(self, grace: float = 25.0) -> Optional[int]:
        """The close ladder, each step bounded: shutdown request, close stdin and
        wait; terminate and wait; kill and wait. Then every handler's cancellation
        event is set and close waits up to HANDLER_GRACE for the handler threads
        (python-sdk.md sec. 6.5: a handler that ignores its event keeps running).
        Idempotent; returns the exit code."""
        if self.proc.poll() is None and self._closed is None:
            try:
                self.request("shutdown", {}, timeout=grace)
            except (RpcError, ProtocolError, TimeoutError, TransportClosedError):
                pass
        self._out.put(None)  # the writer closes stdin once what is queued is written
        for step in (None, self.proc.terminate, self.proc.kill):
            if step is not None:
                try:
                    step()
                except OSError:
                    pass
            try:
                self.proc.wait(grace if step is None else 5.0)
                break
            except subprocess.TimeoutExpired:
                continue
        for t in (self._threads[0], self._threads[1], self._threads[3]):
            t.join(5.0)
        for pipe in (self.proc.stdout, self.proc.stderr):
            if pipe is not None:
                pipe.close()
        self._fail(None)
        self._threads[2].join(5.0)
        self._pool.shutdown(wait=False, cancel_futures=True)
        if not getattr(self._handler_thread, "active", False):  # a handler closing the client cannot wait for itself
            with self._lock:
                running = list(self._running)
            _wait_futures(running, timeout=HANDLER_GRACE)
        return self.proc.returncode
