package diag

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
)

// goRoot is a cordis root providing p as Key and app as launch.AppKey.
func goRoot(t *testing.T, p *Path, app launch.App) *cordis.Context {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	if _, err := Key.Provide(root, p); err != nil {
		t.Fatal(err)
	}
	if app != nil {
		if _, err := launch.AppKey.Provide(root, app); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// fakeStop replaces the fatal stop for the test and counts its calls.
func fakeStop(t *testing.T) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	real := fatalStop
	fatalStop = func(launch.App) { calls.Add(1) }
	t.Cleanup(func() { fatalStop = real })
	return &calls
}

// A goroutine started by Go that panics, with a string or with the runtime.Error
// of a nil dereference, writes one report naming the source and the panicking
// goroutine's stack, names it on standard error, and runs the fatal stop once
// (E2E-G4-01).
func TestGoTurnsAPanicIntoAReportAndAStop(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fn    func()
		value string
		cause bool
	}{
		{"string", func() { panic("boom") }, "boom", false},
		{"runtime error", func() {
			var p *int
			_ = *p
		}, "runtime error: invalid memory address or nil pointer dereference", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			var stderr bytes.Buffer
			p := New(Config{Reports: dir, Stderr: &stderr})
			calls := fakeStop(t)
			ctx := goRoot(t, p, launch.NewApp())
			synctest.Test(t, func(t *testing.T) {
				Go(ctx, "crash", tc.fn)
				synctest.Wait()
			})
			if n := calls.Load(); n != 1 {
				t.Fatalf("fatal stop called %d times, want 1", n)
			}
			names, err := Reports(dir)
			if err != nil || len(names) != 1 {
				t.Fatalf("reports = %q, %v; want one", names, err)
			}
			report := filepath.Join(dir, names[0])
			if said, got := p.Said(); !said || got != report {
				t.Errorf("Said = %v, %q; want %s", said, got, report)
			}
			if want := "dsh: fatal: crash: panic: " + tc.value + " (report: " + report + ")\n"; !strings.HasPrefix(stderr.String(), want) {
				t.Errorf("stderr = %q, want prefix %q", stderr.String(), want)
			}
			data, err := os.ReadFile(report)
			if err != nil {
				t.Fatal(err)
			}
			text := string(data)
			for _, want := range []string{"source:  crash", "panic: " + tc.value, "recover_test.go", "*diag.PanicError"} {
				if !strings.Contains(text, want) {
					t.Errorf("report lacks %q:\n%s", want, text)
				}
			}
			var rerr runtime.Error
			if got := errors.As(&PanicError{Value: recoverOf(tc.fn)}, &rerr); got != tc.cause {
				t.Errorf("PanicError unwraps to a runtime.Error = %v, want %v", got, tc.cause)
			}
		})
	}
}

// recoverOf runs fn and returns what it panicked with.
func recoverOf(fn func()) (v any) {
	defer func() { v = recover() }()
	fn()
	return nil
}

// A goroutine that returns normally reports nothing and stops nothing; the
// default fatal stop is a fatal stop of the app with the fatal status.
func TestGoWithoutPanicAndTheRealStop(t *testing.T) {
	t.Run("no panic", func(t *testing.T) {
		dir := t.TempDir()
		p := New(Config{Reports: dir})
		calls := fakeStop(t)
		ctx := goRoot(t, p, launch.NewApp())
		ran := false
		synctest.Test(t, func(t *testing.T) {
			Go(ctx, "quiet", func() { ran = true })
			synctest.Wait()
		})
		if !ran || calls.Load() != 0 {
			t.Errorf("ran = %v, stops = %d; want ran and no stop", ran, calls.Load())
		}
		if said, _ := p.Said(); said {
			t.Error("a goroutine that returned was reported")
		}
	})
	t.Run("real stop", func(t *testing.T) {
		app := launch.NewApp()
		ctx := goRoot(t, New(Config{Reports: t.TempDir()}), app)
		synctest.Test(t, func(t *testing.T) {
			Go(ctx, "crash", func() { panic("boom") })
			synctest.Wait()
		})
		select {
		case <-app.Stopping():
		default:
			t.Fatal("the app was not stopped")
		}
		if reason, code, _ := app.Result(); reason != launch.Fatal || code != output.Fatal {
			t.Errorf("app result = %v, %d; want %v, %d", reason, code, launch.Fatal, output.Fatal)
		}
	})
}

