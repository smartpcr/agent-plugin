package browser

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

func TestMain(m *testing.M) { dshbin.Main(m) }

// recordingTB is a testing.TB that records Fatal and Skip calls; its other methods
// are the nil embedded interface and panic, so an unexpected call shows.
type recordingTB struct {
	testing.TB
	mu     sync.Mutex
	fatals []string
	skips  []string
}

func (r *recordingTB) Helper() {}

func (r *recordingTB) Fatal(args ...any) { r.fatal(fmt.Sprint(args...)) }

func (r *recordingTB) Fatalf(format string, args ...any) { r.fatal(fmt.Sprintf(format, args...)) }

func (r *recordingTB) Skip(args ...any) { r.skip(fmt.Sprint(args...)) }

func (r *recordingTB) Skipf(format string, args ...any) { r.skip(fmt.Sprintf(format, args...)) }

func (r *recordingTB) SkipNow() { r.skip("SkipNow") }

func (r *recordingTB) fatal(msg string) {
	r.mu.Lock()
	r.fatals = append(r.fatals, msg)
	r.mu.Unlock()
	runtime.Goexit()
}

func (r *recordingTB) skip(msg string) {
	r.mu.Lock()
	r.skips = append(r.skips, msg)
	r.mu.Unlock()
	runtime.Goexit()
}

// run calls f with r on its own goroutine, as the testing package runs a test, so
// that Fatal and Skip end only f.
func (r *recordingTB) run(f func(testing.TB)) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		f(r)
	}()
	<-done
}

// TestRequireFailsAndNeverSkipsWithoutABrowser is the scenario "Missing browser
// fails, never skips": with DSH_BROWSER unset and a lookup that finds nothing,
// Require records one Fatal with browser/unavailable and no Skip (M3-C-15).
func TestRequireFailsAndNeverSkipsWithoutABrowser(t *testing.T) {
	p := Probe{
		Getenv: func(string) string { return "" },
		Lookup: func() (string, error) { return "", errors.New("no chrome on this runner") },
	}
	tb := &recordingTB{}
	returned := false
	tb.run(func(tb testing.TB) {
		p.Require(tb)
		returned = true
	})
	if returned {
		t.Fatal("Require returned without failing")
	}
	if len(tb.skips) != 0 {
		t.Fatalf("Require skipped: %q", tb.skips)
	}
	if len(tb.fatals) != 1 || !strings.Contains(tb.fatals[0], string(ReasonUnavailable)) {
		t.Fatalf("Fatal calls %q, want one naming %s", tb.fatals, ReasonUnavailable)
	}
}

// TestPreflightUnavailable covers the other ways to have no browser: a named
// DSH_BROWSER that does not exist, and a binary that exits instead of starting.
func TestPreflightUnavailable(t *testing.T) {
	t.Run("missing path", func(t *testing.T) {
		p := Probe{Getenv: func(string) string { return t.TempDir() + "/no-such-browser" }}
		_, err := p.Preflight(t.Context())
		wantReason(t, err, ReasonUnavailable)
	})
	t.Run("exits on start", func(t *testing.T) {
		t.Setenv(EnvBrowser, stub(t))
		t.Setenv("DSH_STUBBROWSER_VERSION", strconv.Itoa(MinMajor)+".0.0.0")
		_, err := preflightOfARunStub(t, func() (Info, error) { return Preflight(t.Context()) })
		wantReason(t, err, ReasonUnavailable)
	})
}

// TestPreflightVersionFloorAndStartTimeout is the scenario "Version floor and
// start timeout": the stub browser one major below the floor fails with
// browser/too-old, and at the floor but hanging on start fails with
// browser/start-timeout within 11s (M3-C-15).
func TestPreflightVersionFloorAndStartTimeout(t *testing.T) {
	bin := stub(t)
	t.Setenv(EnvBrowser, bin)

	t.Setenv("DSH_STUBBROWSER_VERSION", strconv.Itoa(MinMajor-1)+".0.7000.1")
	info, err := preflightOfAReadVersion(t)
	wantReason(t, err, ReasonTooOld)
	if info.Major != MinMajor-1 || info.Path != bin || info.Source != EnvBrowser {
		t.Fatalf("too-old info %+v, want major %d from %s at %s", info, MinMajor-1, EnvBrowser, bin)
	}

	t.Setenv("DSH_STUBBROWSER_VERSION", strconv.Itoa(MinMajor)+".0.7000.1")
	t.Setenv("DSH_STUBBROWSER_HANG", "1")
	start := time.Now()
	_, err = Preflight(t.Context())
	took := time.Since(start)
	wantReason(t, err, ReasonStartTimeout)
	if took > 11*time.Second {
		t.Fatalf("start-timeout took %s, want within 11s", took)
	}
}

