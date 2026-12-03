"""Harness, Session and RunResult: the public face of the client (DH-D-PYSDK-1,
python-sdk.md sec. 6.2). The client starts `dsh --home <home> --profile sdk`,
speaks the generated wire types over StdioTransport and stops the process with
the close ladder. Use Harness as a context manager.
"""

from __future__ import annotations

import os
import secrets
import threading
import time
from concurrent.futures import Future
from concurrent.futures import TimeoutError as _FutureTimeout
from dataclasses import dataclass, field
from typing import Any, Callable, Mapping, Optional, Sequence

from . import wire
from .errors import HarnessError, SlowConsumerError, TransportClosedError, VersionMismatchError
from .runtime import Runtime, normalize_version, resolve
from .transport import StdioTransport

HANDSHAKE_TIMEOUT = 30.0
SHUTDOWN_GRACE = 25.0
CLIENT_NAME = "dsh-python-sdk"
CLIENT_VERSION = "0"
RUN_EVENT_LIMIT = 10000

ApprovalHandler = Callable[[wire.ApprovalRequest, threading.Event], wire.ApprovalResult]
QuestionHandler = Callable[[wire.QuestionRequest, threading.Event], wire.QuestionResult]


@dataclass(frozen=True)
class RunResult:
    """The outcome of one prompt: its final response and the events it produced."""

    session_id: str
    message_id: str
    final_response: str
    finish_reason: str
    first_seq: int
    last_seq: int
    events: tuple[wire.Event, ...] = field(default_factory=tuple)


class _Run:
    def __init__(self, collect: bool) -> None:
        self.future: Future = Future()
        self.collect = collect
        self.events: list[wire.Event] = []


def check_build(reported: Optional[str], rt: Optional[Runtime]) -> None:
    """The bundled binary's build version must equal the package's, exactly. A host
    that reports no build version is checked by verify_runtime() instead; a binary
    named by dsh_bin or DSH_BIN is the caller's choice and is not checked."""
    got = normalize_version(reported)
    if rt is not None and rt.bundled and got and got != normalize_version(rt.version):
        raise VersionMismatchError(f"the bundled dsh reports build {reported}, the package carries {rt.version}; reinstall the wheel")


