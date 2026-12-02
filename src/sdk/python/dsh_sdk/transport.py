"""Newline-delimited JSON-RPC 2.0 over a child's stdio (DH-D-PYSDK-1, python-sdk.md sec. 6.3).

One reader thread parses stdout and never runs user code: responses complete
the pending call with the same id, host requests go to a bounded pool of
handler threads, notifications go to the subscriber callback on a single
dispatch thread. A frame carrying both id and method is a request and never
completes a pending call.
"""

from __future__ import annotations

import collections
import itertools
import json
import queue
import subprocess
import threading
from concurrent.futures import Future, ThreadPoolExecutor
from concurrent.futures import TimeoutError as _FutureTimeout
from typing import Any, Callable, Mapping, Optional, Sequence

from .errors import RpcError, SlowConsumerError, TransportClosedError

METHOD_NOT_FOUND = -32601
INTERNAL_ERROR = -32603
CANCELLED = -32800
STDERR_TAIL_LINES = 64
NOTIFY_QUEUE = 4096
MAX_HANDLERS = 8

HostHandler = Callable[[Any, threading.Event], Any]


class StdioTransport:
    """Owns the child process and its pipes; implements wire.Transport."""

    def __init__(
        self,
        argv: Sequence[str],
        *,
        env: Optional[Mapping[str, str]] = None,
        cwd: Optional[str] = None,
        handlers: Optional[Mapping[str, HostHandler]] = None,
        on_notification: Optional[Callable[[str, Any], None]] = None,
        on_close: Optional[Callable[[TransportClosedError], None]] = None,
    ) -> None:
        self._handlers = dict(handlers or {})
        self._on_notification = on_notification
        self._on_close = on_close
        self._ids = itertools.count(1)
        self._pending: dict[int, Future] = {}
        self._lock = threading.Lock()
        self._write_lock = threading.Lock()
        self._inflight: dict[Any, threading.Event] = {}
        self._closed: Optional[TransportClosedError] = None
        self._stderr: collections.deque[str] = collections.deque(maxlen=STDERR_TAIL_LINES)
        self._notes: queue.Queue = queue.Queue(maxsize=NOTIFY_QUEUE)
        self._pool = ThreadPoolExecutor(max_workers=MAX_HANDLERS, thread_name_prefix="dsh-handler")
        self.protocol_errors: list[str] = []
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
        ]
        for t in self._threads:
            t.start()

    # -- outgoing -------------------------------------------------------------

    def _send(self, frame: dict) -> None:
        data = (json.dumps(frame, separators=(",", ":"), ensure_ascii=False) + "\n").encode("utf-8")
        with self._write_lock:
            if self._closed is not None:
                raise self._closed
            try:
                assert self.proc.stdin is not None
                self.proc.stdin.write(data)
                self.proc.stdin.flush()
            except (OSError, ValueError):
                raise self._closed or TransportClosedError("the dsh process closed its input", stderr_tail="\n".join(self.stderr_tail())) from None

    def request(self, method: str, params: Any, timeout: Optional[float] = None) -> Any:
        """Sends a request and waits for its result. On timeout it sends
        $/cancel, forgets the id and raises TimeoutError; the transport stays usable."""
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
            try:
                self.notify("$/cancel", {"id": rid})
            except TransportClosedError:
                pass
            raise TimeoutError(f"{method} got no response within {timeout}s") from None
        finally:
            with self._lock:
                self._pending.pop(rid, None)

    def notify(self, method: str, params: Any) -> None:
        self._send({"jsonrpc": "2.0", "method": method, "params": params})

    # -- incoming -------------------------------------------------------------

    def _read(self) -> None:
        assert self.proc.stdout is not None
        for raw in self.proc.stdout:
            try:
                msg = json.loads(raw)
                if not isinstance(msg, dict):
                    raise ValueError("frame is not an object")
            except ValueError as e:
                self.protocol_errors.append(f"bad frame from dsh: {e}")
                continue
            if "method" in msg:
                if "id" in msg:
                    self._host_request(msg)
                elif msg["method"] == "$/cancel":
                    ev = self._inflight.get((msg.get("params") or {}).get("id"))
                    if ev is not None:
                        ev.set()
                else:
                    try:
                        self._notes.put_nowait((msg["method"], msg.get("params")))
                    except queue.Full:
                        self._fail(SlowConsumerError(f"more than {NOTIFY_QUEUE} notifications are waiting for the consumer"))
                        return
            elif "id" in msg:
                with self._lock:
                    fut = self._pending.pop(msg["id"], None) if isinstance(msg["id"], int) else None
                if fut is None:
                    self.protocol_errors.append(f"response for unknown id {msg['id']!r}")
                elif "error" in msg:
                    fut.set_exception(RpcError.from_wire(msg["error"]))
                else:
                    fut.set_result(msg.get("result"))
        self._fail(None)

    def _read_stderr(self) -> None:
        assert self.proc.stderr is not None
        for raw in self.proc.stderr:
            self._stderr.append(raw.decode("utf-8", "replace").rstrip("\r\n"))

    def _dispatch(self) -> None:
        while True:
            item = self._notes.get()
            if item is None:
                return
            if self._on_notification is not None:
                try:
                    self._on_notification(*item)
                except Exception as e:  # a subscriber bug must not stop delivery
                    self.protocol_errors.append(f"notification handler for {item[0]} raised {e!r}")

    def _host_request(self, msg: dict) -> None:
        rid, method = msg["id"], msg["method"]
        handler = self._handlers.get(method)
        if handler is None:
            self._reply_error(rid, METHOD_NOT_FOUND, f"method {method!r} not found", "jsonrpc/method-not-found")
            return
        ev = threading.Event()
        self._inflight[rid] = ev

        def run() -> None:
            try:
                result = handler(msg.get("params"), ev)
            except Exception as e:
                self._reply_error(rid, INTERNAL_ERROR, f"{method} handler failed: {e}", "jsonrpc/internal")
            else:
                if ev.is_set():
                    self._reply_error(rid, CANCELLED, f"{method} was cancelled", "jsonrpc/cancelled")
                else:
                    self._reply({"jsonrpc": "2.0", "id": rid, "result": result})
            finally:
                self._inflight.pop(rid, None)

        try:
            self._pool.submit(run)
        except RuntimeError:
            self._inflight.pop(rid, None)

    def _reply(self, frame: dict) -> None:
        try:
            self._send(frame)
        except TransportClosedError:
            pass

    def _reply_error(self, rid: Any, code: int, message: str, reason: str) -> None:
        self._reply({"jsonrpc": "2.0", "id": rid, "error": {"code": code, "message": message, "data": {"code": reason}}})

    # -- teardown -------------------------------------------------------------

    def stderr_tail(self) -> list[str]:
        return list(self._stderr)

    def _fail(self, cause: Optional[Exception]) -> None:
        """Ends the connection once: every pending call and waiter fails with the cause."""
        with self._lock:
            if self._closed is not None:
                return
            code = self.proc.poll()
            err = cause if isinstance(cause, TransportClosedError) else TransportClosedError(
                str(cause) if cause else "the dsh process closed its output", exit_code=code, stderr_tail="\n".join(self.stderr_tail())
            )
            self._closed = err
            pending, self._pending = self._pending, {}
        for fut in pending.values():
            fut.set_exception(err)
        for ev in list(self._inflight.values()):
            ev.set()
        try:
            self._notes.put_nowait(None)
        except queue.Full:
            pass
        if self._on_close is not None:
            self._on_close(err)

    @property
    def closed(self) -> Optional[TransportClosedError]:
        return self._closed

    def close(self, grace: float = 25.0) -> Optional[int]:
        """The close ladder: shutdown request, close stdin and wait; terminate and
        wait; kill and wait. Idempotent; returns the exit code."""
        if self.proc.poll() is None and self._closed is None:
            try:
                self.request("shutdown", {}, timeout=grace)
            except (RpcError, TimeoutError, TransportClosedError):
                pass
        try:
            if self.proc.stdin:
                self.proc.stdin.close()
        except OSError:
            pass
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
        self._threads[0].join(5.0)
        self._threads[1].join(5.0)
        for pipe in (self.proc.stdout, self.proc.stderr):
            if pipe is not None:
                pipe.close()
        self._fail(None)
        self._pool.shutdown(wait=False, cancel_futures=True)
        return self.proc.returncode
