"""Harness, Session and RunResult: the public face of the client (DH-D-PYSDK-1,
python-sdk.md sec. 6.2). The client starts `dsh --home <home> --profile sdk`,
speaks the generated wire types over StdioTransport and stops the process with
the close ladder. Use Harness as a context manager.
"""

from __future__ import annotations

import os
import subprocess
import threading
import time
from collections import OrderedDict
from concurrent.futures import Future
from concurrent.futures import TimeoutError as _FutureTimeout
from dataclasses import dataclass, field
from typing import Any, Callable, Mapping, Optional, Sequence

from . import runtime as _runtime
from . import wire
from .errors import HarnessError, ProtocolError, SlowConsumerError, TransportClosedError, VersionMismatchError
from .runtime import Runtime, normalize_version, reported_version
from .tools import Tool, ToolSet
from .transport import StdioTransport

HANDSHAKE_TIMEOUT = 30.0
SHUTDOWN_GRACE = 25.0
CLIENT_NAME = "dsh-python-sdk"
CLIENT_VERSION = "0"
RUN_EVENT_LIMIT = 10000

ApprovalHandler = Callable[[wire.ApprovalRequest, threading.Event], wire.ApprovalResult]
QuestionHandler = Callable[[wire.QuestionRequest, threading.Event], wire.QuestionResult]


ORPHAN_LIMIT = 64
FINISH_DISCARDED = "discarded"
VERSION_PROBE_TIMEOUT = 10.0


@dataclass(frozen=True)
class RunResult:
    """The outcome of one run, a prompt or a command: the host's final response and
    the events it produced. message_id is empty for a command run."""

    session_id: str
    message_id: str
    final_response: str
    finish_reason: str
    first_seq: int
    last_seq: int
    events: tuple[wire.Event, ...] = field(default_factory=tuple)
    kind: str = "prompt"
    command_id: Optional[str] = None


# A completed run as the reader saw it: its notice, its events, and whether the
# session's buffer overflowed while it ran.
_Outcome = tuple[wire.RunCompletedNotification, tuple[wire.Event, ...], bool]


class _Run:
    def __init__(self, collect: bool) -> None:
        self.future: Future = Future()
        self.collect = collect


class _SessionBuf:
    """The events of one session kept while a run of it waits, bounded.

    Run ranges are not disjoint: a turn completes every message it claimed with
    the same range, and a queued message discarded mid-turn completes with a
    range inside the open turn. So a completion copies its range and never drops
    events; only a turn's end (any reason but discarded) marks the events up to
    its last seq as finished, and they are dropped when the next, later event
    arrives -- after every completion of that turn. Seqs that did not fit are
    kept as lost intervals [start, end]; a run fails with SlowConsumerError only
    when its own range meets one."""

    def __init__(self) -> None:
        self.events: list[wire.Event] = []
        self.lost: list[list[Optional[int]]] = []
        self.finished_through: Optional[int] = None
        self.waiters = 0

    def add(self, ev: wire.Event, limit: int) -> None:
        if self.finished_through is not None and ev.seq > self.finished_through:
            done, self.finished_through = self.finished_through, None
            self.events = [e for e in self.events if e.seq > done]
            for iv in self.lost:
                if iv[1] is None and iv[0] <= done:
                    iv[1] = done
            self.lost = [iv for iv in self.lost if iv[1] is None or iv[1] > done]
        open_lost = bool(self.lost) and self.lost[-1][1] is None
        if len(self.events) >= limit:
            if not open_lost:
                self.lost.append([ev.seq, None])
            return
        if open_lost:
            self.lost[-1][1] = ev.seq - 1
        self.events.append(ev)

    def take(self, note: wire.RunCompletedNotification) -> tuple[tuple[wire.Event, ...], bool]:
        first, last = note.first_seq, note.last_seq
        events = tuple(e for e in self.events if first <= e.seq <= last)
        lost = any(iv[0] <= last and (iv[1] is None or iv[1] >= first) for iv in self.lost)
        if note.finish_reason != FINISH_DISCARDED:
            self.finished_through = max(self.finished_through or 0, last)
        return events, lost


