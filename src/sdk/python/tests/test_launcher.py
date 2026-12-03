"""The dsh console shim (DH-T-PYSDK-13) and verify_runtime() on an intact bundle (DH-T-PYSDK-12)."""

import hashlib
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from dsh_sdk import launcher
from dsh_sdk import runtime as rt

CHILD = "import os, sys; print(' '.join(sys.argv[1:]) + '|' + os.environ.get('DSH_SHIM_KEY', '')); sys.exit(7)"


class LauncherTest(unittest.TestCase):
    def test_posix_path_replaces_the_process_with_args(self):
        class Replaced(Exception):
            pass

        with mock.patch.object(launcher.os, "execv", side_effect=Replaced) as execv, \
                mock.patch.object(launcher.subprocess, "call") as call, self.assertRaises(Replaced):
            launcher.main(["--home", "h", "run"], binary="/opt/dsh", posix=True)
        call.assert_not_called()
        execv.assert_called_once_with("/opt/dsh", ["/opt/dsh", "--home", "h", "run"])

    def test_windows_path_passes_args_and_env_and_returns_exit_code(self):
        script = Path(tempfile.mkdtemp()) / "child.py"
        script.write_text(CHILD)
        calls = []
        real = subprocess.call

        def call(argv):
            calls.append(argv)
            return real([sys.executable, str(script), *argv[1:]], stdout=out)

        out_path = script.with_suffix(".out")
        with open(out_path, "w") as out, mock.patch.dict(os.environ, {"DSH_SHIM_KEY": "k1"}), \
                mock.patch.object(launcher.subprocess, "call", side_effect=call):
            code = launcher.main(["a b", "--x"], binary="dsh.exe", posix=False)
        self.assertEqual(code, 7)
        self.assertEqual(calls, [["dsh.exe", "a b", "--x"]])
        self.assertEqual(out_path.read_text().strip(), "a b --x|k1")
        shutil.rmtree(script.parent)

    def test_missing_bundle_exits_127_naming_the_fix(self):
        err = []
        with mock.patch.object(launcher, "resolve", side_effect=rt.RuntimeNotFoundError("no dsh binary is bundled")), \
                mock.patch.object(launcher.sys, "stderr") as stderr:
            stderr.write.side_effect = err.append
            self.assertEqual(launcher.main([]), 127)
        self.assertIn("no dsh binary is bundled", "".join(err))

    def test_shim_ignores_dsh_bin(self):
        with mock.patch.object(launcher, "resolve", return_value=rt.Runtime(path="bundled", bundled=True)) as res, \
                mock.patch.object(launcher.subprocess, "call", return_value=0):
            launcher.main([], posix=False)
        res.assert_called_once_with(dsh_bin=None, env={})


class VerifyRuntimeTest(unittest.TestCase):
    def test_intact_bundle_passes_and_a_changed_byte_fails(self):
        if os.name == "nt":
            self.skipTest("a script stand-in cannot run as a Windows binary; the Go wheel install test covers it")
        bundle = Path(tempfile.mkdtemp())
        exe = bundle / "dsh"
        exe.write_bytes(b"#!/bin/sh\necho 'dsh v2.0.1 (rev; go; os/arch)'\n")
        exe.chmod(0o755)
        data = exe.read_bytes()
        (bundle / "manifest.json").write_text(json.dumps({"binary": "dsh", "version": "2.0.1", "target": "t",
                                                          "size": len(data), "sha256": hashlib.sha256(data).hexdigest()}))
        self.assertEqual(rt.verify_runtime(bundle).version, "2.0.1")
        exe.write_bytes(data.replace(b"2.0.1", b"2.0.2"))
        with self.assertRaises(rt.RuntimeNotFoundError):
            rt.verify_runtime(bundle)
        shutil.rmtree(bundle)


if __name__ == "__main__":
    unittest.main()
