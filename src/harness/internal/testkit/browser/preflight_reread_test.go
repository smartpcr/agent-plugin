package browser

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// A browser whose first `--version` run says nothing in time is still told too old
// when its headless start fails, and unavailable when it is at the floor: a loaded
// machine does not turn one reason into the other, nor stretch the preflight. The
// two version runs are simulated, so the reason does not depend on how fast this
// machine starts a process; the headless start is the stub's own.
func TestPreflightReadsASlowVersionAgain(t *testing.T) {
	bin := stub(t)
	for _, c := range []struct {
		name  string
		major int
		want  herr.Reason
	}{
		{"too old", MinMajor - 1, ReasonTooOld},
		{"at the floor", MinMajor, ReasonUnavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(EnvBrowser, bin)
			version := strconv.Itoa(c.major) + ".0.7000.1"
			var mu sync.Mutex
			var bounds []time.Duration
			run := func(_ context.Context, spec subprocess.Spec, opts subprocess.RunOptions) (subprocess.Result, error) {
				if want := []string{bin, "--version"}; !slices.Equal(spec.Argv, want) {
					t.Errorf("a version read ran %q, want %q", spec.Argv, want)
				}
				mu.Lock()
				defer mu.Unlock()
				bounds = append(bounds, opts.Timeout)
				if len(bounds) == 1 {
					return subprocess.Result{}, context.DeadlineExceeded
				}
				return subprocess.Result{Stdout: subprocess.Output{Bytes: []byte("Chromium " + version + "\n")}}, nil
			}
			preflight := func() (Info, error) {
				mu.Lock()
				bounds = nil
				mu.Unlock()
				start := time.Now()
				info, err := Probe{run: run}.Preflight(t.Context())
				if took := time.Since(start); took > 11*time.Second {
					t.Errorf("the preflight took %s, want within 11s", took)
				}
				return info, err
			}
			var info Info
			var err error
			if c.want == ReasonUnavailable {
				info, err = preflightOfARunStub(t, preflight)
			} else {
				info, err = preflight()
			}
			wantReason(t, err, c.want)
			if c.major < MinMajor && (info.Major != c.major || info.Version != version) {
				t.Errorf("info %+v, want version %s", info, version)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(bounds) != 2 {
				t.Fatalf("%d version reads, want the first and one more", len(bounds))
			}
			for i, b := range bounds {
				if b <= 0 || b > versionTimeout {
					t.Errorf("version read %d is bounded by %s, want within %s", i+1, b, versionTimeout)
				}
			}
		})
	}
}

// A real browser that hangs on `--version` gives no version, and its read ends in
// the time it has. The stub creates its marker just before it hangs. A loaded machine
// can end a read before the stub gets that far; such a read proves nothing about a
// hung browser, so it is made again, for up to a minute in all.
func TestReadVersionEndsAHungBrowser(t *testing.T) {
	bin := stub(t)
	hung := filepath.Join(t.TempDir(), "hung")
	t.Setenv("DSH_STUBBROWSER_VERSION", strconv.Itoa(MinMajor)+".0.7000.1")
	t.Setenv("DSH_STUBBROWSER_VERSION_HANG", hung)
	var err error
	for end := time.Now().Add(time.Minute); time.Now().Before(end); {
		start := time.Now()
		if got := readVersion(t.Context(), bin, start.Add(StartTimeout), subprocess.Run); got != "" {
			t.Fatalf("readVersion of a hung browser = %q, want none", got)
		}
		if took := time.Since(start); took > 11*time.Second {
			t.Errorf("the read took %s, want within 11s", took)
		}
		if _, err = os.Stat(hung); err == nil {
			return
		}
	}
	t.Fatalf("the stub never hung, so no read ended a hung browser: %v", err)
}