def check_build(reported: Optional[str], rt: Optional[Runtime]) -> None:
    """The bundled binary's build version must equal the package's, exactly. A
    binary named by dsh_bin or DSH_BIN is the caller's choice and is not checked.
    An empty report is resolved by Harness.start with probe_build first."""
    got = normalize_version(reported)
    if rt is not None and rt.bundled and got != normalize_version(rt.version):
        raise VersionMismatchError(f"the bundled dsh reports build {reported!r}, the package carries {rt.version}; reinstall the wheel")


def probe_build(argv: Sequence[str], env: Mapping[str, str], timeout: float = VERSION_PROBE_TIMEOUT) -> str:
    """The build version `<argv> --version` prints, for a host whose handshake
    names none; bounded by timeout."""
    try:
        out = subprocess.run([*argv, "--version"], capture_output=True, text=True, timeout=timeout,
                             env=dict(env), check=False, stdin=subprocess.DEVNULL)
    except (OSError, subprocess.TimeoutExpired) as e:
        raise VersionMismatchError(f"{argv[0]} --version did not answer: {e}") from None
    if out.returncode != 0:
        raise VersionMismatchError(f"{argv[0]} --version exited {out.returncode}: {out.stderr.strip()[-500:]}")
    return reported_version(out.stdout)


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
        tools: Sequence[Tool] = (),
        handshake_timeout: float = HANDSHAKE_TIMEOUT,
        shutdown_grace: float = SHUTDOWN_GRACE,
        run_event_limit: int = RUN_EVENT_LIMIT,
    ) -> None:
        if not home:
            raise HarnessError("home is required: the client never starts dsh against the user's own home")
        self.home = home
        self._tools = ToolSet(tools)
        if self._tools and on_approval is None:
            raise HarnessError("tools need an on_approval handler: the host asks for approval of every "
                               "call to a client tool, and without one every call is refused")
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
        self._runs: dict[tuple[str, str, str], _Run] = {}
        self._bufs: dict[str, _SessionBuf] = {}
        self._orphans: "OrderedDict[tuple[str, str, str], _Outcome]" = OrderedDict()
        self.server_info: Optional[wire.InitializeResult] = None
        self.methods: Optional[wire.Methods] = None

    def __enter__(self) -> "Harness":
        self.start()
        return self

    def __exit__(self, *exc: Any) -> None:
        self.close()

    # -- lifecycle ------------------------------------------------------------

    def _launch(self, env: Mapping[str, str]) -> tuple[Optional[Runtime], list[str]]:
        """The runtime to check and the command line prefix: the caller's argv,
        else the binary resolve() finds."""
        if self._argv is not None:
            return None, list(self._argv)
        rt = _runtime.resolve(self._dsh_bin, env, bundle=_runtime.BUNDLE_DIR)
        return rt, [rt.path]

    def start(self) -> wire.InitializeResult:
        """Starts and initializes the process once; later calls return the handshake."""
        with self._lock:
            if self.server_info is not None:
                return self.server_info
            env = dict(os.environ)
            env.update(self._env)
            rt, prefix = self._launch(env)
            argv = [*prefix, "--home", self.home, "--profile", self._profile]
            handlers = {}
            if self._on_approval is not None:
                handlers["approval/request"] = self._typed(self._on_approval, wire.ApprovalRequest)
            if self._on_question is not None:
                handlers["question/ask"] = self._typed(self._on_question, wire.QuestionRequest)
            if self._tools:
                handlers["tool/call"] = self._tools.handle
            t = StdioTransport(argv, env=env, cwd=self._cwd, handlers=handlers,
                               on_frame=self._frame, on_notification=self._notification if self._on_event else None,
                               on_close=self._closed)
            self._transport = t
            self.methods = wire.Methods(t)
            caps = wire.ClientCapabilities(approvals=self._on_approval is not None,
                                           questions=self._on_question is not None, stream=False,
                                           tools=self._tools.declarations() or None)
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
                if self._tools and not res.capabilities.client_tools:
                    raise HarnessError("dsh does not accept tools declared by a client: the profile must switch "
                                       "on wire.sdk clientTools")
                reported = res.server_info.version
                if rt is not None and rt.bundled and not normalize_version(reported):
                    reported = probe_build(prefix, env, min(self._handshake_timeout, VERSION_PROBE_TIMEOUT))
                check_build(reported, rt)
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
        Events are kept per session only while a run of that session waits (see
        _SessionBuf for what a completion takes and when events are dropped)."""
        if method == "session.event":
            note = wire.SessionEventNotification.from_wire(params)
            with self._runs_lock:
                buf = self._bufs.get(note.session_id)
                if buf is not None:
                    buf.add(note.event, self._run_event_limit)
        elif method == "session.run.completed":
            note = wire.RunCompletedNotification.from_wire(params)
            rid = note.run.message_id if note.run.kind == "prompt" else note.run.command_id
            if rid is None:
                return
            key = (note.session_id, note.run.kind, rid)
            with self._runs_lock:
                buf = self._bufs.get(note.session_id)
                if buf is None:
                    return
                events, lost = buf.take(note)
                outcome: _Outcome = (note, events, lost)
                run = self._runs.pop(key, None)
                if run is None:
                    # The completion beat the session/query answer that names it.
                    self._orphans[key] = outcome
                    while len(self._orphans) > ORPHAN_LIMIT:
                        self._orphans.popitem(last=False)
            if run is not None:
                run.future.set_result(outcome)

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
        """Sends the input with session/query and waits for the completion notice
        of the run it started, a prompt or a command (the host decides which).
        The timeout bounds the query and the wait together. events holds this
        run's events; past run_event_limit the run fails with SlowConsumerError
        and history(after_seq) returns what it missed."""
        deadline = None if timeout is None else time.monotonic() + timeout
        left = lambda: None if deadline is None else max(0.0, deadline - time.monotonic())  # noqa: E731
        h = self.harness
        h.start()
        run = _Run(collect_events)
        with h._runs_lock:
            buf = h._bufs.setdefault(self.id, _SessionBuf())
            buf.waiters += 1
        key = None
        try:
            content = [wire.ContentBlock(type="text", text=text)]
            res = h._m().session_query(wire.SessionQueryParams(session_id=self.id, content=content), timeout=left())
            rid = res.message_id if res.kind == "prompt" else res.command_id
            if not rid:
                raise ProtocolError(f"session/query answered kind {res.kind!r} without its id")
            key = (self.id, res.kind, rid)
            with h._runs_lock:
                outcome = h._orphans.pop(key, None)
                if outcome is None:
                    h._runs[key] = run
            if outcome is None:
                with h._lock:
                    closed = h._transport.closed if h._transport else TransportClosedError("the harness is closed")
                if closed is not None and not run.future.done():
                    raise closed
                outcome = run.future.result(left())
        except _FutureTimeout as e:
            if isinstance(e, TimeoutError):
                raise
            raise TimeoutError(f"run in session {self.id} did not complete within {timeout}s") from None  # Python 3.10
        finally:
            with h._runs_lock:
                if key is not None:
                    h._runs.pop(key, None)
                buf.waiters -= 1
                if buf.waiters == 0 and h._bufs.get(self.id) is buf:
                    del h._bufs[self.id]
        note, events, overflowed = outcome
        if collect_events and overflowed:
            raise SlowConsumerError(
                f"run {rid} of session {self.id} produced more than {h._run_event_limit} events; read "
                f"seq {note.first_seq}..{note.last_seq} with history(after_seq) or run with collect_events=False",
                after_seq=note.first_seq - 1)
        return RunResult(self.id, note.run.message_id or "", note.final_response, note.finish_reason,
                         note.first_seq, note.last_seq, events if collect_events else (), note.run.kind, note.run.command_id)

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
