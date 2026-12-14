// Package pysuite runs the Python SDK's unittest suites from Go, so the lanes and
// trace-tests see them. It lives in the src/sdk module, which contains the Python
// tree: Go's test cache tracks only the files a test opens inside its own module,
// so here a Python-only edit invalidates the cached result.
package pysuite

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// suiteReportMargin is how long before the test binary's deadline a suite that is
// still running is stopped, so its output is reported by this test and not lost
// in the binary's time-out panic.
const suiteReportMargin = 30 * time.Second

// pythonSuite runs the given unittest modules of src/sdk/python with the lane's
// interpreter. A missing interpreter or pip fails the row; it never skips.
func pythonSuite(t *testing.T, modules ...string) {
	t.Helper()
	readSources(t, ".")
	python := os.Getenv("DSH_PYTHON")
	if python == "" {
		python = "python"
		if _, err := exec.LookPath(python); err != nil {
			python = "python3"
		}
	}
	if out, err := exec.Command(python, "-m", "pip", "--version").CombinedOutput(); err != nil {
		t.Fatalf("preflight %s -m pip --version: %v\n%s (install CPython 3.10+ with pip or set DSH_PYTHON)", python, err, out)
	}
	// The bound only stops a hang, so it comes from the test binary's own deadline
	// (go test -timeout) and leaves time to report what the suite printed. A fixed
	// five minutes was a speed limit on a suite that is mostly interpreter starts:
	// one loaded lane run took 278 s for the client suite alone.
	ctx, cancel := context.WithCancel(context.Background())
	if deadline, ok := t.Deadline(); ok {
		ctx, cancel = context.WithDeadline(context.Background(), deadline.Add(-suiteReportMargin))
	}
	defer cancel()
	cmd := exec.CommandContext(ctx, python, append([]string{"-W", "error::ResourceWarning", "-m", "unittest", "-v"}, modules...)...)
	// A stopped interpreter can leave a stand-in child holding the output pipe;
	// without this the read would outlast the stop.
	cmd.WaitDelay = suiteReportMargin / 3
	cmd.Dir = "."
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python -m unittest %v: %v\n%s", modules, err, out)
	}
	t.Logf("%s", out)
}

// readSources reads every file under dir in this process: Go's test cache keys a
// result on the files the test opens, not on what the Python child opens, so a
// Python-only edit must reach the cache through these reads.
func readSources(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && (d.Name() == "__pycache__" || d.Name() == "_bin" || d.Name() == ".venv"):
			return filepath.SkipDir
		case d.IsDir():
			return nil
		}
		_, err = os.ReadFile(path)
		return err
	})
	if err != nil {
		t.Fatalf("reading the Python sources: %v", err)
	}
}

// Given the generated wire module, when Python decodes and re-encodes messages,
// then they equal the input JSON (required nulls kept), bad messages raise
// ProtocolError and the package imports with only the standard library (the
// import half of DH-T-PYSDK-9; the wheel half is in internal/release/pywheel). The
// Go-written samples are checked by TestPythonRoundTripsGoSamples.
//
//dsh:test DH-T-PYSDK-9
func TestPythonWireSuite(t *testing.T) {
	pythonSuite(t, "tests.test_wire")
}

// Given a stand-in dsh, when the Python client starts, drives and stops it, then
// lifecycle, routing, handlers (client calls from a handler, cancellation on
// withdrawal, close and peer loss, capability flags, the bound), prompt and
// command runs with run-scoped bounded events in one session, malformed frames,
// stalled input, version checks and the resolver behave as the design's rows state.
//
//dsh:test DH-T-PYSDK-1, DH-T-PYSDK-2, DH-T-PYSDK-3, DH-T-PYSDK-4, DH-T-PYSDK-5, DH-T-PYSDK-6
func TestPythonClientSuite(t *testing.T) {
	pythonSuite(t, "tests.test_client")
}

// Given the console shim and a bundle, when the shim runs a stand-in binary and
// verify_runtime() checks the bundle, then arguments, environment and exit code
// pass through on both paths, and an intact tree passes while a changed byte
// fails (on Windows the intact-tree half runs in the pywheel install test).
//
//dsh:test DH-T-PYSDK-12, DH-T-PYSDK-13
func TestPythonLauncherSuite(t *testing.T) {
	pythonSuite(t, "tests.test_launcher")
}

// Given a stand-in dsh and tools defined in Python, when the client declares
// them and the host calls them, then they appear in the handshake, a call runs
// the function on a worker thread with decoded arguments, its return value and
// its exception are encoded as the documented reply, withdrawal and close set
// its cancellation event, and bad or duplicate tools are rejected before start.
//
//dsh:test DH-T-PYSDK-14
func TestPythonToolsSuite(t *testing.T) {
	pythonSuite(t, "tests.test_tools")
}
