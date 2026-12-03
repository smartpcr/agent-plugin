"""The `dsh` console command of the wheel (DH-D-PYSDK-4, python-sdk.md sec. 6.4).

It runs the bundled binary with the same arguments and environment: on POSIX it
replaces this process with it, on Windows it waits and returns its exit code.
It adds no home rule of its own.
"""

from __future__ import annotations

import os
import subprocess
import sys
from typing import Optional, Sequence

from .errors import RuntimeNotFoundError
from .runtime import resolve


def main(argv: Optional[Sequence[str]] = None, binary: Optional[str] = None, posix: Optional[bool] = None) -> int:
    args = list(sys.argv[1:] if argv is None else argv)
    try:
        path = binary or resolve(dsh_bin=None, env={}).path
    except RuntimeNotFoundError as e:
        print(f"dsh: {e}", file=sys.stderr)
        return 127
    if posix if posix is not None else os.name != "nt":
        os.execv(path, [path, *args])
    return subprocess.call([path, *args])


if __name__ == "__main__":
    sys.exit(main())
