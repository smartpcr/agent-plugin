package scenario

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// TestMain runs the tests through dshbin, which builds the stub browser once per
// test binary and removes it when the tests end.
func TestMain(m *testing.M) { dshbin.Main(m) }

// stubBrowser is internal/testkit/browser's stub Chromium: `--version` prints
// DSH_STUBBROWSER_VERSION; a headless start exits at once, never answers the
// DevTools pipe with DSH_STUBBROWSER_HANG=1, or serves one blank page with
// DSH_STUBBROWSER_CDP=1 (every evaluation true; none answered with
// DSH_STUBBROWSER_EVAL_HANG=1) and appends its pid to DSH_STUBBROWSER_PIDS.
func stubBrowser(t *testing.T) string {
	t.Helper()
	return dshbin.Program(t, "./internal/testkit/browser/testdata/stubbrowser")
}

// OpenBrowser without a usable Chromium -- none at DSH_BROWSER, one below the
// version floor, one that exits or hangs on its headless start -- fails t once
// with the preflight's reason and never skips it (M3-C-15); it does not return.
func TestOpenBrowserFailsAndNeverSkipsWithoutAUsableChromium(t *testing.T) {
	stub := stubBrowser(t)
	// The preflight gives the version read 5 s, and a first start of the binary
	// just built can take longer; without this run "too old" may read no version.
	res, err := subprocess.Run(t.Context(), subprocess.Spec{
		Argv:   []string{stub, "--version"},
		Env:    subprocess.Env(os.Environ()),
		Launch: sandbox.Trusted("scenario: the first start of the stub browser this test built"),
	}, subprocess.RunOptions{Timeout: time.Minute})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("the stub browser's first start: exit code %d, error %v", res.ExitCode, err)
	}
	floor := strconv.Itoa(browser.MinMajor) + ".0.7000.1"
	cases := []struct {
		name, path, version, hang string
		reason                    string
	}{
		{"missing", filepath.Join(t.TempDir(), "no-such-chromium"), "", "", string(browser.ReasonUnavailable)},
		{"too old", stub, strconv.Itoa(browser.MinMajor-1) + ".0.7000.1", "", string(browser.ReasonTooOld)},
		{"exits on start", stub, floor, "", string(browser.ReasonUnavailable)},
		{"hangs on start", stub, floor, "1", string(browser.ReasonStartTimeout)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(browser.EnvBrowser, c.path)
			t.Setenv("DSH_STUBBROWSER_VERSION", c.version)
			t.Setenv("DSH_STUBBROWSER_HANG", c.hang)
			r := &recorder{TB: t}
			returned := false
			r.run(func() {
				OpenBrowser(r, filepath.Join(t.TempDir(), "profile"))
				returned = true
			})
			if returned {
				t.Error("OpenBrowser returned without a usable Chromium")
			}
			if r.Skipped() {
				t.Errorf("OpenBrowser skipped: %q", r.skips)
			}
			if len(r.failures) != 1 || !strings.Contains(r.failures[0], c.reason) {
				t.Errorf("failures %q, want one naming %s", r.failures, c.reason)
			}
		})
	}
}

// servingStub points DSH_BROWSER at the stub serving its blank page and returns
// the file each of its processes appends its pid to.
func servingStub(t *testing.T, evalHang bool) (pids string) {
	t.Helper()
	pids = filepath.Join(t.TempDir(), "pids")
	t.Setenv(browser.EnvBrowser, stubBrowser(t))
	t.Setenv("DSH_STUBBROWSER_VERSION", strconv.Itoa(browser.MinMajor)+".0.7000.1")
	t.Setenv("DSH_STUBBROWSER_HANG", "")
	t.Setenv("DSH_STUBBROWSER_CDP", "1")
	t.Setenv("DSH_STUBBROWSER_EVAL_HANG", map[bool]string{true: "1"}[evalHang])
	t.Setenv("DSH_STUBBROWSER_PIDS", pids)
	return pids
}

// stubPIDs are the pids the stub's processes wrote: the preflight's, then the
// browser's.
func stubPIDs(t *testing.T, path string) []int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the stub's pids: %v", err)
	}
	var pids []int
	for _, f := range strings.Fields(string(b)) {
		pid, err := strconv.Atoi(f)
		if err != nil {
			t.Fatalf("the stub's pids %q: %v", b, err)
		}
		pids = append(pids, pid)
	}
	if len(pids) < 2 {
		t.Fatalf("the stub's pids %v: want the preflight's and the browser's", pids)
	}
	return pids
}

// running reports whether process pid has not exited (subprocesstest.Exited).
// Whether pid can still be opened does not tell: on Windows the process object
// of a process that exited, and that its parent waited for, lives on while any
// other process on the machine still holds a handle to it, so a waited-for stub
// can still be opened, already signalled and with its exit code, for a while
// after its test ended. Its exit code, not its handle, says it ended.
func running(pid int) bool { return !subprocesstest.Exited(pid) }

// assertExited fails t for each stub process still running.
func assertExited(t *testing.T, pids []int) {
	t.Helper()
	for _, pid := range pids {
		if running(pid) {
			t.Errorf("stub browser process %d still runs after its test ended", pid)
		}
	}
}

// OpenBrowser registers its release: the page answers while the sub-test that
// opened it runs; once that sub-test ends, its cleanup has closed the browser
// without an error and waited for its process, which no longer exists.
func TestOpenBrowserReleasesTheBrowserAtCleanup(t *testing.T) {
	pidFile := servingStub(t, false)
	var pid int
	ok := t.Run("open", func(t *testing.T) {
		b := OpenBrowser(t, filepath.Join(t.TempDir(), "profile"))
		if v, err := Eval[bool](b, `true`); err != nil || !v {
			t.Fatalf("Eval in the open browser = %v, %v; want true", v, err)
		}
		pids := stubPIDs(t, pidFile)
		pid = pids[len(pids)-1]
		if !running(pid) {
			t.Fatalf("the open browser's process %d is not running", pid)
		}
	})
	if !ok {
		t.Fatal("the sub-test that opened the browser failed (its cleanup reports a failed Close)")
	}
	assertExited(t, stubPIDs(t, pidFile))
}

// A browser lives at most its bound: an evaluation the page never answers fails
// once the bound has passed instead of holding the test, and the cleanup still
// stops the process and fails t, because the browser outlived its bound.
func TestOpenBrowserWithinBoundsTheBrowsersOperations(t *testing.T) {
	// The bound also covers the browser's start, which may take up to
	// browser.StartTimeout (M3-C-15); a shorter life fails the open on a loaded
	// machine before the evaluation it is about.
	const life = browser.StartTimeout + 3*time.Second
	pidFile := servingStub(t, true)
	r := &recorder{}
	t.Run("open", func(t *testing.T) {
		r.TB = t
		b := OpenBrowserWithin(r, filepath.Join(t.TempDir(), "profile"), life)
		start := time.Now()
		_, err := Eval[bool](b, `true`)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Eval on a page that never answers = %v; want the bound's %v", err, context.DeadlineExceeded)
		}
		if took := time.Since(start); took > life+10*time.Second {
			t.Errorf("Eval returned after %s; want within the browser's life %s", took, life)
		}
	})
	if len(r.failures) != 1 || !strings.Contains(r.failures[0], "scenario: closing Chromium") {
		t.Errorf("failures %q; want one from the cleanup's failed Close", r.failures)
	}
	assertExited(t, stubPIDs(t, pidFile))
}
