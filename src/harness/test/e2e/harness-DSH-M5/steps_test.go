//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode"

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

// m5ExitWithin bounds how long m5World waits for a program to exit.
const m5ExitWithin = 30 * time.Second

// m5World is one scenario's shared state: one temp home, the dsh binary and the
// program it started. The home a step prepares is the home the program runs on
// (its DSH_HOME) and the home a later step inspects: launcher.Shared owns it.
type m5World struct {
	t      *testing.T
	shared *launcher.Shared
	bin    string
	host   *launcher.Host
}

// newM5World returns the state of one scenario run on t, the suite's *testing.T:
// homes, binaries and programs are cleaned up when t ends.
func newM5World(t *testing.T) *m5World { return &m5World{t: t} }

// home is the scenario's temp home, created on first use and removed when t ends.
func (w *m5World) home() home.Layout {
	if w.shared == nil {
		w.shared = launcher.SharedHome(w.t)
	}
	return w.shared.Home
}

// tempHome creates the scenario's fresh temp home; a second call is an error, since
// the program and the steps must all see one home.
func (w *m5World) tempHome() error {
	if w.shared != nil {
		return fmt.Errorf("the scenario already has a temp home")
	}
	w.home()
	return nil
}

// userLayer writes text as the user layer of the scenario's home.
func (w *m5World) userLayer(text string) error {
	temphome.UserLayer(w.t, w.home().Root(), text)
	return nil
}

// buildDsh builds (once per tag set and test binary) the dsh of this checkout with
// tags (none: the release build).
func (w *m5World) buildDsh(tags ...string) error {
	w.bin = dshbin.Path(w.t, tags...)
	return nil
}

// start launches the built dsh with args on the scenario's home (DSH_HOME); the
// launcher stops its tree when t ends.
func (w *m5World) start(args ...string) error {
	if w.bin == "" {
		return fmt.Errorf("dsh is not built: add the step \"the dsh binary is built\" first")
	}
	if w.host != nil {
		return fmt.Errorf("dsh is already started")
	}
	w.home()
	w.host = w.shared.Spawn(w.t, launcher.Program{Argv: append([]string{w.bin}, args...)})
	return nil
}

// exited waits for the started dsh to exit by itself and returns its exit code.
func (w *m5World) exited() (int, error) {
	if w.host == nil {
		return 0, fmt.Errorf("dsh is not started")
	}
	if !w.host.Await(m5ExitWithin) {
		return 0, fmt.Errorf("dsh did not exit within %s; stderr:\n%s", m5ExitWithin, w.host.Stderr.String())
	}
	return w.host.Process.ExitCode(), nil
}

// kill force-stops the started dsh and its tree and waits for it to exit.
func (w *m5World) kill() error {
	if w.host == nil {
		return fmt.Errorf("dsh is not started")
	}
	if err := w.host.Stop(); err != nil {
		return fmt.Errorf("kill dsh: %w", err)
	}
	return nil
}

// m5Tags splits a step's tag list on commas and white space, dropping empty parts,
// so "a, b" and "a,b" name the same tag set and the same dshbin cache key.
func m5Tags(tags string) []string {
	return strings.FieldsFunc(tags, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}

// m5SharedSteps registers the shared steps of w on sc.
func m5SharedSteps(sc *godog.ScenarioContext, w *m5World) {
	sc.Step(`^a temporary dsh home$`, w.tempHome)
	sc.Step(`^the dsh home has the user layer:$`, func(doc *godog.DocString) error { return w.userLayer(doc.Content) })
	sc.Step(`^the dsh binary is built$`, func() error { return w.buildDsh() })
	sc.Step(`^the dsh binary is built with tags "([^"]*)"$`, func(tags string) error {
		return w.buildDsh(m5Tags(tags)...)
	})
	sc.Step(`^dsh is started with "([^"]*)"$`, func(args string) error { return w.start(strings.Fields(args)...) })
	sc.Step(`^dsh exits with code (\d+)$`, func(want int) error {
		code, err := w.exited()
		if err == nil && code != want {
			err = fmt.Errorf("dsh exited %d, want %d; stderr:\n%s", code, want, w.host.Stderr.String())
		}
		return err
	})
	sc.Step(`^dsh is killed$`, w.kill)
}

// The prepared home is the launched program's home: a malformed user layer written
// through the world makes the dsh it starts refuse its profile, naming the layer,
// while the same command on a fresh world's home succeeds.
func TestM5WorldLaunchesOnThePreparedHome(t *testing.T) {
	fresh := newM5World(t)
	if err := fresh.tempHome(); err != nil {
		t.Fatal(err)
	}
	if err := fresh.buildDsh(); err != nil {
		t.Fatal(err)
	}
	if err := fresh.start("sandbox", "status"); err != nil {
		t.Fatal(err)
	}
	if code, err := fresh.exited(); err != nil || code != 0 {
		t.Fatalf("sandbox status on a fresh home = %d, %v; stderr:\n%s", code, err, fresh.host.Stderr.String())
	}

	w := newM5World(t)
	if err := w.tempHome(); err != nil {
		t.Fatal(err)
	}
	if err := w.userLayer("- id: [unclosed\n"); err != nil {
		t.Fatal(err)
	}
	if err := w.buildDsh(); err != nil {
		t.Fatal(err)
	}
	if err := w.start("sandbox", "status"); err != nil {
		t.Fatal(err)
	}
	code, err := w.exited()
	if err != nil {
		t.Fatal(err)
	}
	if stderr := w.host.Stderr.String(); code == 0 || !strings.Contains(stderr, "profile/bad-layer") || !strings.Contains(stderr, "layer.yml") {
		t.Errorf("sandbox status on the prepared home = %d, stderr %q; want a refusal naming profile/bad-layer and the layer file", code, stderr)
	}
	if err := w.tempHome(); err == nil {
		t.Error("a second temp home was created for one scenario")
	}
}

// A step's tag list names the same tags however it is spaced, with no empty tags.
func TestM5TagsTrimsAndDropsEmptyParts(t *testing.T) {
	got := m5Tags(" dsh_testupdatekey, dsh_bedrock ,,")
	if strings.Join(got, "|") != "dsh_testupdatekey|dsh_bedrock" {
		t.Fatalf("m5Tags = %q, want [dsh_testupdatekey dsh_bedrock]", got)
	}
	if got := m5Tags(""); len(got) != 0 {
		t.Fatalf("m5Tags(\"\") = %q, want none", got)
	}
}