// noAppEnv names the report directory of the test binary run again by
// TestGoWithoutAnAppExitsFatal, which then starts a panicking goroutine with a
// fatal path and no app.
const noAppEnv = "DSH_DIAG_TEST_NO_APP"

// A context with a fatal path but no app fails closed: the panic is reported, then
// the goroutine panics again with the recovered error, so the runtime ends the
// process rather than carrying on. There is no app to give the fatal stop, and
// os.Exit stays in cmd/dsh (DH-T-BOOT-22), so the status is the runtime's panic
// status 2 (app-cli.md §6.2.4), not output.Fatal (see Go).
func TestGoWithoutAnAppExitsFatal(t *testing.T) {
	if dir := os.Getenv(noAppEnv); dir != "" {
		ctx := goRoot(t, New(Config{Reports: dir, Stderr: os.Stderr}), nil)
		done := make(chan struct{})
		Go(ctx, "crash", func() { panic("boom without an app") })
		<-done
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestGoWithoutAnAppExitsFatal$")
	cmd.Env = append(os.Environ(), noAppEnv+"="+dir)
	out, err := cmd.CombinedOutput()
	// The Go runtime's exit status after an unrecovered panic (app-cli.md §6.2.4).
	const runtimePanic = 2
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != runtimePanic {
		t.Fatalf("the process ended with %v, want the runtime's panic exit %d:\n%s", err, runtimePanic, out)
	}
	// The recovered error is what panics again: nothing is swallowed.
	if want := "panic: panic: boom without an app"; !strings.Contains(string(out), want) {
		t.Errorf("crash output lacks the re-panicked error %q:\n%s", want, out)
	}
	names, err := Reports(dir)
	if err != nil || len(names) != 1 {
		t.Fatalf("reports = %q, %v; want one", names, err)
	}
	if want := "dsh: fatal: crash: panic: boom without an app (report: " + filepath.Join(dir, names[0]) + ")"; !strings.Contains(string(out), want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
}

// noPathEnv makes the test binary, run again by TestGoWithoutAFatalPathCrashes,
// start a panicking goroutine with no fatal path.
const noPathEnv = "DSH_DIAG_TEST_NO_PATH"

// A context without a fatal path leaves the panic to the runtime: the process
// crashes with the recovered panic and its stack, nothing is swallowed.
func TestGoWithoutAFatalPathCrashes(t *testing.T) {
	if os.Getenv(noPathEnv) == "1" {
		root := cordis.New()
		done := make(chan struct{})
		Go(root, "crash", func() { panic("unreported boom") })
		<-done
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestGoWithoutAFatalPathCrashes$")
	cmd.Env = append(os.Environ(), noPathEnv+"=1")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() == 0 {
		t.Fatalf("the process ended with %v, want a crash:\n%s", err, out)
	}
	for _, want := range []string{"panic: unreported boom", "recover_test.go"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("crash output lacks %q:\n%s", want, out)
		}
	}
}

func TestPanicErrorText(t *testing.T) {
	e := &PanicError{Value: "boom", Stack: []byte("goroutine 7 [running]:\n")}
	if got := e.Error(); got != "panic: boom\ngoroutine 7 [running]:\n" {
		t.Errorf("Error = %q", got)
	}
	if e.Unwrap() != nil {
		t.Error("a string value unwraps to an error")
	}
	cause := errors.New("cause")
	if !errors.Is(&PanicError{Value: cause}, cause) {
		t.Error("an error value is not the cause")
	}
}
