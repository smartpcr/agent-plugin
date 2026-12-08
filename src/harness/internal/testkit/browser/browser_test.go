package browser

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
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
		_, err := Preflight(t.Context())
		wantReason(t, err, ReasonUnavailable)
	})
}

// TestPreflightVersionFloorAndStartTimeout is the scenario "Version floor and
// start timeout": the stub browser one major below the floor fails with
// browser/too-old, and at the floor but hanging on start fails with
// browser/start-timeout within 11s (M3-C-15).
//
// The 11s is StartTimeout plus 1s to spawn and tear down the stub, which holds
// when the test is selected with -run (as the scenario's command runs it). A
// plain `go test ./...` runs it beside every other package of the module, where
// spawning and killing a process can lag by over a second; there the run is
// held to the preflight's own bounds (the version read and the start) plus the
// same 1s. Either way it must have waited out the start timeout, not failed early.
func TestPreflightVersionFloorAndStartTimeout(t *testing.T) {
	bin := stub(t)
	t.Setenv(EnvBrowser, bin)

	t.Setenv("DSH_STUBBROWSER_VERSION", strconv.Itoa(MinMajor-1)+".0.7000.1")
	info, err := Preflight(t.Context())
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
	if took < StartTimeout {
		t.Fatalf("start-timeout after %s, before the start timeout of %s", took, StartTimeout)
	}
	bound := StartTimeout + time.Second
	if f := flag.Lookup("test.run"); f == nil || f.Value.String() == "" {
		bound += versionTimeout
	}
	if took > bound {
		t.Fatalf("start-timeout took %s, want within %s", took, bound)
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
