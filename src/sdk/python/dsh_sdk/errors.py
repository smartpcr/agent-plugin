"""The errors of the dsh Python client (DH-D-PYSDK-1, python-sdk.md sec. 6.2).

Every error the client raises is a HarnessError; a caller compares an RpcError's
reason (the <domain>/<reason> code of the protocol), never its message text.
"""

from __future__ import annotations

from typing import Any, Optional


class HarnessError(Exception):
    """The base of every error the client raises."""


class ProtocolError(HarnessError):
    """A message from the host does not match the protocol: a missing required
    field, a wrong type, a value outside a closed set or a line that is not JSON."""


class TransportClosedError(HarnessError):
    """The host exited or closed its output; every waiter is failed with this."""

    def __init__(self, message: str, exit_code: Optional[int] = None, stderr_tail: str = "") -> None:
        detail = message
        if exit_code is not None:
            detail += f" (exit status {exit_code})"
        if stderr_tail:
            detail += f"; standard error ends:\n{stderr_tail}"
        super().__init__(detail)
        self.exit_code = exit_code
        self.stderr_tail = stderr_tail


class RpcError(HarnessError):
    """An error response from the host."""

    def __init__(self, code: int, message: str, reason: str = "", data: Any = None) -> None:
        super().__init__(f"{reason or code}: {message}")
        self.code = code
        self.reason = reason
        self.message = message
        self.data = data

    @classmethod
    def from_wire(cls, err: Any) -> "RpcError":
        """Reads a JSON-RPC error object; data.code carries the reason. A malformed
        object raises ProtocolError."""
        code = err.get("code") if isinstance(err, dict) else None
        if not isinstance(code, int) or isinstance(code, bool) or not isinstance(err.get("message", ""), str):
            raise ProtocolError(f"malformed error object {err!r}")
        data = err.get("data")
        reason = data.get("code", "") if isinstance(data, dict) else ""
        return cls(code, err.get("message", ""), reason if isinstance(reason, str) else "", data)


class VersionMismatchError(HarnessError):
    """The host speaks another protocol version, or the bundled binary reports
    another build version than the installed package."""


class RuntimeNotFoundError(HarnessError):
    """No usable dsh binary: none bundled for this platform, not executable, of the
    wrong size, or failing verify_runtime(). The message names the fix."""


class SlowConsumerError(HarnessError):
    """A run's or subscription's consumer fell behind its bounded buffer; read what
    was missed with Session.history(after_seq). A run's error carries after_seq,
    the seq just before the run's first event."""

    def __init__(self, message: str, after_seq: Optional[int] = None) -> None:
        super().__init__(message)
        self.after_seq = after_seq
