//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// The shared step definitions of the harness:DSH-M5 e2e suites (C239, implementation-plan
// Stage 1.2). Each later stage adds its <feature>.feature and <feature>_test.go pair to
// this directory, builds an m5World on its suite's *testing.T and registers these steps
// next to its own with m5SharedSteps. See README.md.

// TestMain runs the package's tests through dshbin.Main, so dshbin.Path builds each
// tag set of dsh once per test binary and removes it when the tests end. No other file
// of this package declares a TestMain.
func TestMain(m *testing.M) { dshbin.Main(m) }

// m5KillWithin bounds how long m5World.kill waits for a killed program to exit.
const m5KillWithin = 30 * time.Second

// m5World is one scenario's shared state: its temp home, the dsh binary and the
// program it started.
type m5World struct {
	t       *testing.T
	home    home.Layout
	bin     string
	session *launcher.Session
}

// newM5World returns the state of one scenario run on t, the suite's *testing.T:
// homes, binaries and programs are cleaned up when t ends.
func newM5World(t *testing.T) *m5World { return &m5World{t: t} }

// tempHome creates a fresh temp home (temphome.New), removed when t ends.
func (w *m5World) tempHome() error {
	w.home = temphome.New(w.t)
	return nil
}

// buildDsh builds (once per tag set and test binary) the dsh of this checkout with
// tags (none: the release build).
func (w *m5World) buildDsh(tags ...string) error {
	w.bin = dshbin.Path(w.t, tags...)
	return nil
}

// start launches the built dsh with args against the launcher's own temp home; the
// launcher stops its tree when t ends.
func (w *m5World) start(args ...string) error {
	if w.bin == "" {
		return fmt.Errorf("dsh is not built: add the step \"the dsh binary is built\" first")
	}
	if w.session != nil {
		return fmt.Errorf("dsh is already started")
	}
	w.session = launcher.Start(w.t, launcher.Program{Argv: append([]string{w.bin}, args...)})
	return nil
}

// kill kills the started dsh and waits for it to exit.
func (w *m5World) kill() error {
	if w.session == nil {
		return fmt.Errorf("dsh is not started")
	}
	if err := w.session.Process.Kill(); err != nil {
		return fmt.Errorf("kill dsh: %w", err)
	}
	select {
	case <-w.session.Process.Exited():
		return nil
	case <-time.After(m5KillWithin):
		return fmt.Errorf("dsh did not exit within %s of its kill", m5KillWithin)
	}
}

// m5SharedSteps registers the shared steps of w on sc.
func m5SharedSteps(sc *godog.ScenarioContext, w *m5World) {
	sc.Step(`^a temporary dsh home$`, w.tempHome)
	sc.Step(`^the dsh binary is built$`, func() error { return w.buildDsh() })
	sc.Step(`^the dsh binary is built with tags "([^"]*)"$`, func(tags string) error {
		return w.buildDsh(strings.Split(tags, ",")...)
	})
	sc.Step(`^dsh is started with "([^"]*)"$`, func(args string) error { return w.start(strings.Fields(args)...) })
	sc.Step(`^dsh is killed$`, w.kill)
}