class Harness:
    """One dsh child process. Nothing starts until the first call that needs it."""

    def __init__(
        self,
        home: str,
        *,
        dsh_bin: Optional[str] = None,
        argv: Optional[Sequence[str]] = None,
        profile: str = "sdk",
        env: Optional[Mapping[str, str]] = None,
        cwd: Optional[str] = None,
        on_approval: Optional[ApprovalHandler] = None,
        on_question: Optional[QuestionHandler] = None,
        on_event: Optional[Callable[[wire.SessionEventNotification], None]] = None,
        handshake_timeout: float = HANDSHAKE_TIMEOUT,
        shutdown_grace: float = SHUTDOWN_GRACE,
        run_event_limit: int = RUN_EVENT_LIMIT,
    ) -> None:
        if not home:
            raise HarnessError("home is required: the client never starts dsh against the user's own home")
        self.home = home
        self._dsh_bin = dsh_bin
        self._argv = list(argv) if argv else None
        self._profile = profile
        self._env = dict(env or {})
        self._cwd = cwd
        self._on_approval = on_approval
        self._on_question = on_question
        self._on_event = on_event
        self._handshake_timeout = handshake_timeout
        self._shutdown_grace = shutdown_grace
        self._run_event_limit = run_event_limit
        self._lock = threading.Lock()
        self._runs_lock = threading.Lock()
        self._transport: Optional[StdioTransport] = None
        self._runs: dict[tuple[str, str], _Run] = {}
        self.server_info: Optional[wire.InitializeResult] = None
        self.methods: Optional[wire.Methods] = None

    def __enter__(self) -> "Harness":
        self.start()
        return self

    def __exit__(self, *exc: Any) -> None:
        self.close()

    # -- lifecycle ------------------------------------------------------------

    def start(self) -> wire.InitializeResult:
        """Starts and initializes the process once; later calls return the handshake."""
        with self._lock:
            if self.server_info is not None:
                return self.server_info
            env = dict(os.environ)
            env.update(self._env)
            rt = None
            argv = self._argv
            if argv is None:
                rt = resolve(self._dsh_bin, env)
                argv = [rt.path]
            argv = [*argv, "--home", self.home, "--profile", self._profile]
            handlers = {}
            if self._on_approval is not None:
                handlers["approval/request"] = self._typed(self._on_approval, wire.ApprovalRequest)
            if self._on_question is not None:
                handlers["question/ask"] = self._typed(self._on_question, wire.QuestionRequest)
            t = StdioTransport(argv, env=env, cwd=self._cwd, handlers=handlers,
                               on_frame=self._frame, on_notification=self._notification if self._on_event else None,
                               on_close=self._closed)
            self._transport = t
            self.methods = wire.Methods(t)
            caps = wire.ClientCapabilities(approvals=self._on_approval is not None,
                                           questions=self._on_question is not None, stream=False)
            params = wire.InitializeParams(protocol_versions=[wire.PROTOCOL_VERSION],
                                           client_info=wire.Implementation(name=CLIENT_NAME, version=CLIENT_VERSION),
                                           capabilities=caps)
            try:
                try:
                    res = self.methods.initialize(params, timeout=self._handshake_timeout)
                except TimeoutError:
                    t.close(grace=min(self._shutdown_grace, 5.0))
                    tail = "\n".join(t.stderr_tail())
                    raise TimeoutError(f"dsh --profile {self._profile} did not answer initialize within "
                                       f"{self._handshake_timeout}s; standard error ends:\n{tail}") from None
                if res.protocol_version != wire.PROTOCOL_VERSION:
                    raise VersionMismatchError(f"dsh speaks protocol {res.protocol_version}, this client {wire.PROTOCOL_VERSION}")
                check_build(res.server_info.version, rt)
            except BaseException:
                t.close(grace=min(self._shutdown_grace, 5.0))
                self._transport = None
                raise
            self.server_info = res
            return res

    def close(self) -> Optional[int]:
        """Stops the process with the close ladder; idempotent. Returns its exit code."""
        with self._lock:
            t, self._transport = self._transport, None
            self.server_info = None
        return t.close(self._shutdown_grace) if t is not None else None

    @staticmethod
    def _typed(fn: Callable, req_type: type) -> Callable[[Any, threading.Event], Any]:
        def handle(params: Any, cancelled: threading.Event) -> Any:
            return fn(req_type.from_wire(params), cancelled).to_wire()
        return handle

    def _frame(self, method: str, params: Any) -> None:
        """Run bookkeeping on the reader thread: cheap, bounded, never user code.
        Each run collects its session's events up to run_event_limit; overflow
        fails that run alone with SlowConsumerError."""
        if method == "session.event":
            note = wire.SessionEventNotification.from_wire(params)
            failed = []
            with self._runs_lock:
                for key, r in list(self._runs.items()):
                    if key[0] != note.session_id or not r.collect:
                        continue
                    if len(r.events) >= self._run_event_limit:
                        failed.append((key, self._runs.pop(key)))
                    else:
                        r.events.append(note.event)
            for (sid, mid), r in failed:
                r.future.set_exception(SlowConsumerError(
                    f"run {mid} of session {sid} produced more than {self._run_event_limit} events; "
                    "read them with history(after_seq) or run with collect_events=False"))
        elif method == "session.run.completed":
            note = wire.RunCompletedNotification.from_wire(params)
            if note.run.kind != "prompt" or note.run.message_id is None:
                return
            with self._runs_lock:
                run = self._runs.pop((note.session_id, note.run.message_id), None)
            if run is not None:
                run.future.set_result(note)

    def _notification(self, method: str, params: Any) -> None:
        if method == "session.event" and self._on_event is not None:
            self._on_event(wire.SessionEventNotification.from_wire(params))

    def _closed(self, err: TransportClosedError) -> None:
        with self._runs_lock:
            runs, self._runs = self._runs, {}
        for r in runs.values():
            if not r.future.done():
                r.future.set_exception(err)

    def _m(self) -> wire.Methods:
        self.start()
        assert self.methods is not None
        return self.methods

    # -- sessions -------------------------------------------------------------

    def session(self, **kw: Any) -> "Session":
        """Creates a session; keywords are SessionCreateParams fields."""
        res = self._m().session_create(wire.SessionCreateParams(**kw))
        return Session(self, res.session_id, res.cwd)

    def resume(self, session_id: str, **kw: Any) -> "Session":
        res = self._m().session_resume(wire.SessionResumeParams(session_id=session_id, **kw))
        return Session(self, res.session_id, res.cwd)

    def run(self, text: str, timeout: Optional[float] = None, collect_events: bool = True, **kw: Any) -> RunResult:
        """Creates a session, runs one prompt and returns its result; keywords are
        SessionCreateParams fields."""
        return self.session(**kw).run(text, timeout=timeout, collect_events=collect_events)


