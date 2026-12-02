"""dsh_sdk: the Python client of dsh (C145, python-sdk.md).

A pure-Python, standard-library-only client that starts dsh as a child process
and speaks the SDK protocol over its stdio. The wire types and method stubs in
dsh_sdk.wire are generated from src/sdk/protocol/schema.json; do not edit them.
"""

from .errors import (
    HarnessError,
    ProtocolError,
    RpcError,
    RuntimeNotFoundError,
    SlowConsumerError,
    TransportClosedError,
    VersionMismatchError,
)
from .wire import ERROR_CODES, PROTOCOL_VERSION

__all__ = [
    "ERROR_CODES",
    "PROTOCOL_VERSION",
    "HarnessError",
    "ProtocolError",
    "RpcError",
    "RuntimeNotFoundError",
    "SlowConsumerError",
    "TransportClosedError",
    "VersionMismatchError",
]
