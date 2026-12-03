"""Finding and checking the dsh binary (DH-D-PYSDK-4, python-sdk.md sec. 6.3-6.4).

The binary comes from, in order: the dsh_bin argument, the DSH_BIN environment
variable, or the binary the platform wheel bundles in dsh_sdk/_bin beside its
manifest. Nothing else is searched: not PATH, not the network.
"""

from __future__ import annotations

import hashlib
import json
import os
import subprocess
import sys
from dataclasses import dataclass
from pathlib import Path
from typing import Mapping, Optional

from .errors import RuntimeNotFoundError

BIN_ENV = "DSH_BIN"
BUNDLE_DIR = Path(__file__).resolve().parent / "_bin"
MANIFEST = "manifest.json"


@dataclass(frozen=True)
class Runtime:
    """A resolved binary. bundled is True only for the wheel's own binary, whose
    manifest version the host's build version must equal."""

    path: str
    bundled: bool
    version: Optional[str] = None
    target: Optional[str] = None
    size: Optional[int] = None
    sha256: Optional[str] = None


def _manifest(bundle: Path) -> dict:
    try:
        return json.loads((bundle / MANIFEST).read_text(encoding="utf-8"))
    except FileNotFoundError:
        raise RuntimeNotFoundError(
            f"no dsh binary is bundled for this platform ({sys.platform}): this is the pure wheel or a "
            f"source tree; pass dsh_bin= or set {BIN_ENV} to a dsh from the release archive"
        ) from None
    except (OSError, ValueError) as e:
        raise RuntimeNotFoundError(f"the bundled manifest {bundle / MANIFEST} is unreadable ({e}); reinstall the wheel") from None


def resolve(dsh_bin: Optional[str] = None, env: Optional[Mapping[str, str]] = None, bundle: Path = BUNDLE_DIR) -> Runtime:
    """Resolves the binary with the cheap start checks: it exists, is executable
    and, when bundled, has the size its manifest states."""
    explicit = dsh_bin or (env if env is not None else os.environ).get(BIN_ENV) or ""
    if explicit:
        if not os.path.isfile(explicit):
            raise RuntimeNotFoundError(f"dsh binary {explicit!r} does not exist (dsh_bin or {BIN_ENV})")
        return Runtime(path=explicit, bundled=False)
    m = _manifest(bundle)
    path = bundle / str(m.get("binary", ""))
    if not m.get("binary") or not path.is_file():
        raise RuntimeNotFoundError(f"the bundled binary {path} is missing; reinstall the wheel or pass dsh_bin=")
    if os.name != "nt" and not os.access(path, os.X_OK):
        raise RuntimeNotFoundError(f"the bundled binary {path} is not executable; reinstall the wheel or pass dsh_bin=")
    if path.stat().st_size != m.get("size"):
        raise RuntimeNotFoundError(
            f"the bundled binary {path} has {path.stat().st_size} bytes, the manifest says {m.get('size')}; reinstall the wheel"
        )
    return Runtime(str(path), True, m.get("version"), m.get("target"), m.get("size"), m.get("sha256"))


def normalize_version(v: Optional[str]) -> str:
    """One spelling of a build version: no leading "v", no surrounding space."""
    v = (v or "").strip()
    return v[1:] if v[:1] == "v" else v


def reported_version(output: str) -> str:
    """The version token of `dsh --version` output ("dsh <version> (...)")."""
    words = output.strip().split()
    return normalize_version(words[1]) if len(words) >= 2 and words[0] == "dsh" else ""


def runtime_path() -> str:
    """The path of the binary the client would start."""
    return resolve().path


def _record_hash(bundle: Path, path: Path) -> Optional[str]:
    """The sha256 the wheel's RECORD lists for path, hex, or None outside a wheel."""
    pkg = bundle.parent
    for dist in pkg.parent.glob("*.dist-info"):
        record = dist / "RECORD"
        if not record.is_file():
            continue
        rel = path.relative_to(pkg.parent).as_posix()
        for line in record.read_text(encoding="utf-8").splitlines():
            name, _, rest = line.partition(",")
            if name == rel and rest.startswith("sha256="):
                import base64

                digest = rest.split(",")[0][len("sha256="):]
                return base64.urlsafe_b64decode(digest + "=" * (-len(digest) % 4)).hex()
    return None


def verify_runtime(bundle: Path = BUNDLE_DIR, timeout: float = 30.0) -> Runtime:
    """Checks the bundled binary in full and runs it: its SHA-256 equals the
    manifest's and RECORD's, and `dsh --version` prints the manifest's version.
    Returns the runtime; raises RuntimeNotFoundError naming what failed."""
    rt = resolve(dsh_bin=None, env={}, bundle=bundle)
    path = Path(rt.path)
    digest = hashlib.sha256(path.read_bytes()).hexdigest()
    if digest != rt.sha256:
        raise RuntimeNotFoundError(f"the bundled binary {path} has sha256 {digest}, the manifest says {rt.sha256}; reinstall the wheel")
    recorded = _record_hash(bundle, path)
    if recorded is not None and recorded != digest:
        raise RuntimeNotFoundError(f"the bundled binary {path} has sha256 {digest}, RECORD says {recorded}; reinstall the wheel")
    try:
        out = subprocess.run([str(path), "--version"], capture_output=True, text=True, timeout=timeout, check=False)
    except (OSError, subprocess.TimeoutExpired) as e:
        raise RuntimeNotFoundError(f"the bundled binary {path} does not run: {e}") from None
    if out.returncode != 0 or not rt.version or reported_version(out.stdout) != normalize_version(rt.version):
        raise RuntimeNotFoundError(
            f"{path} --version exited {out.returncode} printing {out.stdout.strip()!r}; the manifest says {rt.version!r}"
        )
    return rt