class Session:
    def __init__(self, harness: Harness, session_id: str, cwd: str) -> None:
        self.harness = harness
        self.id = session_id
        self.cwd = cwd

    def _ref(self) -> wire.SessionRef:
        return wire.SessionRef(session_id=self.id)

    def prompt(self, text: str, message_id: Optional[str] = None) -> wire.SessionPromptResult:
        """Sends a prompt without waiting for the run."""
        content = [wire.ContentBlock(type="text", text=text)]
        return self.harness._m().session_prompt(
            wire.SessionPromptParams(session_id=self.id, content=content, message_id=message_id))

    def run(self, text: str, timeout: Optional[float] = None, collect_events: bool = True) -> RunResult:
        """Sends a prompt and waits for its session.run.completed; the timeout
        bounds the prompt request and the wait together. The waiter is registered
        before the prompt goes out, so a fast run is never missed. events holds
        this run's events (seq within first_seq..last_seq)."""
        deadline = None if timeout is None else time.monotonic() + timeout
        h = self.harness
        h.start()
        mid = "sdk-" + secrets.token_hex(8)
        run = _Run(collect_events)
        with h._lock:
            closed = h._transport.closed if h._transport else None
        if closed is not None:
            raise closed
        with h._runs_lock:
            h._runs[(self.id, mid)] = run
        left = lambda: None if deadline is None else max(0.0, deadline - time.monotonic())  # noqa: E731
        try:
            content = [wire.ContentBlock(type="text", text=text)]
            try:
                h._m().session_prompt(wire.SessionPromptParams(session_id=self.id, content=content, message_id=mid), timeout=left())
            except TransportClosedError:
                # The host may complete the run and exit before answering the prompt.
                if not run.future.done() or run.future.exception() is not None:
                    raise
            note = run.future.result(left())
        except BaseException as e:
            with h._runs_lock:
                h._runs.pop((self.id, mid), None)
            if isinstance(e, _FutureTimeout) and not isinstance(e, TimeoutError):  # Python 3.10
                raise TimeoutError(f"run {mid} did not complete within {timeout}s") from None
            raise
        events = tuple(e for e in run.events if note.first_seq <= e.seq <= note.last_seq)
        return RunResult(self.id, mid, note.final_response, note.finish_reason, note.first_seq, note.last_seq, events)

    def wait(self) -> int:
        return self.harness._m().session_wait(self._ref()).last_seq

    def cancel(self, inbox: str = "keep") -> wire.SessionCancelResult:
        return self.harness._m().session_cancel(wire.SessionCancelParams(session_id=self.id, inbox=inbox))

    def close(self) -> int:
        return self.harness._m().session_close(self._ref()).last_seq

    def history(self, after_seq: Optional[int] = None, limit: Optional[int] = None) -> wire.SessionHistoryResult:
        return self.harness._m().session_history(
            wire.SessionHistoryParams(session_id=self.id, after_seq=after_seq, limit=limit))

    def get_working_directory(self) -> str:
        return self.harness._m().session_working_directory_get(self._ref()).cwd

    def set_working_directory(self, path: str) -> str:
        res = self.harness._m().session_working_directory_set(wire.WorkingDirectorySetParams(session_id=self.id, path=path))
        self.cwd = res.cwd
        return res.cwd