// TestReadVersionSharesThePreflightDeadline pins the one deadline of the
// preflight: with time left the version is read once, bounded by the lesser of
// versionTimeout and the time left, and with none left no `--version` child runs,
// so the version read cannot stretch the start timeout. The runner is simulated,
// so host load cannot change the result; the too-old case of
// TestPreflightVersionFloorAndStartTimeout reads the version from a real child
// under its enforced bound.
func TestReadVersionSharesThePreflightDeadline(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "browser")
	want := strconv.Itoa(MinMajor) + ".0.7000.1"
	for _, c := range []struct {
		name string
		left time.Duration
		max  time.Duration // zero wants no run and no version
	}{
		{"time left", StartTimeout, versionTimeout},
		{"less than versionTimeout left", versionTimeout / 2, versionTimeout / 2},
		{"past the deadline", -time.Second, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			var argvs [][]string
			var bounds []time.Duration
			run := func(_ context.Context, spec subprocess.Spec, opts subprocess.RunOptions) (subprocess.Result, error) {
				argvs = append(argvs, spec.Argv)
				bounds = append(bounds, opts.Timeout)
				return subprocess.Result{Stdout: subprocess.Output{Bytes: []byte("Chromium " + want + "\n")}}, nil
			}
			got := readVersion(t.Context(), bin, time.Now().Add(c.left), run)
			if c.max == 0 {
				if got != "" || len(argvs) != 0 {
					t.Fatalf("readVersion past the deadline = %q after runs %q, want none and no run", got, argvs)
				}
				return
			}
			if got != want {
				t.Fatalf("readVersion with %s left = %q, want %q", c.left, got, want)
			}
			if len(argvs) != 1 || !slices.Equal(argvs[0], []string{bin, "--version"}) {
				t.Fatalf("readVersion with %s left ran %q, want one %s --version", c.left, argvs, bin)
			}
			if bounds[0] <= 0 || bounds[0] > c.max {
				t.Fatalf("--version bound with %s left = %s, want above 0 and within %s", c.left, bounds[0], c.max)
			}
		})
	}
}

// A version read that takes its whole time does not hold up the headless start: the
// start goes ahead beside it, and its product gives the version. The read is
// simulated and ends only when the preflight ends it; the start is the stub's own.
func TestPreflightStartsBesideASlowVersion(t *testing.T) {
	t.Setenv(EnvBrowser, stub(t))
	t.Setenv("DSH_STUBBROWSER_CDP", "1")
	t.Setenv("DSH_STUBBROWSER_VERSION", "150.0.7871.46")
	var reads atomic.Int32
	run := func(ctx context.Context, _ subprocess.Spec, _ subprocess.RunOptions) (subprocess.Result, error) {
		reads.Add(1)
		<-ctx.Done()
		return subprocess.Result{}, ctx.Err()
	}
	info, err := preflightOfARunStub(t, func() (Info, error) {
		reads.Store(0)
		ctx, cancel := context.WithTimeout(t.Context(), StartTimeout+time.Second)
		defer cancel()
		return Probe{run: run}.Preflight(ctx)
	})
	if err != nil {
		t.Fatalf("Preflight beside a version read that never ends = %v, want a pass", err)
	}
	if info.Major != 150 || info.Product == "" {
		t.Errorf("info %+v, want the version of the browser's product", info)
	}
	if n := reads.Load(); n < 1 {
		t.Errorf("%d version reads, want one", n)
	}
}

// A browser that does not start and whose version no read gave is unavailable, and
// the error says why the version is missing.
func TestPreflightNamesAnUnreadVersion(t *testing.T) {
	t.Setenv(EnvBrowser, stub(t))
	run := func(context.Context, subprocess.Spec, subprocess.RunOptions) (subprocess.Result, error) {
		return subprocess.Result{}, errors.New("simulated read failure")
	}
	info, err := preflightOfARunStub(t, func() (Info, error) { return Probe{run: run}.Preflight(t.Context()) })
	wantReason(t, err, ReasonUnavailable)
	if !strings.Contains(err.Error(), "version was not read: simulated read failure") {
		t.Errorf("error %v, want it to name the failed version read", err)
	}
	if info.Version != "" {
		t.Errorf("version %q of a browser whose version was not read", info.Version)
	}
}

func TestReasonsAreValid(t *testing.T) {
	for _, r := range []herr.Reason{ReasonUnavailable, ReasonTooOld, ReasonStartTimeout} {
		if !r.Valid() || !strings.HasPrefix(string(r), "browser/") {
			t.Errorf("reason %q is not a valid browser/ reason", r)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"158.0.8127.37", "158.0.8127.37", 0},
		{"158.0.8127.37", "99.0.1.1", 1},
		{"150.0.1.2", "150.0.1.10", -1},
	} {
		if got := compareVersions(c.a, c.b); (got > 0) != (c.want > 0) || (got < 0) != (c.want < 0) {
			t.Errorf("compareVersions(%q, %q) = %d, want sign of %d", c.a, c.b, got, c.want)
		}
	}
}

