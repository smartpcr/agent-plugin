//go:build scenario

package scenarios

import (
	"fmt"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// dshBinary is the built dsh under test, recorded as the scenario's build
// (scenario.Bin): the binary DSH_BIN names, else cmd/dsh from this checkout
// built once per test binary and build variant (a test that sets GOOS, GOARCH,
// CGO_ENABLED or GOFLAGS gets that build, checked against its build
// information). With tags, cmd/dsh is built with them once per test binary
// (scenario.BinTagged), and the row records that build, never DSH_BIN's.
func dshBinary(t *testing.T, tags ...string) string {
	t.Helper()
	if len(tags) == 0 {
		return scenario.Bin(t)
	}
	return scenario.BinTagged(t, tags...)
}

// dshRun is one finished run of the binary.
type dshRun struct {
	stdout, stderr string
	code           int
	took           time.Duration
}

// runDsh runs bin with args and env added to the parent environment in a process
// tree of its own (launcher.Run), waits up to within for it to exit, and returns
// what it wrote and its exit code. A run whose tree outlives within -- the binary
// hangs, or a descendant holds its output -- is stopped whole and fails the scenario.
func runDsh(t *testing.T, within time.Duration, env []string, bin string, args ...string) dshRun {
	t.Helper()
	r, err := tryDsh(t, within, env, bin, args...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// tryDsh is runDsh with its failure returned, for a preflight that records it.
func tryDsh(t *testing.T, within time.Duration, env []string, bin string, args ...string) (dshRun, error) {
	t.Helper()
	h, err := launcher.Run(t, within, launcher.Program{Argv: append([]string{bin}, args...), Env: env})
	if err != nil {
		return dshRun{}, fmt.Errorf("%s %v: %w within %s\nstdout:\n%s\nstderr:\n%s", bin, args, err, within, h.Stdout.String(), h.Stderr.String())
	}
	return dshRun{stdout: h.Stdout.String(), stderr: h.Stderr.String(), code: h.Process.ExitCode(), took: time.Since(h.Started)}, nil
}

// dshHost is a running instance of the binary in a process tree of its own
// (launcher.Spawn); on Windows the tree's root is the console host that gives the
// binary a console terminate can close.
type dshHost struct {
	*launcher.Host
	pid func() int
}

// startDsh starts bin with args and env added to the parent environment, so that
// terminate can reach it. At cleanup a tree still running is stopped whole, with
// its output logged, within a bound.
func startDsh(t *testing.T, env []string, bin string, args ...string) *dshHost {
	t.Helper()
	return startDshIn(t, "", env, bin, args...)
}

// startDshIn is startDsh with the tree started in dir ("" is the test's own
// working directory); the console and terminal hosts in between start their
// child in the directory they run in, so bin runs in dir.
func startDshIn(t *testing.T, dir string, env []string, bin string, args ...string) *dshHost {
	t.Helper()
	argv, env, pid := hostCommand(t, env, bin, args...)
	h := launcher.Spawn(t, launcher.Program{Argv: argv, Env: env, Dir: dir})
	return &dshHost{Host: h, pid: func() int { return pid(h) }}
}

// output is everything the host wrote so far, standard output first.
func (h *dshHost) output() string { return h.Stdout.String() + h.Stderr.String() }

// await waits up to within for the host to exit and reports whether it did.
func (h *dshHost) await(within time.Duration) bool { return h.Await(within) }

// code is the exit status of an exited host, -1 when it did not exit normally.
func (h *dshHost) code() int { return h.Process.ExitCode() }

// waitFor polls the host's output until match finds something, and returns it.
// It fails the scenario when the host exits first or within passes.
func (h *dshHost) waitFor(t *testing.T, within time.Duration, what string, match func(string) string) string {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		if got := match(h.output()); got != "" {
			return got
		}
		select {
		case <-h.Process.Exited():
			if got := match(h.output()); got != "" {
				return got
			}
			t.Fatalf("the host ended with exit %d before %s:\n%s", h.code(), what, h.output())
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s within %s:\n%s", what, within, h.output())
		}
	}
}
