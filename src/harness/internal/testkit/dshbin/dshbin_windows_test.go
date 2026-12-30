package dshbin

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// heldProgram makes a build directory with a dsh.exe in it, makes it the
// package's own for this test, and returns it with the program held open, which
// keeps Windows from removing it. The handle is closed when the test ends, if the
// test did not close it.
func heldProgram(t *testing.T) (build string, held *os.File) {
	t.Helper()
	build = filepath.Join(t.TempDir(), "dshbin")
	program := filepath.Join(build, "build-1", "dsh.exe")
	if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, []byte("a program"), 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(program)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	swap(t, true, "")
	mu.Lock()
	dir = build
	mu.Unlock()
	return build, held
}

// cleanUpOutput is cleanUp's status and what it printed on stderr.
func cleanUpOutput(t *testing.T, code int, limit time.Duration) (status int, printed string) {
	t.Helper()
	out, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	stderr := os.Stderr
	os.Stderr = out
	defer func() { os.Stderr = stderr }()
	status = cleanUp(code, limit)
	b, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return status, string(b)
}

// A program file released a few seconds after the tests does not fail the test
// binary: the clean-up waits for it and says so.
func TestCleanUpWaitsForAHeldProgram(t *testing.T) {
	build, held := heldProgram(t)
	const hold = 3 * time.Second
	start := time.Now()
	release := time.AfterFunc(hold, func() { _ = held.Close() })
	defer release.Stop()
	status, printed := cleanUpOutput(t, 0, time.Minute)
	if took := time.Since(start); took < hold {
		t.Errorf("the clean-up ended after %s, before the program was released", took)
	}
	if status != 0 {
		t.Errorf("status %d, want 0", status)
	}
	if !strings.HasPrefix(printed, "dshbin: "+build+" was removed after ") || strings.Count(printed, "\n") != 1 {
		t.Errorf("stderr %q, want one line that the directory was removed after a wait", printed)
	}
	if _, err := os.Stat(build); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s survives the clean-up (%v)", build, err)
	}
}

// A program file held past the limit fails a test binary whose tests passed,
// keeps the status of one whose tests failed, and is named on stderr.
func TestCleanUpFailsWhenTheProgramStaysHeld(t *testing.T) {
	build, held := heldProgram(t)
	for _, c := range []struct{ code, want int }{{0, 1}, {3, 3}} {
		status, printed := cleanUpOutput(t, c.code, 200*time.Millisecond)
		if status != c.want {
			t.Errorf("status %d for the tests' status %d, want %d", status, c.code, c.want)
		}
		if !strings.HasPrefix(printed, "dshbin: removing "+build+": ") || !strings.Contains(printed, "dsh.exe") || strings.Count(printed, "\n") != 1 {
			t.Errorf("stderr %q, want one line that names the dsh.exe it could not remove", printed)
		}
		if _, err := os.Stat(held.Name()); err != nil {
			t.Errorf("the held program is gone: %v", err)
		}
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(build); err != nil {
		t.Errorf("removing the released directory: %v", err)
	}
}
