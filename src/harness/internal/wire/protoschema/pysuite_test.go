package protoschema

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// pythonSuite runs the given unittest modules of src/sdk/python with the lane's
// interpreter. A missing interpreter or pip fails the row; it never skips.
func pythonSuite(t *testing.T, modules ...string) {
	t.Helper()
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
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, append([]string{"-W", "error::ResourceWarning", "-m", "unittest", "-v"}, modules...)...)
	cmd.Dir = filepath.Join(repoRoot, "src", "sdk", "python")
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python -m unittest %v: %v\n%s", modules, err, out)
	}
	t.Logf("%s", out)
}

// Given the generated wire module, when Python decodes and re-encodes messages,
// then they equal the input JSON (required nulls kept), bad messages raise
// ProtocolError and the package imports with only the standard library. The Go-written
// sample folder of DH-T-PYSDK-8 and the wheel half of DH-T-PYSDK-9 are still to come.
func TestPythonWireSuite(t *testing.T) {
	pythonSuite(t, "tests.test_wire")
}

// Given a stand-in dsh, when the Python client starts, drives and stops it, then
// lifecycle, routing, handlers, version checks and the resolver behave as the
// design's rows state.
//
//dsh:test DH-T-PYSDK-1, DH-T-PYSDK-2, DH-T-PYSDK-3
func TestPythonClientSuite(t *testing.T) {
	pythonSuite(t, "tests.test_client")
}
