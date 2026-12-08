"""Tools defined in Python (DH-D-PYSDK-5, DH-ADR-PYSDK-8).

A Tool is a Python function the model can call: a name, a description, the JSON
Schema of its arguments and the function. Pass tools to Harness(tools=[...]); the
client declares them in the handshake and the host registers them for the
sessions this client creates or resumes. A call reaches the function only after
the host's tool pipeline (schema check, policy, approval) let it through, as the
host request tool/call, which the transport's dispatcher runs on a worker thread:

    def lookup(args, cancelled):
        return db[args["id"]]

    Harness(home, tools=[Tool("lookup", "Looks a record up by id.", SCHEMA, lookup)],
            on_approval=...)

The function gets the decoded arguments (a dict) and a threading.Event set when
the host withdraws the call or the connection ends; a long function should check
it. Its return value is the result: a str as it is, a wire.ToolCallResult or a
list of wire.ContentBlock unchanged, anything else as JSON. An exception is the
error result the model reads (isError), naming its type and message.

The function runs in this process, with its rights, outside the host's sandbox:
the host's checks run before the call is sent and nothing confines the function.
The host asks for approval of every call, so the Harness requires an on_approval
handler with tools and raises HarnessError without one. The tools vanish when the client disconnects; a call in flight then
settles "outcome unknown" in the host.
"""

from __future__ import annotations

import json
import re
import threading
from dataclasses import dataclass
from typing import Any, Callable, Iterable, Optional

from . import wire
from .errors import HarnessError

ToolFunction = Callable[[dict, threading.Event], Any]

_NAME = re.compile(r"[A-Za-z0-9_-]{1,64}")


@dataclass(frozen=True)
class Tool:
    """One function offered to the model; input_schema is a JSON Schema object."""

    name: str
    description: str
    input_schema: dict
    function: ToolFunction

    def declaration(self) -> wire.ToolDeclaration:
        return wire.ToolDeclaration(name=self.name, description=self.description, input_schema=self.input_schema)


def tool(name: Optional[str] = None, *, description: Optional[str] = None,
         input_schema: Optional[dict] = None) -> Callable[[ToolFunction], Tool]:
    """A decorator making a Tool of a function: the name defaults to the
    function's, the description to its docstring and the schema to an object
    with no declared properties."""

    def make(fn: ToolFunction) -> Tool:
        return Tool(name or fn.__name__, description if description is not None else (fn.__doc__ or "").strip(),
                    input_schema if input_schema is not None else {"type": "object", "properties": {}}, fn)
    return make


class ToolSet:
    """The tools of one Harness, checked before anything starts: a name the host
    cannot register, a blank description, a schema that is not an object, a
    function that is not callable or two tools of one name raise HarnessError."""

    def __init__(self, tools: Iterable[Tool]) -> None:
        self._tools: dict[str, Tool] = {}
        for t in tools:
            if not isinstance(t, Tool):
                raise HarnessError(f"tools: {t!r} is not a dsh_sdk.Tool")
            if not isinstance(t.name, str) or not _NAME.fullmatch(t.name):
                raise HarnessError(f"tools: name {t.name!r} is not 1 to 64 of [A-Za-z0-9_-]")
            if not (t.description or "").strip():
                raise HarnessError(f"tools: tool {t.name!r} has a blank description")
            if not isinstance(t.input_schema, dict):
                raise HarnessError(f"tools: the input schema of {t.name!r} is not a JSON object")
            if not callable(t.function):
                raise HarnessError(f"tools: the function of {t.name!r} is not callable")
            if t.name in self._tools:
                raise HarnessError(f"tools: two tools are named {t.name!r}")
            self._tools[t.name] = t

    def __bool__(self) -> bool:
        return bool(self._tools)

    def declarations(self) -> list[wire.ToolDeclaration]:
        return [t.declaration() for t in self._tools.values()]

    def handle(self, params: Any, cancelled: threading.Event) -> Any:
        """The dispatcher's handler of tool/call, on a worker thread: decodes the
        call, runs the function and encodes its reply."""
        call = wire.ToolCallParams.from_wire(params)
        t = self._tools.get(call.name)
        if t is None:
            return _error(f"this client declared no tool {call.name!r}").to_wire()
        args = call.arguments if call.arguments is not None else {}
        try:
            out = t.function(args, cancelled)
        except Exception as e:
            return _error(f"{type(e).__name__}: {e}").to_wire()
        return encode_result(out).to_wire()


def encode_result(out: Any) -> wire.ToolCallResult:
    """A function's return value as the reply to tool/call."""
    if isinstance(out, wire.ToolCallResult):
        return out
    if isinstance(out, list) and out and all(isinstance(b, wire.ContentBlock) for b in out):
        return wire.ToolCallResult(content=list(out))
    text = out if isinstance(out, str) else json.dumps(out, ensure_ascii=False, default=str)
    return wire.ToolCallResult(content=[wire.ContentBlock(type="text", text=text)])


def _error(text: str) -> wire.ToolCallResult:
    return wire.ToolCallResult(content=[wire.ContentBlock(type="text", text=text)], is_error=True)