func TestFreshProfile(t *testing.T) {
	dir := t.TempDir() + "/profile"
	if err := freshProfile(dir); err != nil {
		t.Fatalf("absent profile: %v", err)
	}
	if err := freshProfile(dir); err != nil {
		t.Fatalf("empty profile: %v", err)
	}
	if err := freshProfile(t.TempDir() + "/.."); err == nil {
		t.Fatal("a used profile passed as fresh")
	}
}

// New on a context that ended before the browser started fails with the
// context's error instead of hanging: its Close has no browser to stop, and
// must not wait for one.
func TestNewOnAnEndedContextFails(t *testing.T) {
	t.Setenv(EnvBrowser, stub(t))
	t.Setenv("DSH_STUBBROWSER_VERSION", strconv.Itoa(MinMajor)+".0.7000.1")
	t.Setenv("DSH_STUBBROWSER_CDP", "1")
	profile := filepath.Join(t.TempDir(), "profile")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// New runs on its own goroutine so that a hang fails the test at the
	// bound; the cleanup waits for that goroutine as long again.
	done := make(chan error, 1)
	go func() {
		b, err := New(ctx, profile)
		if b != nil {
			b.Close()
		}
		done <- err
	}()
	wait := func() (bool, error) {
		bound, stop := context.WithTimeout(context.WithoutCancel(t.Context()), StartTimeout)
		defer stop()
		select {
		case err := <-done:
			done <- err
			return true, err
		case <-bound.Done():
			return false, nil
		}
	}
	t.Cleanup(func() {
		if ok, _ := wait(); !ok {
			t.Errorf("New on an ended context still runs %s after its test", StartTimeout)
		}
	})
	ok, err := wait()
	if !ok {
		t.Fatalf("New on an ended context did not return within %s", StartTimeout)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("New on an ended context = %v; want %v", err, context.Canceled)
	}
}

// stub is the stub browser, built once per test binary.
func stub(t *testing.T) string {
	t.Helper()
	return dshbin.Program(t, "./internal/testkit/browser/testdata/stubbrowser")
}

// preflightOfARunStub is preflight's result over a stub that exits on start. The
// stub records its headless start just before it exits. A loaded machine can reach
// the start timeout before the stub runs; such a run proves nothing about a browser
// that exits, so it is made again, at most three times in all.
func preflightOfARunStub(t *testing.T, preflight func() (Info, error)) (Info, error) {
	t.Helper()
	dir := t.TempDir()
	for run := 1; ; run++ {
		record := filepath.Join(dir, strconv.Itoa(run))
		t.Setenv("DSH_STUBBROWSER_PIDS", record)
		deadline := time.Now().Add(StartTimeout)
		info, err := preflight()
		st, serr := os.Stat(record)
		if serr == nil && st.ModTime().Before(deadline) {
			return info, err
		}
		if run == 3 || !herr.Has(err, ReasonStartTimeout) {
			t.Fatalf("run %d: the stub did not run in time (%v): %v", run, serr, err)
		}
		t.Logf("run %d: the stub had not run by the start timeout", run)
	}
}

// preflightOfAReadVersion is the preflight's result over a real `--version` child. A
// loaded machine can run every read out of its enforced bound before the stub prints;
// such a run proves nothing about a browser below the floor, so it is made again, at
// most three times in all. A read that ended in any other way is not made again.
func preflightOfAReadVersion(t *testing.T) (Info, error) {
	t.Helper()
	for run := 1; ; run++ {
		var mu sync.Mutex
		reads, late := 0, 0
		info, err := Probe{run: func(ctx context.Context, spec subprocess.Spec, opts subprocess.RunOptions) (subprocess.Result, error) {
			res, err := subprocess.Run(ctx, spec, opts)
			mu.Lock()
			defer mu.Unlock()
			reads++
			if herr.Has(err, subprocess.ReasonDeadline) {
				late++
			}
			return res, err
		}}.Preflight(t.Context())
		mu.Lock()
		allLate := reads > 0 && late == reads
		mu.Unlock()
		if run == 3 || !allLate {
			return info, err
		}
		t.Logf("run %d: %d version reads ran out of their time: %v", run, reads, err)
	}
}

func wantReason(t *testing.T, err error, want herr.Reason) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want %s", want)
	}
	if !herr.Has(err, want) {
		t.Fatalf("error %v, want reason %s", err, want)
	}
}

// Attach fails without an address and when nothing answers at it; it never
// falls back to a browser of this machine.
func TestAttachFailsWithoutARunningBrowser(t *testing.T) {
	if _, err := Attach(t.Context(), ""); err == nil {
		t.Errorf("Attach with no address succeeded")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	t.Cleanup(func() { _ = l.Close() })
	if _, err := Attach(t.Context(), "ws://"+addr+"/devtools/browser/none"); err == nil {
		t.Errorf("Attach to %s, where nothing listens, succeeded", addr)
	}
}
